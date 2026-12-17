package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/srcfl/ftw/go/internal/diskcheck"
	"github.com/srcfl/ftw/go/internal/events"
	"github.com/srcfl/ftw/go/internal/state"
)

// newDiskChecker builds the nightly check of the disk Core runs from. New
// damage goes to the event log and to the owner's notifications.
func newDiskChecker(st *state.Store, dataDir string, bus *events.Bus) *diskcheck.Checker {
	return &diskcheck.Checker{
		ReleaseDir: executableDir(),
		DataDir:    dataDir,
		Databases:  st.CheckDatabases,
		OnDamage: func(report diskcheck.Report) {
			if err := st.RecordEvent("disk check: " + report.Summary); err != nil {
				slog.Warn("record disk damage event failed", "err", err)
			}
			bus.Publish(events.DiskDamaged{Summary: report.Summary, At: time.Now()})
		},
	}
}

// executableDir is the release Core runs from: its binary lies at the top of
// the unpacked package, in a slot, a container image or a plain directory.
func executableDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Dir(exe)
}
