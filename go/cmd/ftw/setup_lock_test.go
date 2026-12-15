package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// The file is there while a setup is under way and gone when it is over,
// and a lock left by an earlier run does not outlive the next start.
func TestSetupLockIsThereOnlyWhileASetupIsUnderWay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updates.lock")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	there := func() bool { _, err := os.Stat(path); return err == nil }

	if nearbySetupLock(func(string) string { return "" }, quiet) != nil {
		t.Fatal("a lock with no file named")
	}
	// An earlier run ended while it held the lock.
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	hold := nearbySetupLock(func(name string) string {
		if name != "FTW_SETUP_LOCK" {
			t.Errorf("read %q", name)
		}
		return " " + path + " "
	}, quiet)
	if hold == nil || there() {
		t.Fatalf("the earlier run's lock is still there: %v", there())
	}
	hold(true)
	hold(true)
	if !there() {
		t.Fatal("no lock while a setup is under way")
	}
	hold(false)
	hold(false)
	if there() {
		t.Fatal("the lock outlived the setup")
	}
	// Someone else's lock (the supervisor's own) is not taken over, and
	// letting go without having it removes nothing.
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	hold(true)
	hold(false)
	if !there() {
		t.Fatal("a lock that was not ours was removed")
	}
}
