package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/srcfl/ftw/go/internal/nativeupdate"
)

func main() {
	root := flag.String("root", "/opt/ftw", "directory containing releases and slots.json")
	config := flag.String("config", "/var/lib/ftw/config.yaml", "persistent FTW config")
	userDrivers := flag.String("user-drivers", "/var/lib/ftw/drivers", "persistent driver overlay")
	image := flag.String("image", "", "release package a container image carries; run takes it into the slots first")
	flag.Parse()
	if err := run(*root, *config, *userDrivers, *image, flag.Args(), syscall.Exec); err != nil {
		fmt.Fprintln(os.Stderr, "ftw-launcher:", err)
		os.Exit(1)
	}
}

type execFunc func(string, []string, []string) error

const usage = `usage: ftw-launcher [-root DIR] [-config FILE] [-user-drivers DIR] [-image DIR] [run [CORE ARGS]]
       ftw-launcher [-root DIR] install TAG ARCHIVE CHECKSUM
       ftw-launcher [-root DIR] init TAG
       ftw-launcher [-root DIR] status
       ftw-launcher [-root DIR] prune
       ftw-launcher [-root DIR] rollback`

func run(root, config, userDrivers, image string, args []string, execFn execFunc) error {
	manager := nativeupdate.Manager{Root: root}
	command := "run"
	if len(args) > 0 {
		command = args[0]
	}
	if command == "run" && image != "" {
		// A container's first start finds an empty volume, or none.
		if err := os.MkdirAll(root, 0o755); err != nil {
			return err
		}
	}
	if command != "status" {
		// Everything but status writes slot files.
		if err := manager.CheckOwner(); err != nil {
			return err
		}
	}
	switch command {
	case "install":
		if len(args) != 4 {
			return fmt.Errorf("usage: ftw-launcher install TAG ARCHIVE CHECKSUM")
		}
		return manager.InstallArchive(context.Background(), args[1], args[2], args[3])
	case "init":
		if len(args) != 2 {
			return fmt.Errorf("usage: ftw-launcher init TAG")
		}
		return manager.Init(args[1])
	case "status":
		if len(args) != 1 {
			return fmt.Errorf("usage: ftw-launcher status")
		}
		state, err := manager.Read()
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(state)
	case "record-exit":
		// Betas 0.183 to 0.186 installed a service that calls this after
		// each stop. It now only removes their local boot records.
		removeBootRecords(root)
		return nil
	case "prune":
		if len(args) != 1 {
			return fmt.Errorf("usage: ftw-launcher prune")
		}
		removed, err := manager.Prune()
		if err != nil {
			return err
		}
		for _, tag := range removed {
			fmt.Println(tag)
		}
		return nil
	case "rollback":
		// The way back when Core itself does not start: the next start runs
		// the previous release once, and it commits as any trial does.
		if len(args) != 1 {
			return fmt.Errorf("usage: ftw-launcher rollback")
		}
		previous, err := manager.PrepareRollback()
		if err != nil {
			return err
		}
		fmt.Printf("The next start runs %s once. Restart FTW now: sudo systemctl restart ftw, or docker compose restart ftw in Docker\n", previous)
		return nil
	case "run":
		if len(args) > 0 {
			args = args[1:]
		}
		// Fix trials are for native installs. A container's image may
		// carry an older release than the slots, so it gets none.
		features := nativeupdate.LauncherFixTrials
		if image != "" {
			features = ""
			if err := takeImage(manager, image); err != nil {
				return err
			}
		}
		return launch(root, config, userDrivers, features, args, execFn)
	}
	return fmt.Errorf("unknown command %q\n%s", command, usage)
}

// takeImage runs at every container start. Only a box with no usable slots
// stops on its error; one that runs keeps the release it has.
func takeImage(manager nativeupdate.Manager, image string) error {
	withdrawn, unknown := nativeupdate.Withdrawn(os.Getenv(nativeupdate.WithdrawnVar))
	if len(unknown) > 0 {
		fmt.Fprintf(os.Stderr, "ftw-launcher: %s names no release with %q\n", nativeupdate.WithdrawnVar, unknown)
	}
	note, err := manager.TakeImage(context.Background(), image, withdrawn...)
	if note != "" {
		fmt.Fprintln(os.Stderr, "ftw-launcher:", note)
	}
	if err == nil {
		return nil
	}
	if _, readErr := manager.Read(); readErr != nil {
		return fmt.Errorf("image release: %w", err)
	}
	fmt.Fprintln(os.Stderr, "ftw-launcher: image release not taken:", err)
	return nil
}

func launch(root, config, userDrivers, features string, extra []string, execFn execFunc) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	manager := nativeupdate.Manager{Root: root}
	removeBootRecords(root)
	path, tag, trial, err := manager.Select()
	if err != nil {
		return err
	}
	if err := execRelease(path, tag, trial, root, config, userDrivers, features, extra, execFn); err == nil {
		return nil // A real syscall.Exec never returns.
	} else if !trial {
		return err
	} else {
		fmt.Fprintf(os.Stderr, "ftw-launcher: trial %s failed to start: %v\n", tag, err)
		if failErr := manager.FailTrial(tag); failErr != nil {
			return fmt.Errorf("trial exec failed (%v) and fallback could not be recorded: %w", err, failErr)
		}
	}
	path, tag, trial, err = manager.Select()
	if err != nil {
		return err
	}
	// With current damaged, the fallback is the previous release as a
	// trial. It gets one attempt; a failure marks it so it is not retried.
	err = execRelease(path, tag, trial, root, config, userDrivers, features, extra, execFn)
	if err != nil && trial {
		if failErr := manager.FailTrial(tag); failErr != nil {
			return fmt.Errorf("fallback trial exec failed (%v) and could not be recorded: %w", err, failErr)
		}
	}
	return err
}

func execRelease(path, tag string, trial bool, root, config, userDrivers, features string, extra []string, execFn execFunc) error {
	binary := filepath.Join(path, "ftw")
	args := []string{binary, "-config", config, "-web", filepath.Join(path, "web"), "-drivers", filepath.Join(path, "drivers")}
	if userDrivers != "" {
		args = append(args, "-user-drivers", userDrivers)
	}
	args = append(args, extra...)
	env := make([]string, 0, len(os.Environ())+2)
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "FTW_NATIVE_SLOT_ROOT=") && !strings.HasPrefix(item, "FTW_NATIVE_TRIAL_TAG=") &&
			!strings.HasPrefix(item, nativeupdate.LauncherFeatures+"=") {
			env = append(env, item)
		}
	}
	env = append(env, "FTW_NATIVE_SLOT_ROOT="+root)
	if features != "" {
		env = append(env, nativeupdate.LauncherFeatures+"="+features)
	}
	if trial {
		env = append(env, "FTW_NATIVE_TRIAL_TAG="+tag)
	}
	fmt.Fprintf(os.Stderr, "ftw-launcher: starting %s (trial=%t)\n", tag, trial)
	return execFn(binary, args, env)
}

// removeBootRecords deletes the boot observation files that betas 0.183 to
// 0.186 kept in the install root. Nothing reads them any more.
func removeBootRecords(root string) {
	for _, name := range []string{"boot-incident.json", ".boot-active"} {
		_ = os.Remove(filepath.Join(root, name))
	}
}
