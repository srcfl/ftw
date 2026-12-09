package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/nativeupdate"
	"github.com/srcfl/ftw/go/internal/selfupdate"
	"github.com/srcfl/ftw/go/internal/state"
)

const (
	settingsBase = "v0.131.0-beta.1"
	settingsFix  = "v0.131.0-beta.1-fix.a1b2c3d4"
)

// settingsBox is a native root on settingsBase with fix settingsFix
// installed, and a data directory whose seed names state.db.
func settingsBox(t *testing.T) (root, configPath string, m nativeupdate.Manager) {
	t.Helper()
	root = t.TempDir()
	nativeFixtureRelease(t, root, settingsBase)
	nativeFixtureRelease(t, root, settingsFix)
	m = nativeupdate.Manager{Root: root}
	if err := m.Init(settingsBase); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	configPath = filepath.Join(data, "config.yaml")
	if err := os.WriteFile(configPath, []byte("config_database: state.db\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	saveSettings(t, filepath.Join(data, "state.db"), `{"config":{"name":"before"}}`)
	return root, configPath, m
}

func saveSettings(t *testing.T, path, doc string) {
	t.Helper()
	st, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	current, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveConfiguration([]byte(doc), current.Revision, nil); err != nil {
		t.Fatal(err)
	}
}

// runFix takes the fix through a trial the way the launcher and Core do,
// and ends it with end.
func runFix(t *testing.T, m nativeupdate.Manager, end func()) {
	t.Helper()
	if err := m.PrepareFix(settingsFix, strings.Repeat("a", 64), 30, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginFix(settingsFix); err != nil {
		t.Fatal(err)
	}
	end()
	if _, err := m.ReconcileFix(); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsComeBackAfterAFixTrialWithoutKeep(t *testing.T) {
	root, configPath, m := settingsBox(t)
	if err := saveFixSettings(root, configPath, settingsFix); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(fixSettingsPath(configPath)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("copy %v %v", info, err)
	}
	database := filepath.Join(filepath.Dir(configPath), "state.db")
	runFix(t, m, func() {
		// The fix changes the settings and the seed during its trial.
		saveSettings(t, database, `{"config":{"name":"during"}}`)
		if err := os.WriteFile(configPath, []byte("config_database: state.db\n# fix\n"), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := m.EndFix(settingsFix, nativeupdate.FixResultWindowEnded); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := m.Select(); err != nil {
			t.Fatal(err)
		}
	})
	if !restoreFixSettings(root, configPath) {
		t.Fatal("settings were not put back")
	}
	got, err := state.ReadConfiguration(database)
	if err != nil || string(got.Document) != `{"config":{"name":"before"}}` || got.Revision != 3 {
		t.Fatalf("settings %+v %v", got, err)
	}
	if seed, _ := os.ReadFile(configPath); string(seed) != "config_database: state.db\n" {
		t.Fatalf("seed %q", seed)
	}
	if info, _ := os.Stat(configPath); info.Mode().Perm() != 0o640 {
		t.Fatalf("seed mode %v", info.Mode())
	}
	if _, err := os.Stat(fixSettingsPath(configPath)); !os.IsNotExist(err) {
		t.Fatalf("copy left behind: %v", err)
	}
}

func TestSettingsStayWhenTheOwnerKeepsTheFix(t *testing.T) {
	root, configPath, m := settingsBox(t)
	if err := saveFixSettings(root, configPath, settingsFix); err != nil {
		t.Fatal(err)
	}
	// While the trial runs, the copy waits.
	if err := m.PrepareFix(settingsFix, strings.Repeat("a", 64), 30, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginFix(settingsFix); err != nil {
		t.Fatal(err)
	}
	if restoreFixSettings(root, configPath) {
		t.Fatal("restored during the trial")
	}
	if _, err := os.Stat(fixSettingsPath(configPath)); err != nil {
		t.Fatalf("copy removed during the trial: %v", err)
	}
	database := filepath.Join(filepath.Dir(configPath), "state.db")
	saveSettings(t, database, `{"config":{"name":"during"}}`)
	if err := m.KeepFix(settingsFix); err != nil {
		t.Fatal(err)
	}
	if restoreFixSettings(root, configPath) {
		t.Fatal("restored after keep")
	}
	if got, _ := state.ReadConfiguration(database); string(got.Document) != `{"config":{"name":"during"}}` {
		t.Fatalf("settings %s", got.Document)
	}
	if _, err := os.Stat(fixSettingsPath(configPath)); !os.IsNotExist(err) {
		t.Fatalf("copy left behind: %v", err)
	}
}

func TestSettingsStayWhenTheFixNeverRan(t *testing.T) {
	root, configPath, m := settingsBox(t)
	if err := saveFixSettings(root, configPath, settingsFix); err != nil {
		t.Fatal(err)
	}
	if err := m.PrepareFix(settingsFix, strings.Repeat("a", 64), 30, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.CancelFix(settingsFix); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(filepath.Dir(configPath), "state.db")
	saveSettings(t, database, `{"config":{"name":"owner"}}`)
	if restoreFixSettings(root, configPath) {
		t.Fatal("restored for a fix that never ran")
	}
	if got, _ := state.ReadConfiguration(database); string(got.Document) != `{"config":{"name":"owner"}}` {
		t.Fatalf("settings %s", got.Document)
	}
}

// A copy that still has to go back is never replaced: a new trial waits
// until the box has put the old settings back.
func TestANewFixWaitsForTheOldSettingsToGoBack(t *testing.T) {
	root, configPath, m := settingsBox(t)
	const next = "v0.131.0-beta.1-fix.b1b2c3d4"
	nativeFixtureRelease(t, root, next)
	if err := saveFixSettings(root, configPath, settingsFix); err != nil {
		t.Fatal(err)
	}
	// While the first trial is staged or runs, no second copy.
	if err := m.PrepareFix(settingsFix, strings.Repeat("a", 64), 30, nil); err != nil {
		t.Fatal(err)
	}
	if err := saveFixSettings(root, configPath, next); err == nil || !strings.Contains(err.Error(), "has not ended") {
		t.Fatalf("copy during a staged trial: %v", err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginFix(settingsFix); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(filepath.Dir(configPath), "state.db")
	saveSettings(t, database, `{"config":{"name":"during"}}`)
	if err := m.EndFix(settingsFix, nativeupdate.FixResultReverted); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReconcileFix(); err != nil {
		t.Fatal(err)
	}
	// The trial ended without keep, and the box has not put the settings
	// back yet, as when the restore at start failed.
	err := saveFixSettings(root, configPath, next)
	if err == nil || !strings.Contains(err.Error(), "still has to put back the settings from before "+settingsFix) {
		t.Fatalf("a pending copy was replaced: %v", err)
	}
	if !restoreFixSettings(root, configPath) {
		t.Fatal("settings were not put back")
	}
	if got, _ := state.ReadConfiguration(database); string(got.Document) != `{"config":{"name":"before"}}` {
		t.Fatalf("settings %s", got.Document)
	}
	if err := saveFixSettings(root, configPath, next); err != nil {
		t.Fatal("after the restore:", err)
	}
	// A copy nothing needs, such as one left from a kept fix, is replaced.
	if err := m.PrepareFix(next, strings.Repeat("a", 64), 30, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginFix(next); err != nil {
		t.Fatal(err)
	}
	if err := m.KeepFix(next); err != nil {
		t.Fatal(err)
	}
	if err := saveFixSettings(root, configPath, settingsFix); err != nil {
		t.Fatal("a stale copy blocked a new one:", err)
	}
}

// A kept fix that is previous returns as a rollback and commits like a
// release, even after a newer fix's trial replaced its record.
func TestNativeKeptFixReturnsAsARollback(t *testing.T) {
	root := t.TempDir()
	base, older, newer := "v0.131.0-beta.1", "v0.131.0-beta.1-fix.a1b2c3d4", "v0.131.0-beta.1-fix.b1b2c3d4"
	for _, tag := range []string{base, older, newer} {
		nativeFixtureRelease(t, root, tag)
	}
	m := nativeupdate.Manager{Root: root}
	if err := m.Init(base); err != nil {
		t.Fatal(err)
	}
	for _, fix := range []string{older, newer} {
		if err := m.PrepareFix(fix, strings.Repeat("a", 64), 30, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := m.Select(); err != nil {
			t.Fatal(err)
		}
		trial, err := beginNativeTrial(root, fix, fix)
		if err != nil || trial.fix == nil {
			t.Fatalf("%s: %+v %v", fix, trial, err)
		}
		trial.timer.Stop()
		if err := m.KeepFix(fix); err != nil {
			t.Fatal(err)
		}
	}
	if next, err := m.PrepareRollback(); err != nil || next != older {
		t.Fatalf("rollback %q %v", next, err)
	}
	if _, _, _, err := m.Select(); err != nil {
		t.Fatal(err)
	}
	trial, err := beginNativeTrial(root, older, older)
	if err != nil || trial == nil || trial.fix != nil {
		t.Fatalf("returning kept fix: %+v %v", trial, err)
	}
	checker := selfupdate.New(selfupdate.Config{CurrentVersion: older, NativeRoot: root,
		StatusPath: filepath.Join(root, "update-status.json")}, nil)
	if err := trial.complete(checker); err != nil {
		t.Fatal(err)
	}
	if state, _ := m.Read(); state.Current != older || state.Previous != newer {
		t.Fatalf("slots %+v", state)
	}
}
