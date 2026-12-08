package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/srcfl/ftw/go/internal/bootincident"
	"github.com/srcfl/ftw/go/internal/nativeupdate"
)

const activeFilename = ".boot-active"

var invocationPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func recordBoot(root string, observation bootincident.Observation) bool {
	observation.Platform = bootincident.Native
	if observation.ObservedAt.IsZero() {
		observation.ObservedAt = time.Now()
	}
	if err := bootincident.Record(root, observation); err != nil {
		fmt.Fprintln(os.Stderr, "ftw-launcher: could not record the local boot observation")
		return false
	}
	return true
}

func recordRecovery(root string, kind bootincident.Kind, release, next string) {
	active := readActive(root)
	observation, err := bootincident.Load(root)
	if err == nil && active.observed && active.release == release &&
		observation.Platform == bootincident.Native && observation.Release == release {
		switch observation.Kind {
		case bootincident.ExecFailed, bootincident.ProcessExit, bootincident.ProcessSignal, bootincident.OutOfMemory:
			// A confirmed exit carries more information than an interrupted
			// trial. Keep its kind and note which release was selected.
			observation.NextRelease = next
			recordBoot(root, observation)
			return
		}
	}
	recordBoot(root, bootincident.Observation{Kind: kind, Release: release, NextRelease: next})
}

func recordSelection(root string, before nativeupdate.Slots, release string, trial bool) {
	switch {
	case before.Trial != "" && before.Trial != release:
		// The prior trial did not commit. A power cut and a process exit
		// can both leave this mark. Only a stop hook confirms an exit.
		recordRecovery(root, bootincident.TrialInterrupted, before.Trial, release)
	case before.Next != "" && before.Next != release:
		recordRecovery(root, bootincident.SelectionFailed, before.Next, release)
	case before.Next == "" && before.Previous != "" && before.Previous == release && before.Current != release:
		kind := bootincident.ProbationRecovery
		if trial {
			kind = bootincident.SelectionFailed
		}
		recordRecovery(root, kind, before.Current, release)
	}
}

// The invocation ID is private. It lets ExecStopPost identify the process
// this launcher exec'd without guessing from release slots after a restart.
type activeLaunch struct {
	invocation string
	release    string
	observed   bool
}

func markActive(root, release, invocation string) bool {
	return writeActive(root, activeLaunch{invocation: invocation, release: release})
}

func writeActive(root string, active activeLaunch) bool {
	if !bootincident.ReleaseValid(active.release) || !invocationPattern.MatchString(active.invocation) {
		return false
	}
	file, err := os.CreateTemp(root, ".boot-active-*")
	if err != nil {
		return false
	}
	defer os.Remove(file.Name())
	defer file.Close()
	status := "started"
	if active.observed {
		status = "observed"
	}
	if _, err := fmt.Fprintf(file, "%s\n%s\n%s\n", active.invocation, active.release, status); err != nil {
		return false
	}
	if err := file.Close(); err != nil {
		return false
	}
	return os.Rename(file.Name(), filepath.Join(root, activeFilename)) == nil
}

func readActive(root string) activeLaunch {
	directory, err := os.OpenRoot(root)
	if err != nil {
		return activeLaunch{}
	}
	defer directory.Close()
	file, err := directory.OpenFile(activeFilename, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return activeLaunch{}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return activeLaunch{}
	}
	const limit = 128
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return activeLaunch{}
	}
	fields := strings.Fields(string(data))
	if len(fields) != 3 || !invocationPattern.MatchString(fields[0]) ||
		!bootincident.ReleaseValid(fields[1]) || (fields[2] != "started" && fields[2] != "observed") {
		return activeLaunch{}
	}
	return activeLaunch{invocation: fields[0], release: fields[1], observed: fields[2] == "observed"}
}

func recordServiceExit(root string, env func(string) string) {
	active := readActive(root)
	if active.invocation == "" || active.invocation != env("INVOCATION_ID") || active.observed {
		return
	}
	_ = os.Remove(filepath.Join(root, activeFilename))
	observation := bootincident.Observation{Release: active.release}
	result, code, status := env("SERVICE_RESULT"), env("EXIT_CODE"), env("EXIT_STATUS")
	switch {
	case result == "oom-kill" && code == "killed" && (status == "KILL" || status == "TERM"):
		observation.Kind = bootincident.OutOfMemory
	case result == "exit-code" && code == "exited":
		if len(status) < 1 || len(status) > 3 || strings.IndexFunc(status, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return
		}
		exit, err := strconv.Atoi(status)
		if err != nil || exit < 1 || exit > 255 {
			return
		}
		observation.Kind, observation.ExitCode = bootincident.ProcessExit, &exit
	case result == "signal" && code == "killed", result == "core-dump" && code == "dumped":
		if !bootincident.SignalValid(status) {
			return
		}
		observation.Kind, observation.Signal = bootincident.ProcessSignal, status
	default:
		// No observation for a clean shutdown, an operator stop, or an
		// absent main-process status. None proves the Core crashed.
		return
	}
	if recordBoot(root, observation) {
		active.observed = true
		_ = writeActive(root, active)
	}
}
