package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/nativeupdate"
	"github.com/srcfl/ftw/go/internal/selfupdate"
)

func nativeFixtureRelease(t *testing.T, root, tag string) {
	t.Helper()
	dir := filepath.Join(root, "releases", tag)
	for _, name := range []string{"web", "drivers", "optimizer/native/bundle"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"ftw", "web/index.html", "drivers/BUNDLED_SOURCE.json", "optimizer/native/bundle/manifest.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	receipt := `{"tag":"` + tag + `","arch":"` + runtime.GOARCH + `","archive_sha256":"` + strings.Repeat("a", 64) + `","state_schema":7}`
	if err := os.WriteFile(filepath.Join(dir, ".ftw-release.json"), []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNativeTrialCommitsOnlyAfterReadiness(t *testing.T) {
	root := t.TempDir()
	current, next := "v0.131.0-beta.1", "v0.131.0-beta.2"
	nativeFixtureRelease(t, root, current)
	nativeFixtureRelease(t, root, next)
	m := nativeupdate.Manager{Root: root}
	if err := m.Init(current); err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(next); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := beginNativeTrial(root, next, current); err == nil {
		t.Fatal("wrong binary identity accepted")
	}
	trial, err := beginNativeTrial(root, next, next)
	if err != nil {
		t.Fatal(err)
	}
	state, err := m.Read()
	if err != nil || state.Current != current {
		t.Fatalf("trial committed before readiness: %+v %v", state, err)
	}
	checker := selfupdate.New(selfupdate.Config{CurrentVersion: next, NativeRoot: root,
		StatusPath: filepath.Join(root, "update-status.json")}, nil)
	started := time.Now().Add(-time.Minute)
	if err := checker.WriteStatus(selfupdate.UpdateStatus{State: "restarting", Target: next,
		Action: "update", StartedAt: started, PhaseStartedAt: started.Add(50 * time.Second),
		Step: 3, TotalSteps: 3, Message: "Starting the new Core once",
		Phases: []selfupdate.PhaseRecord{{Step: 1, TotalSteps: 3, Message: "Downloading verified Core release", Bytes: 24_000_000}}}); err != nil {
		t.Fatal(err)
	}
	if err := trial.complete(checker); err != nil {
		t.Fatal(err)
	}
	state, err = m.Read()
	if err != nil || state.Current != next || state.Previous != current || checker.Status().State != "done" {
		t.Fatalf("trial did not commit: %+v %v status=%+v", state, err, checker.Status())
	}
	phases := checker.Status().Phases
	if len(phases) != 2 || phases[1].Message != "Starting the new Core once" || phases[1].Step != 3 ||
		phases[1].FinishedAt.Sub(phases[1].StartedAt) < 9*time.Second {
		t.Fatalf("the start of the new Core is not recorded as a phase: %+v", phases)
	}
}

func TestNativeFallbackReportsFailedTrial(t *testing.T) {
	root := t.TempDir()
	current, next := "v0.131.0-beta.1", "v0.131.0-beta.2"
	nativeFixtureRelease(t, root, current)
	nativeFixtureRelease(t, root, next)
	m := nativeupdate.Manager{Root: root}
	if err := m.Init(current); err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(next); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	checker := selfupdate.New(selfupdate.Config{CurrentVersion: current, NativeRoot: root,
		StatusPath: filepath.Join(root, "update-status.json")}, nil)
	if err := checker.WriteStatus(selfupdate.UpdateStatus{State: "restarting", Target: next,
		Action: "update", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	reconcileNativeFallback(root, current, checker)
	if status := checker.Status(); status.State != "failed" || !strings.Contains(status.Message, "previous Core") {
		t.Fatalf("fallback status: %+v", status)
	}
}

func TestNativeRestartReportsCompletionAfterBoot(t *testing.T) {
	root := t.TempDir()
	current := "v0.131.0-beta.1"
	nativeFixtureRelease(t, root, current)
	if err := (nativeupdate.Manager{Root: root}).Init(current); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	checker := selfupdate.New(selfupdate.Config{CurrentVersion: current, NativeRoot: root,
		StatusPath:    filepath.Join(root, "update-status.json"),
		NativeRestart: func() error { restarts++; return nil }}, nil)
	if err := checker.TriggerRestart(); err != nil {
		t.Fatal(err)
	}
	if status := checker.Status(); status.State != "restarting" || status.Action != "restart" || restarts != 1 {
		t.Fatalf("restart not staged: %+v restarts=%d", status, restarts)
	}
	reconcileNativeFallback(root, current, checker)
	if status := checker.Status(); status.State != "done" || status.Step != status.TotalSteps {
		t.Fatalf("restart did not complete: %+v", status)
	}
}

func TestNativeProbationFallbackIsReportedAsAFailedUpdate(t *testing.T) {
	root := t.TempDir()
	current, next := "v0.131.0-beta.1", "v0.131.0-beta.2"
	nativeFixtureRelease(t, root, current)
	nativeFixtureRelease(t, root, next)
	m := nativeupdate.Manager{Root: root}
	if err := m.Init(current); err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(next); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if err := m.Commit(next); err != nil {
		t.Fatal(err)
	}
	// The new Core kept stopping without a clean shutdown.
	for i := 0; i < 3; i++ {
		if _, _, _, err := m.Select(); err != nil {
			t.Fatal(err)
		}
	}
	checker := selfupdate.New(selfupdate.Config{CurrentVersion: current, NativeRoot: root,
		StatusPath: filepath.Join(root, "update-status.json")}, nil)
	if err := checker.WriteStatus(selfupdate.UpdateStatus{State: "done", Target: next,
		Action: "update", StartedAt: time.Now(), Message: "Core is ready on " + next}); err != nil {
		t.Fatal(err)
	}
	reconcileNativeFallback(root, current, checker)
	if status := checker.Status(); status.State != "failed" || status.Message != next+" kept stopping after it started; "+current+" runs again" {
		t.Fatalf("probation fallback status: %+v", status)
	}
	if info := checker.Info(); info.LastFailed != next {
		t.Fatalf("last failed not reported: %+v", info)
	}
}

func TestNativeCleanExitMarksTheRoot(t *testing.T) {
	root := t.TempDir()
	markNativeCleanExit(root)
	if data, err := os.ReadFile(filepath.Join(root, ".clean-exit")); err != nil || strings.TrimSpace(string(data)) != Version {
		t.Fatalf("clean exit mark %q %v", data, err)
	}
	markNativeCleanExit("") // not native: nothing to mark
}

func TestNativeFixTrialNeverCommitsAndEndsAtItsWindow(t *testing.T) {
	root := t.TempDir()
	current, fix := "v0.131.0-beta.1", "v0.131.0-beta.1-fix.a1b2c3d4"
	nativeFixtureRelease(t, root, current)
	nativeFixtureRelease(t, root, fix)
	m := nativeupdate.Manager{Root: root}
	if err := m.Init(current); err != nil {
		t.Fatal(err)
	}
	if err := m.PrepareFix(fix, strings.Repeat("a", 64), 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	trial, err := beginNativeTrial(root, fix, fix)
	if err != nil || trial.fix == nil {
		t.Fatalf("fix trial: %+v %v", trial, err)
	}
	defer trial.timer.Stop()
	checker := selfupdate.New(selfupdate.Config{CurrentVersion: fix, NativeRoot: root,
		StatusPath: filepath.Join(root, "update-status.json")}, nil)
	if err := trial.complete(checker); err != nil {
		t.Fatal(err)
	}
	state, _ := m.Read()
	record, _ := m.ReadFix()
	if state.Current != current || state.Trial != fix || record.ReadyAt.IsZero() {
		t.Fatalf("readiness committed the fix: %+v %+v", state, record)
	}
	// Move the window into the past and arm it: Core asks for a clean stop.
	trial.fix.Until = time.Now().Add(-time.Second)
	stopped := make(chan struct{})
	trial.armFixWindow(func() { close(stopped) })
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the window did not stop Core")
	}
	state, _ = m.Read()
	record, _ = m.ReadFix()
	if state.Trial != "" || state.Current != current || record.Result != nativeupdate.FixResultWindowEnded {
		t.Fatalf("window end: %+v %+v", state, record)
	}
	// The base Core starts next and settles the record.
	if trial, err := beginNativeTrial(root, "", current); err != nil || trial != nil {
		t.Fatalf("base start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "releases", fix)); !os.IsNotExist(err) {
		t.Fatalf("fix files left: %v", err)
	}
}

func TestNativeFixTrialRefusesAnUnpreparedFix(t *testing.T) {
	root := t.TempDir()
	current, fix := "v0.131.0-beta.1", "v0.131.0-beta.1-fix.a1b2c3d4"
	nativeFixtureRelease(t, root, current)
	nativeFixtureRelease(t, root, fix)
	m := nativeupdate.Manager{Root: root}
	if err := m.Init(current); err != nil {
		t.Fatal(err)
	}
	// Slots name the fix as a trial, but no fix record says so.
	if err := os.WriteFile(filepath.Join(root, "slots.json"), []byte(`{"current":"`+current+`","trial":"`+fix+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := beginNativeTrial(root, fix, fix); err == nil {
		t.Fatal("an unprepared fix started")
	}
}

func TestFixTrialsNeedTheLauncherFeature(t *testing.T) {
	t.Setenv(nativeupdate.LauncherFeatures, "")
	if fixTrialsHere() {
		t.Fatal("fix trials without the launcher feature")
	}
	t.Setenv(nativeupdate.LauncherFeatures, nativeupdate.LauncherFixTrials)
	if _, err := os.Stat("/.dockerenv"); err != nil && !fixTrialsHere() {
		t.Fatal("the launcher feature was ignored")
	}
}

func TestNativeCleanExitOfAFixNamesTheReleaseThatStartsNext(t *testing.T) {
	root := t.TempDir()
	current := "v0.131.0-beta.1"
	nativeFixtureRelease(t, root, current)
	if err := (nativeupdate.Manager{Root: root}).Init(current); err != nil {
		t.Fatal(err)
	}
	old := Version
	Version = "v0.131.0-beta.1-fix.a1b2c3d4"
	t.Cleanup(func() { Version = old })
	markNativeCleanExit(root)
	if data, err := os.ReadFile(filepath.Join(root, ".clean-exit")); err != nil || strings.TrimSpace(string(data)) != current {
		t.Fatalf("clean exit mark %q %v", data, err)
	}
}
