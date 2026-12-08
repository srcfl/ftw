package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/bootincident"
	"github.com/srcfl/ftw/go/internal/nativeupdate"
)

const observedInvocation = "0123456789abcdef0123456789abcdef"

func TestSystemdStopRecordsOnlyObservedFailures(t *testing.T) {
	for _, test := range []struct {
		name, result, code, status string
		want                       bootincident.Kind
	}{
		{"nonzero exit", "exit-code", "exited", "2", bootincident.ProcessExit},
		{"segfault", "core-dump", "dumped", "SEGV", bootincident.ProcessSignal},
		{"memory", "oom-kill", "killed", "KILL", bootincident.OutOfMemory},
		{"stop", "success", "killed", "TERM", ""},
		{"external kill", "signal", "killed", "KILL", ""},
		{"power interruption", "", "", "", ""},
		{"timeout while stopping", "timeout", "killed", "TERM", ""},
		{"untrusted status", "exit-code", "exited", "/path", ""},
		{"untrusted alternate code", "exit-code", "exited", "+2", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if !markActive(root, "v0.182.0-beta.1", observedInvocation) {
				t.Fatal("could not write invocation marker")
			}
			env := map[string]string{
				"INVOCATION_ID":  observedInvocation,
				"SERVICE_RESULT": test.result, "EXIT_CODE": test.code, "EXIT_STATUS": test.status,
			}
			recordServiceExit(root, func(key string) string { return env[key] })
			got, err := bootincident.Load(root)
			if test.want == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("wrote an unproven failure: %#v %v", got, err)
				}
			} else if err != nil || got.Kind != test.want || got.Release != "v0.182.0-beta.1" {
				t.Fatalf("wrong stop receipt: %#v %v", got, err)
			}
			active := readActive(root)
			if active.observed != (test.want != "") || test.want == "" && active.invocation != "" {
				t.Fatalf("wrong stop marker: %+v", active)
			}
		})
	}
}

func TestStaleStopCannotAttachExitToNewInvocation(t *testing.T) {
	root := t.TempDir()
	markActive(root, "v0.182.0-beta.1", observedInvocation)
	env := map[string]string{
		"INVOCATION_ID": strings.Repeat("f", 32), "SERVICE_RESULT": "exit-code",
		"EXIT_CODE": "exited", "EXIT_STATUS": "1",
	}
	recordServiceExit(root, func(key string) string { return env[key] })
	if _, err := bootincident.Load(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accepted stale stop: %v", err)
	}
	if readActive(root).invocation != observedInvocation {
		t.Fatal("stale hook removed another invocation")
	}
}

func TestInterruptedTrialShowsFallbackWithoutCallingItACrash(t *testing.T) {
	root := t.TempDir()
	current, candidate := "v0.181.0", "v0.182.0-beta.1"
	testRelease(t, root, current)
	testRelease(t, root, candidate)
	manager := nativeupdate.Manager{Root: root}
	if err := manager.Init(current); err != nil {
		t.Fatal(err)
	}
	if err := manager.Prepare(candidate); err != nil {
		t.Fatal(err)
	}
	if _, _, trial, err := manager.Select(); err != nil || !trial {
		t.Fatalf("trial %t %v", trial, err)
	}
	var started string
	if err := run(root, "", "", "", nil, func(path string, _ []string, _ []string) error {
		started = path
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	receipt, err := bootincident.Load(root)
	if err != nil || receipt.Kind != bootincident.TrialInterrupted || receipt.Release != candidate ||
		receipt.NextRelease != current || receipt.ExitCode != nil || !strings.Contains(started, current) {
		t.Fatalf("receipt %#v start %s error %v", receipt, started, err)
	}
	if err := run(root, "", "", "", []string{"incident"}, func(_ string, _ []string, _ []string) error {
		t.Fatal("local incident reader must not start Core")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExecFailedReceiptNamesSelectedFallback(t *testing.T) {
	root := t.TempDir()
	current, candidate := "v0.181.0", "v0.182.0-beta.1"
	testRelease(t, root, current)
	testRelease(t, root, candidate)
	manager := nativeupdate.Manager{Root: root}
	if err := manager.Init(current); err != nil {
		t.Fatal(err)
	}
	if err := manager.Prepare(candidate); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INVOCATION_ID", observedInvocation)
	starts := 0
	if err := launch(root, "", "", nil, func(_ string, _ []string, _ []string) error {
		starts++
		if starts == 1 {
			return errors.New("test-only raw path /private/example")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if starts != 2 || readActive(root).release != current {
		t.Fatalf("starts %d, active release %q", starts, readActive(root).release)
	}
	got, err := bootincident.Load(root)
	if err != nil || got.Kind != bootincident.ExecFailed || got.Release != candidate ||
		got.NextRelease != current || got.ExitCode != nil {
		t.Fatalf("receipt %+v %v", got, err)
	}
	body, err := os.ReadFile(filepath.Join(root, bootincident.Filename))
	if err != nil || strings.Contains(string(body), "private/example") {
		t.Fatalf("receipt contains process details: %s %v", body, err)
	}
}

func TestRecoveryKeepsOnlyTheMatchingObservedExit(t *testing.T) {
	root := t.TempDir()
	candidate, previous := "v0.182.0-beta.1", "v0.181.0"
	env := map[string]string{
		"INVOCATION_ID": observedInvocation, "SERVICE_RESULT": "exit-code",
		"EXIT_CODE": "exited", "EXIT_STATUS": "9",
	}
	if !markActive(root, candidate, observedInvocation) {
		t.Fatal("could not write invocation")
	}
	recordServiceExit(root, func(key string) string { return env[key] })
	recordRecovery(root, bootincident.TrialInterrupted, candidate, previous)
	got, err := bootincident.Load(root)
	if err != nil || got.Kind != bootincident.ProcessExit || got.ExitCode == nil ||
		*got.ExitCode != 9 || got.NextRelease != previous {
		t.Fatalf("receipt %+v %v", got, err)
	}

	// A later start can lose power before systemd observes its exit. The
	// previous exit record does not establish the cause of this interruption.
	if !markActive(root, candidate, strings.Repeat("f", 32)) {
		t.Fatal("could not write new invocation")
	}
	recordRecovery(root, bootincident.TrialInterrupted, candidate, previous)
	got, err = bootincident.Load(root)
	if err != nil || got.Kind != bootincident.TrialInterrupted ||
		got.ExitCode != nil || got.NextRelease != previous {
		t.Fatalf("receipt %+v %v", got, err)
	}
}

func TestRequestedRollbackIsNotReportedAsAFailure(t *testing.T) {
	root := t.TempDir()
	current, previous := "v0.182.0-beta.1", "v0.181.0"
	recordSelection(root, nativeupdate.Slots{
		Current: current, Previous: previous, Next: previous,
	}, previous, true)
	if _, err := bootincident.Load(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reported a requested rollback as a fault: %v", err)
	}
}
