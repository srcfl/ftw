package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/nativeupdate"
	"github.com/srcfl/ftw/go/internal/selfupdate"
)

const nativeTrialTimeout = 6 * time.Hour

// fixStopGrace is how long a fix may take to stop cleanly after its window
// ends before it exits hard. The launcher then starts the release before it.
const fixStopGrace = 2 * time.Minute

type nativeTrial struct {
	manager nativeupdate.Manager
	tag     string
	timer   *time.Timer
	// fix is set while a fix runs on trial. It never commits by itself.
	fix *nativeupdate.Fix
}

func beginNativeTrial(root, tag, version string) (*nativeTrial, error) {
	if root == "" {
		if tag != "" {
			return nil, errors.New("native trial tag has no slot root")
		}
		return nil, nil
	}
	if !filepath.IsAbs(root) {
		return nil, errors.New("native slot root must be absolute")
	}
	manager := nativeupdate.Manager{Root: root}
	state, err := manager.Read()
	if err != nil {
		return nil, err
	}
	if tag == "" {
		if state.Current != version {
			return nil, fmt.Errorf("native current slot %s does not match binary %s", state.Current, version)
		}
		if fix, err := manager.ReconcileFix(); err != nil {
			slog.Warn("fix trial record could not be settled", "err", err)
		} else if fix != nil && fix.State == nativeupdate.FixEnded && fix.EndedAt.After(time.Now().Add(-time.Minute)) {
			slog.Info("fix trial ended", "fix", fix.Tag, "result", fix.Result, "running", version)
		}
		return nil, nil
	}
	if !nativeupdate.ValidSlotTag(tag) || version != tag {
		return nil, fmt.Errorf("native trial %q does not match binary %q", tag, version)
	}
	if state.Trial != tag || state.Current == tag {
		return nil, fmt.Errorf("native trial %s is not pending in slots", tag)
	}
	if nativeupdate.ValidFixTag(tag) {
		if record, err := manager.ReadFix(); err != nil || record == nil || record.Tag != tag || record.State != nativeupdate.FixKept {
			return beginFixTrial(manager, tag)
		}
		// A fix the owner kept, returning as a rollback or fallback,
		// commits like any release.
	}
	trial := &nativeTrial{manager: manager, tag: tag}
	trial.timer = time.AfterFunc(nativeTrialTimeout, func() {
		slog.Error("native trial did not reach readiness before deadline", "tag", tag)
		os.Exit(1)
	})
	return trial, nil
}

// beginFixTrial starts a fix's window. A hard exit backs up the clean stop:
// whatever the fix does, the launcher starts the release before it once
// the window and its grace have passed.
func beginFixTrial(manager nativeupdate.Manager, tag string) (*nativeTrial, error) {
	fix, err := manager.BeginFix(tag)
	if err != nil {
		return nil, err
	}
	trial := &nativeTrial{manager: manager, tag: tag, fix: &fix}
	trial.timer = time.AfterFunc(time.Until(fix.Until)+fixStopGrace, func() {
		if record, err := manager.ReadFix(); err == nil && record != nil && record.Tag == tag && record.State == nativeupdate.FixKept {
			return // the owner kept it
		}
		slog.Error("fix trial did not stop after its window; exiting", "fix", tag)
		os.Exit(1)
	})
	slog.Warn("running a fix trial; the release before it returns when the window ends unless the owner keeps it",
		"fix", tag, "base", fix.Base, "until", fix.Until)
	return trial, nil
}

// armFixWindow ends a fix trial when its window closes. stop must shut
// Core down cleanly; the launcher then starts the release before it.
func (trial *nativeTrial) armFixWindow(stop func()) {
	if trial == nil || trial.fix == nil {
		return
	}
	time.AfterFunc(time.Until(trial.fix.Until), func() {
		if err := trial.manager.EndFix(trial.tag, nativeupdate.FixResultWindowEnded); err != nil {
			// Kept or reverted meanwhile, or the record is gone; a kept fix
			// keeps running.
			if record, readErr := trial.manager.ReadFix(); readErr == nil && record != nil && record.State == nativeupdate.FixKept {
				return
			}
			slog.Error("fix trial window ended but could not be recorded", "fix", trial.tag, "err", err)
		}
		slog.Warn("fix trial window ended; restarting into the release before it", "fix", trial.tag)
		stop()
	})
}

// Complete only after the first control tick has finished. By then state,
// drivers and the full API are up, and the control loop runs.
func (trial *nativeTrial) complete(checker *selfupdate.Checker) error {
	if trial == nil {
		return nil
	}
	if trial.fix != nil {
		// Readiness is evidence for the owner, not a reason to keep it.
		if err := trial.manager.FixReady(trial.tag); err != nil {
			slog.Warn("fix trial readiness could not be recorded", "fix", trial.tag, "err", err)
		}
		return nil
	}
	if err := trial.manager.Commit(trial.tag); err != nil {
		return err
	}
	trial.timer.Stop()
	if checker != nil {
		status := checker.Status()
		status.EndPhase(time.Now())
		status.State = "done"
		status.Message = "Core is ready on " + trial.tag
		status.UpdatedAt = time.Now()
		status.PhaseStartedAt = status.UpdatedAt
		status.Step = status.TotalSteps
		if err := checker.WriteStatus(status); err != nil {
			slog.Warn("native update status could not be saved", "err", err)
		}
	}
	if _, err := trial.manager.Prune(); err != nil {
		slog.Warn("native old releases could not be pruned", "err", err)
	}
	return nil
}

func reconcileNativeFallback(root, version string, checker *selfupdate.Checker) {
	if root == "" || checker == nil {
		return
	}
	status := checker.Status()
	if status.Action == "restart" && status.State == "restarting" && status.Target == version {
		status.EndPhase(time.Now())
		status.State = "done"
		status.Message = "Core restarted on " + version
		status.UpdatedAt = time.Now()
		status.PhaseStartedAt = status.UpdatedAt
		status.Step = status.TotalSteps
		if err := checker.WriteStatus(status); err != nil {
			slog.Warn("native restart status could not be saved", "err", err)
		}
		return
	}
	state, err := (nativeupdate.Manager{Root: root}).Read()
	if err != nil || state.Current != version || state.LastFailed == "" || status.Target != state.LastFailed {
		return
	}
	switch status.State {
	case "restarting", "failed":
		status.Message = "New Core did not reach readiness; previous Core is running"
	case "done":
		// It committed, then kept stopping without a clean shutdown, and the
		// launcher went back during its probation.
		status.Message = status.Target + " kept stopping after it started; " + version + " runs again"
	default:
		return
	}
	status.State = "failed"
	status.UpdatedAt = time.Now()
	status.PhaseStartedAt = status.UpdatedAt
	if err := checker.WriteStatus(status); err != nil {
		slog.Warn("native fallback status could not be saved", "err", err)
	}
}

// markNativeCleanExit tells the launcher that this stop is on purpose, so
// the next start does not count as a crash during an update's probation.
func markNativeCleanExit(root string) {
	if root == "" {
		return
	}
	manager := nativeupdate.Manager{Root: root}
	tag := Version
	// A fix on trial stops on purpose too, and the release that starts
	// next is the current one: name it, so its probation counts no crash.
	if nativeupdate.ValidFixTag(Version) {
		if state, err := manager.Read(); err == nil && state.Current != Version {
			tag = state.Current
		}
	}
	if err := manager.MarkCleanExit(tag); err != nil {
		slog.Warn("native clean-exit mark could not be saved", "err", err)
	}
}

// fixTrialsHere reports whether this Core may run fix trials: a native
// install whose launcher reads fix tags in slots. Docker, Home Assistant and
// older launchers answer no.
func fixTrialsHere() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return false
	}
	return slices.Contains(strings.Split(os.Getenv(nativeupdate.LauncherFeatures), ","), nativeupdate.LauncherFixTrials)
}
