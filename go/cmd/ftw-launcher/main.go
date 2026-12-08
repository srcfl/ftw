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

	"github.com/srcfl/ftw/go/internal/bootincident"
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
       ftw-launcher [-root DIR] incident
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
	if command != "status" && command != "incident" {
		// The other commands can write state inside the install root.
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
	case "incident":
		if len(args) != 1 {
			return fmt.Errorf("usage: ftw-launcher incident")
		}
		observation, err := bootincident.Load(root)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(observation)
	case "record-exit":
		if len(args) != 1 {
			return fmt.Errorf("usage: ftw-launcher record-exit")
		}
		recordServiceExit(root, os.Getenv)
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
		if image != "" {
			if err := takeImage(manager, image); err != nil {
				return err
			}
		}
		return launch(root, config, userDrivers, args, execFn)
	}
	return fmt.Errorf("unknown command %q\n%s", command, usage)
}

// takeImage runs at every container start. Only a box with no usable slots
// stops on its error; one that runs keeps the release it has.
func takeImage(manager nativeupdate.Manager, image string) error {
	note, err := manager.TakeImage(context.Background(), image)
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

func launch(root, config, userDrivers string, extra []string, execFn execFunc) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	manager := nativeupdate.Manager{Root: root}
	before, _ := manager.Read()
	path, tag, trial, err := manager.Select()
	if err != nil {
		observation := bootincident.Observation{Kind: bootincident.SelectionFailed}
		if bootincident.ReleaseValid(tag) {
			observation.Release = tag
		}
		recordBoot(root, observation)
		return err
	}
	recordSelection(root, before, tag, trial)
	if err := execRelease(path, tag, trial, root, config, userDrivers, extra, execFn); err == nil {
		return nil // A real syscall.Exec never returns.
	} else if !trial {
		recordBoot(root, bootincident.Observation{Kind: bootincident.ExecFailed, Release: tag})
		return err
	} else {
		recordBoot(root, bootincident.Observation{Kind: bootincident.ExecFailed, Release: tag})
		fmt.Fprintf(os.Stderr, "ftw-launcher: trial %s failed to start: %v\n", tag, err)
		if failErr := manager.FailTrial(tag); failErr != nil {
			return fmt.Errorf("trial exec failed (%v) and fallback could not be recorded: %w", err, failErr)
		}
	}
	failedTrial := tag
	path, tag, trial, err = manager.Select()
	if err != nil {
		return err
	}
	recordBoot(root, bootincident.Observation{
		Kind: bootincident.ExecFailed, Release: failedTrial, NextRelease: tag,
	})
	// With current damaged, the fallback is the previous release as a
	// trial. It gets one attempt; a failure marks it so it is not retried.
	err = execRelease(path, tag, trial, root, config, userDrivers, extra, execFn)
	if err != nil {
		recordBoot(root, bootincident.Observation{Kind: bootincident.ExecFailed, Release: tag})
		if trial {
			if failErr := manager.FailTrial(tag); failErr != nil {
				return fmt.Errorf("fallback trial exec failed (%v) and could not be recorded: %w", err, failErr)
			}
		}
	}
	return err
}

func execRelease(path, tag string, trial bool, root, config, userDrivers string, extra []string, execFn execFunc) error {
	binary := filepath.Join(path, "ftw")
	args := []string{binary, "-config", config, "-web", filepath.Join(path, "web"), "-drivers", filepath.Join(path, "drivers")}
	if userDrivers != "" {
		args = append(args, "-user-drivers", userDrivers)
	}
	args = append(args, extra...)
	env := make([]string, 0, len(os.Environ())+2)
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "FTW_NATIVE_SLOT_ROOT=") && !strings.HasPrefix(item, "FTW_NATIVE_TRIAL_TAG=") {
			env = append(env, item)
		}
	}
	env = append(env, "FTW_NATIVE_SLOT_ROOT="+root)
	if trial {
		env = append(env, "FTW_NATIVE_TRIAL_TAG="+tag)
	}
	fmt.Fprintf(os.Stderr, "ftw-launcher: starting %s (trial=%t)\n", tag, trial)
	marked := markActive(root, tag, os.Getenv("INVOCATION_ID"))
	err := execFn(binary, args, env)
	if marked && err != nil {
		_ = os.Remove(filepath.Join(root, activeFilename))
	}
	return err
}
