package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/state"
	"gopkg.in/yaml.v3"
)

func TestImportPreservesLegacySettingsForImageRollback(t *testing.T) {
	dir := t.TempDir()
	path, database := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.db")
	raw := []byte(minimalYAML + "\ncaldav:\n  enabled: true\n  calendar_path: /house/energy/\n  poll_interval_s: 300\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := InitializeStorage(path, database, cfg, st); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var previous, migrated map[string]any
	if err := yaml.Unmarshal(raw, &previous); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(after, &migrated); err != nil {
		t.Fatal(err)
	}
	delete(migrated, "config_database")
	if !reflect.DeepEqual(previous, migrated) {
		t.Fatalf("image rollback lost the original YAML settings: before=%v after=%v", previous, migrated)
	}
}

func TestUpgradeRetryImportsSettingsSavedByTheRolledBackCore(t *testing.T) {
	dir := t.TempDir()
	path, database := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.db")
	if err := os.WriteFile(path, []byte(minimalYAML), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	first, err := InitializeStorage(path, database, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	first.Site.Name = "Saved in SQLite"
	if err := SaveStored(st, path, first); err != nil {
		t.Fatal(err)
	}
	// Older Core ignores config_database, then removes it when saving its own
	// typed YAML. Its explicit Settings save must survive the next upgrade.
	oldSave := "site:\n  name: Saved after rollback\nfuse:\n  max_amps: 20\n"
	if err := os.WriteFile(path, []byte(oldSave), 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	retried, err := InitializeStorage(path, database, legacy, st)
	if err != nil {
		t.Fatal(err)
	}
	if retried.Site.Name != "Saved after rollback" || retried.Fuse.MaxAmps != 20 || retried.Revision <= first.Revision {
		t.Fatalf("retry reused stale imported settings: site=%s amps=%v revision=%d", retried.Site.Name, retried.Fuse.MaxAmps, retried.Revision)
	}
}

func TestSQLiteImportPreservesConfigAndRuntimeState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	database := filepath.Join(dir, "state.db")
	cfg, err := Parse([]byte(minimalYAML+`
app_link:
  enabled: false
planner:
  enabled: true
  pv_forecast_safety_k: 0
weather:
  latitude: 59
  longitude: 18
  pv_arrays: []
ev_charger:
  provider: easee
  username: test
`), dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runtimeValues := map[string]string{"ev_charger_password": "old-ev-secret", "lan_auth_password": "old-hash", "forecast/site_id": "stable-site", "forecast/energyplan_state_v1": "{ \"opaque\": true }", "loadmodel/state_utc:home": "learned"}
	for k, v := range runtimeValues {
		if err := st.SaveConfig(k, v); err != nil {
			t.Fatal(err)
		}
	}
	cfg.EVCharger.Password = "old-ev-secret"
	before, _ := json.Marshal(cfg)
	cfg, err = InitializeStorage(path, database, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	stripped := *reloaded
	stripped.Drivers = append([]Driver(nil), reloaded.Drivers...)
	for i := range stripped.Drivers {
		if stripped.Drivers[i].CredentialOwner == "" {
			t.Fatalf("import left driver %q without credential_owner", stripped.Drivers[i].Name)
		}
		stripped.Drivers[i].CredentialOwner = ""
	}
	after, _ := json.Marshal(&stripped)
	if string(before) != string(after) {
		t.Fatalf("config meaning changed across SQLite import\nbefore=%s\nafter=%s", before, after)
	}
	if reloaded.LANPasswordHash != "old-hash" || reloaded.Revision != 1 {
		t.Fatal("missing private credential or revision")
	}
	for k, want := range runtimeValues {
		if got, _ := st.LoadConfig(k); got != want {
			t.Fatalf("runtime %s changed", k)
		}
	}
	for _, file := range []string{path, database} {
		if fi, err := os.Stat(file); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0600) {
			t.Fatalf("owner-only config: %s %v", file, err)
		}
	}
	cfg.Site.Name = "Saved in SQLite"
	cfg.EVCharger.Password = "new-ev-secret"
	if err := SaveStored(st, path, cfg); err != nil {
		t.Fatal(err)
	}
	// Even invalid values in the old seed do not override the committed config.
	if err := os.WriteFile(path, []byte("config_database: state.db\nsite:\n  smoothing_alpha: invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Site.Name != "Saved in SQLite" || reloaded.EVCharger.Password != "new-ev-secret" {
		t.Fatal("YAML overrode SQLite")
	}
	if got, _ := st.LoadConfig("ev_charger_password"); got != "new-ev-secret" {
		t.Fatal("legacy credential row diverged")
	}
}

func TestSQLiteAuthorityNeverFallsBackToYAML(t *testing.T) {
	for _, content := range []string{"", "not a database"} {
		t.Run(content, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(minimalYAML+"\nconfig_database: missing.db\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if content != "" {
				if err := os.WriteFile(filepath.Join(dir, "missing.db"), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Load(path); err == nil {
				t.Fatal("missing/corrupt authority fell back to YAML")
			}
		})
	}
}

func TestInterruptedImportReusesCommittedConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(minimalYAML), 0600); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(dir, "state.db")
	st, err := state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg, err := Parse([]byte(minimalYAML), dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConfigDatabase = database
	cfg.Site.Name = "Already committed"
	if err := saveStored(st, path, cfg, fmt.Sprintf("%x", sha256.Sum256([]byte(minimalYAML)))); err != nil {
		t.Fatal(err)
	}
	old, err := Parse([]byte(minimalYAML), dir)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := InitializeStorage(path, database, old, st)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Site.Name != "Already committed" || recovered.Revision != 1 {
		t.Fatal("old YAML was imported twice")
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "config_database: state.db") {
		t.Fatalf("authority pointer: %v", err)
	}
}

func importedLiveSettings(t *testing.T) (path, database string, st *state.Store) {
	t.Helper()
	dir := t.TempDir()
	path, database = filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.db")
	if err := os.WriteFile(path, []byte(minimalYAML), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err = state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, err = InitializeStorage(path, database, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Site.Name = "Live Settings"
	if err := SaveStored(st, path, cfg); err != nil {
		t.Fatal(err)
	}
	return path, database, st
}

func TestMissingSeedReloadsLiveSettingsAndRewritesLocator(t *testing.T) {
	path, database, st := importedLiveSettings(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("missing seed started setup over live Settings: %v", err)
	}
	if loaded.Site.Name != "Live Settings" {
		t.Fatalf("missing seed ignored SQLite: %q", loaded.Site.Name)
	}
	got, err := InitializeStorage(path, database, loaded, st)
	if err != nil {
		t.Fatal(err)
	}
	if got.Site.Name != "Live Settings" || got.Revision < 2 {
		t.Fatalf("missing seed clobbered Settings: site=%q revision=%d", got.Site.Name, got.Revision)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "config_database:") {
		t.Fatalf("locator not rewritten: %s %v", raw, err)
	}
	reloaded, err := Load(path)
	if err != nil || reloaded.Site.Name != "Live Settings" {
		t.Fatalf("rewritten locator lost Settings: %v %v", reloaded, err)
	}
}

func TestMissingSeedWithoutSettingsStillFailsLoad(t *testing.T) {
	dir := t.TempDir()
	path, database := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.db")
	st, err := state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("empty sibling database hid first-run setup")
	}
}

func TestEditedLeftoverSeedDoesNotOverrideLiveSettings(t *testing.T) {
	path, database, st := importedLiveSettings(t)
	edited := "site:\n  name: Edited leftover\nfuse:\n  max_amps: 63\n# Settings live in SQLite. Use FTW Settings to change them.\n"
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := InitializeStorage(path, database, loaded, st)
	if err != nil {
		t.Fatal(err)
	}
	if got.Site.Name != "Live Settings" || got.Fuse.MaxAmps != 16 {
		t.Fatalf("edited leftover overwrote Settings: site=%q amps=%v", got.Site.Name, got.Fuse.MaxAmps)
	}
	reloaded, err := Load(path)
	if err != nil || reloaded.Site.Name != "Live Settings" {
		t.Fatalf("locator rewrite lost Settings: %v %v", reloaded, err)
	}
}

func TestWizardSeedDoesNotOverrideLiveSettings(t *testing.T) {
	path, database, st := importedLiveSettings(t)
	wizard := &Config{
		Site: Site{
			Name:                 "Wizard Home",
			ControlIntervalS:     5,
			GridToleranceW:       42,
			WatchdogTimeoutS:     60,
			SmoothingAlpha:       0.3,
			Gain:                 0.5,
			SlewRateW:            500,
			MinDispatchIntervalS: 5,
		},
		Fuse: Fuse{MaxAmps: 25, Phases: 3, Voltage: 230},
		API:  API{Port: 8080},
	}
	if err := SaveAtomic(path, wizard); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := InitializeStorage(path, database, loaded, st)
	if err != nil {
		t.Fatal(err)
	}
	if got.Site.Name != "Live Settings" || got.Fuse.MaxAmps != 16 {
		t.Fatalf("wizard seed overwrote Settings: site=%q amps=%v", got.Site.Name, got.Fuse.MaxAmps)
	}
	reloaded, err := Load(path)
	if err != nil || reloaded.Site.Name != "Live Settings" {
		t.Fatalf("wizard locator lost Settings: %v %v", reloaded, err)
	}
}

// guideSeed is the YAML a setup guide leaves on a box set up without a house
// password, with the three timings it chose.
func guideSeed(t *testing.T, intervalS int, slewW float64, holdoffS int) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := &Config{
		Site: Site{
			Name:                 "Guide Home",
			ControlIntervalS:     intervalS,
			GridToleranceW:       42,
			WatchdogTimeoutS:     60,
			SmoothingAlpha:       0.3,
			Gain:                 0.5,
			SlewRateW:            slewW,
			MinDispatchIntervalS: holdoffS,
		},
		Fuse: Fuse{MaxAmps: 25, Phases: 3, Voltage: 230},
		API:  API{Port: 8080},
	}
	if err := SaveAtomic(path, cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Only the old guide's 5 s / 500 W / 5 s marks a guide seed. The guide now
// writes Core's defaults, which an older Core also saves for an untuned home.
func TestWizardOrDefaultSeedKnowsOnlyTheOldGuide(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		want bool
	}{
		{"guide up to 0.175", guideSeed(t, 5, 500, 5), true},
		{"guide now, or an older Core's save", guideSeed(t, 2, 3000, 2), false},
		{"owner changed one timing", guideSeed(t, 5, 3000, 5), false},
		{"no seed", nil, false},
	} {
		if got := wizardOrDefaultSeed(tc.raw); got != tc.want {
			t.Errorf("%s: wizardOrDefaultSeed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// After a rollback an older Core saves its typed YAML with Core's default
// timings, the same values the guide now writes. That save must import.
func TestRollbackSaveWithDefaultTimingsImports(t *testing.T) {
	path, database, st := importedLiveSettings(t)
	old, err := Parse([]byte(minimalYAML), filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if old.Site.ControlIntervalS != 2 || old.Site.SlewRateW != 3000 || old.Site.MinDispatchIntervalS != 2 {
		t.Fatalf("defaults moved: %d / %v / %d", old.Site.ControlIntervalS, old.Site.SlewRateW, old.Site.MinDispatchIntervalS)
	}
	old.Site.Name = "Saved after rollback"
	if err := SaveAtomic(path, old); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := InitializeStorage(path, database, loaded, st)
	if err != nil {
		t.Fatal(err)
	}
	if got.Site.Name != "Saved after rollback" {
		t.Fatalf("older Core's save was dropped as a guide seed: site=%q", got.Site.Name)
	}
}

func TestRecoveryCannotSubstituteAnotherConfigAtTheSameRevision(t *testing.T) {
	root := t.TempDir()
	var first *Config
	var firstSeed, firstDatabase string
	for _, name := range []string{"first", "different"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		database := filepath.Join(dir, "state.db")
		seed := filepath.Join(dir, "config.yaml")
		st, err := state.Open(database)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := Parse([]byte(minimalYAML), dir)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Site.Name = name
		if _, err := InitializeStorage(seed, database, cfg, st); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if name == "first" {
			first, err = Load(seed)
			if err != nil {
				t.Fatal(err)
			}
			firstSeed, firstDatabase = seed, database
		} else {
			// Simulate recovery replacing both databases after Load but before open.
			// A config-only replacement now fails even earlier on the history binding.
			raw, err := os.ReadFile(database)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(firstDatabase, raw, 0600); err != nil {
				t.Fatal(err)
			}
			history, err := os.ReadFile(state.HistoryDatabasePath(database))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(state.HistoryDatabasePath(firstDatabase), history, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	recovered, err := state.Open(firstDatabase)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if _, err := InitializeStorage(firstSeed, firstDatabase, first, recovered); err == nil {
		t.Fatal("different config with the same revision replaced the loaded settings")
	}
}

func TestDropRetiredSettingsDeletesTheAskWhyKey(t *testing.T) {
	dir := t.TempDir()
	path, database := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.db")
	if err := os.WriteFile(path, []byte(minimalYAML), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := InitializeStorage(path, database, cfg, st); err != nil {
		t.Fatal(err)
	}
	// Settings saved by a Core that still had Ask why.
	current, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(current.Document, &doc); err != nil {
		t.Fatal(err)
	}
	doc["config"].(map[string]any)["assistant"] = map[string]any{"enabled": true, "api_key": "sk-or-v1-secret"}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveConfiguration(raw, current.Revision, nil); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadStored(database, dir)
	if err != nil {
		t.Fatal(err)
	}

	removed, err := DropRetiredSettings(st, path, loaded)
	if err != nil || len(removed) != 1 || removed[0] != "Ask why settings and API key" {
		t.Fatalf("DropRetiredSettings = %v, %v; want the Ask why settings", removed, err)
	}
	after, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after.Document), "sk-or-v1-secret") || strings.Contains(string(after.Document), `"assistant"`) {
		t.Fatalf("stored settings still carry Ask why: %s", after.Document)
	}
	reloaded, err := loadStored(database, dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Site.Name != loaded.Site.Name {
		t.Fatalf("site name %q, want %q", reloaded.Site.Name, loaded.Site.Name)
	}
	if removed, err := DropRetiredSettings(st, path, reloaded); err != nil || len(removed) != 0 {
		t.Fatalf("second DropRetiredSettings = %v, %v; want nothing", removed, err)
	}
}

// A box that stored zero timings before they counted as unset must still boot.
// Slew stays 0, because zero slew means "no limit".
func TestStoredZeroTimingsLoadAsDefaults(t *testing.T) {
	path, _, st := importedLiveSettings(t)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Site.ControlIntervalS, cfg.Site.WatchdogTimeoutS, cfg.Site.SlewRateW = 0, 0, 0
	if err := SaveStored(st, path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Site.ControlIntervalS != 2 || got.Site.WatchdogTimeoutS != 60 || got.Site.SlewRateW != 0 {
		t.Fatalf("reloaded interval=%d watchdog=%d slew=%v, want 2, 60, 0",
			got.Site.ControlIntervalS, got.Site.WatchdogTimeoutS, got.Site.SlewRateW)
	}
}

// A home that never set VAT pays the Swedish 25 %. One that sets 0 %, such
// as a business that reclaims VAT, keeps 0 % through a save and a reload.
func TestStoredVATKeepsZeroApartFromUnset(t *testing.T) {
	path, _, st := importedLiveSettings(t)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Price = &Price{Provider: "sourceful"}
	if got := cfg.Price.VAT(); got != 25 {
		t.Fatalf("unset VAT = %v, want 25", got)
	}
	zero := 0.0
	cfg.Price.VATPercent = &zero
	if err := SaveStored(st, path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Price.VAT() != 0 {
		t.Fatalf("stored 0 %% VAT reloads as %v", got.Price.VAT())
	}
	got.Price.VATPercent = nil
	if err := SaveStored(st, path, got); err != nil {
		t.Fatal(err)
	}
	if got, err = Load(path); err != nil || got.Price.VAT() != 25 {
		t.Fatalf("cleared VAT reloads as %v (%v), want 25", got.Price.VAT(), err)
	}
	var nilPrice *Price
	if nilPrice.VAT() != 25 {
		t.Fatal("no price section gives no default VAT")
	}
}
