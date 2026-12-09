package selfupdate

import (
	"context"
	"errors"
	"fmt"

	"github.com/srcfl/ftw/go/internal/nativeupdate"
)

// ErrFixTrialsUnsupported names an install that cannot run fix trials.
var ErrFixTrialsUnsupported = errors.New("fix trials need a native FTW install with a current launcher. " +
	"Docker and Home Assistant installs cannot run them; on a native box, refresh the launcher with the installer's --refresh option and restart FTW")

// FixTrialsSupported reports whether this install may run a fix trial.
func (c *Checker) FixTrialsSupported() error {
	if c.cfg.NativeRoot == "" || c.cfg.NativeRestart == nil || !c.cfg.FixTrials {
		return ErrFixTrialsUnsupported
	}
	return nil
}

// FixState reads the slots and the last fix trial.
func (c *Checker) FixState() (nativeupdate.Slots, *nativeupdate.Fix, error) {
	if c.cfg.NativeRoot == "" {
		return nativeupdate.Slots{}, nil, ErrFixTrialsUnsupported
	}
	manager := nativeupdate.Manager{Root: c.cfg.NativeRoot}
	slots, err := manager.Read()
	if err != nil {
		return slots, nil, err
	}
	fix, err := manager.ReadFix()
	return slots, fix, err
}

// FixProgress hears a fix trial's preparation: downloading with bytes,
// then checking.
type FixProgress func(phase string, copied, total int64)

// StageFix downloads and verifies one fix build and stages it as the next
// start. recheck runs before staging and after it; when it fails, nothing
// stays staged. The fix must be built from the release that runs here.
func (c *Checker) StageFix(ctx context.Context, tag, digest string, minutes int, recheck func() error, progress FixProgress) error {
	if err := c.FixTrialsSupported(); err != nil {
		return err
	}
	if !nativeupdate.ValidFixTag(tag) {
		return fmt.Errorf("invalid fix tag %q", tag)
	}
	if base := nativeupdate.FixBase(tag); base != nativeupdate.ReleaseOf(c.cfg.CurrentVersion) {
		return fmt.Errorf("fix %s was built from %s, but this box runs %s", tag, base, c.cfg.CurrentVersion)
	}
	if progress == nil {
		progress = func(string, int64, int64) {}
	}
	manager := nativeupdate.Manager{Root: c.cfg.NativeRoot}
	slots, err := manager.Read()
	if err != nil {
		return err
	}
	if slots.Trial != "" || slots.Next != "" {
		return errors.New("another release is pending; read the status after it settles")
	}
	if err := manager.CheckSpace(slots.Current); err != nil {
		return err
	}
	base := c.cfg.FixReleaseURL
	if base == "" {
		base = nativeupdate.DefaultFixBaseURL
	}
	client := *c.cfg.HTTPClient
	client.Timeout = 0 // the caller's context bounds the transfer
	downloader := nativeupdate.Downloader{Manager: manager, ReleaseBaseURL: base, HTTPClient: &client,
		Progress:   func(copied, total int64) { progress("downloading", copied, total) },
		Downloaded: func() { progress("checking", 0, 0) }}
	progress("downloading", 0, 0)
	if err := downloader.InstallFix(ctx, tag, digest); err != nil {
		return err
	}
	if err := recheck(); err != nil {
		return err
	}
	if err := manager.PrepareFix(tag, digest, minutes); err != nil {
		return err
	}
	if err := recheck(); err != nil {
		_ = manager.CancelFix(tag)
		return err
	}
	return nil
}

// StartFix restarts into a staged fix. The launcher starts it as a trial.
func (c *Checker) StartFix(tag string) error {
	if err := c.FixTrialsSupported(); err != nil {
		return err
	}
	if err := c.cfg.NativeRestart(); err != nil {
		_ = (nativeupdate.Manager{Root: c.cfg.NativeRoot}).CancelFix(tag)
		return err
	}
	return nil
}

// CancelFix withdraws a staged fix that has not started.
func (c *Checker) CancelFix(tag string) error {
	if c.cfg.NativeRoot == "" {
		return ErrFixTrialsUnsupported
	}
	return nativeupdate.Manager{Root: c.cfg.NativeRoot}.CancelFix(tag)
}

// KeepFix commits the fix on trial. It then runs as the current release
// until an update or a rollback replaces it.
func (c *Checker) KeepFix(tag string) error {
	if err := c.FixTrialsSupported(); err != nil {
		return err
	}
	manager := nativeupdate.Manager{Root: c.cfg.NativeRoot}
	if err := manager.KeepFix(tag); err != nil {
		return err
	}
	if _, err := manager.Prune(); err != nil {
		return fmt.Errorf("kept %s; old releases could not be removed: %w", tag, err)
	}
	return nil
}

// RevertFix ends the fix on trial, or stages the release before a kept
// fix. It returns the release that starts next; RestartForFix starts it.
func (c *Checker) RevertFix(running string) (string, error) {
	if err := c.FixTrialsSupported(); err != nil {
		return "", err
	}
	manager := nativeupdate.Manager{Root: c.cfg.NativeRoot}
	slots, err := manager.Read()
	if err != nil {
		return "", err
	}
	switch {
	case nativeupdate.ValidFixTag(running) && slots.Trial == running:
		if err := manager.EndFix(running, nativeupdate.FixResultReverted); err != nil {
			return "", err
		}
		return slots.Current, nil
	case nativeupdate.ValidFixTag(running) && slots.Current == running:
		if _, err := manager.RollbackCandidate(); err != nil {
			return "", err
		}
		if err := manager.MarkFixReverted(running); err != nil {
			return "", err
		}
		return manager.PrepareRollback()
	default:
		return "", errors.New("no fix runs here")
	}
}

// RestartForFix restarts Core after a fix change.
func (c *Checker) RestartForFix() error {
	if c.cfg.NativeRestart == nil {
		return ErrFixTrialsUnsupported
	}
	return c.cfg.NativeRestart()
}
