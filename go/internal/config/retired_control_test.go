package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/state"
)

// planner.legacy_dispatch and the older planner.use_energy_dispatch chose a
// dispatch path that is gone. Either key is dropped with one notice, and the
// rest of the planner section still counts.
func TestRemovedDispatchChoiceIsDroppedWithANotice(t *testing.T) {
	for _, tc := range []struct {
		name, planner string
		wantNotice    bool
	}{
		{"legacy dispatch", "  legacy_dispatch: true\n", true},
		{"the older key", "  use_energy_dispatch: false\n", true},
		{"both", "  legacy_dispatch: true\n  use_energy_dispatch: true\n", true},
		{"a value FTW never wrote", "  legacy_dispatch: maybe\n", true},
		{"neither", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Parse([]byte(minimalYAML+"planner:\n  enabled: true\n"+tc.planner), "/tmp")
			if err != nil {
				t.Fatal(err)
			}
			if c.Planner == nil || !c.Planner.Enabled {
				t.Fatalf("planner = %+v, want it enabled", c.Planner)
			}
			if tc.wantNotice != (len(c.Retired) == 1 && strings.Contains(c.Retired[0], "legacy_dispatch")) || !tc.wantNotice && len(c.Retired) != 0 {
				t.Fatalf("retired notices = %q, want a legacy_dispatch notice: %v", c.Retired, tc.wantNotice)
			}
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "_dispatch\"") {
				t.Fatalf("a removed key survives loading: %s", raw)
			}
		})
	}
}

// Settings live in state.db after first boot. A stored choice of dispatch
// path and the never-read battery weight must leave the stored document.
func TestStoredRetiredControlSettingsMigrateAndAreDeleted(t *testing.T) {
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
	// Settings saved by a Core that still had these keys.
	current, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(current.Document, &doc); err != nil {
		t.Fatal(err)
	}
	stored := doc["config"].(map[string]any)
	stored["planner"] = map[string]any{"enabled": true, "mode": "cheap_charge", "legacy_dispatch": true, "use_energy_dispatch": false}
	stored["batteries"] = map[string]any{"ferroamp": map[string]any{"soc_min": 0.1, "weight": 2.0}}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveConfiguration(raw, current.Revision, nil); err != nil {
		t.Fatal(err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("stored retired control settings stopped startup: %v", err)
	}
	if loaded.Planner == nil || loaded.Planner.Mode != "passive_arbitrage" {
		t.Fatalf("planner = %+v; the stored removed mode would stop planning", loaded.Planner)
	}
	if len(loaded.Retired) != 2 {
		t.Fatalf("retired notices = %q; want the planner mode and the dispatch choice", loaded.Retired)
	}
	if _, err := InitializeStorage(path, database, loaded, st); err != nil {
		t.Fatalf("startup storage check after migrating retired settings: %v", err)
	}

	removed, err := DropRetiredSettings(st, path, loaded)
	if err != nil || len(removed) != 4 {
		t.Fatalf("DropRetiredSettings = %v, %v; want the planner mode, both dispatch keys and the battery weight", removed, err)
	}
	after, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after.Document), "_dispatch\"") ||
		strings.Contains(string(after.Document), "cheap_charge") ||
		strings.Contains(string(after.Document), `"weight"`) {
		t.Fatalf("stored settings still carry removed control settings: %s", after.Document)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if soc := reloaded.Batteries["ferroamp"].SoCMin; soc == nil || *soc != 0.1 {
		t.Fatalf("battery soc_min = %v; deleting the weight lost the battery's other settings", soc)
	}
	if len(reloaded.Retired) != 0 {
		t.Fatalf("retired notices after cleanup = %q", reloaded.Retired)
	}
	if removed, err := DropRetiredSettings(st, path, reloaded); err != nil || len(removed) != 0 {
		t.Fatalf("second DropRetiredSettings = %v, %v; want nothing", removed, err)
	}
}

// planner.mode cheap_charge is gone. The planner would refuse it and the box
// would run without a plan, so loading and saving both make it passive
// arbitrage, which took over from it.
func TestRemovedPlannerModePlansInPassiveArbitrage(t *testing.T) {
	c, err := Parse([]byte(minimalYAML+"planner:\n  enabled: true\n  mode: cheap_charge\n"), "/tmp")
	if err != nil {
		t.Fatal(err)
	}
	if c.Planner.Mode != "passive_arbitrage" {
		t.Fatalf("planner.mode = %q", c.Planner.Mode)
	}
	if len(c.Retired) != 1 || !strings.Contains(c.Retired[0], "cheap_charge") || !strings.Contains(c.Retired[0], "passive_arbitrage") {
		t.Fatalf("retired notices = %q, want one naming both modes", c.Retired)
	}
	// Settings posted by an old page or script.
	c.Planner.Mode = "cheap_charge"
	if err := c.Validate(); err != nil || c.Planner.Mode != "passive_arbitrage" {
		t.Fatalf("a saved planner.mode = %q, %v", c.Planner.Mode, err)
	}
	for _, mode := range []string{"", "self_consumption", "passive_arbitrage", "arbitrage"} {
		c.Planner.Mode = mode
		if err := c.Validate(); err != nil || c.Planner.Mode != mode {
			t.Fatalf("planner.mode %q became %q, %v", mode, c.Planner.Mode, err)
		}
	}
}

// A stored 0.5 A margin keeps steering the site and stays in state.db; the
// notice comes from loading it, so dropping retired settings leaves it alone.
func TestStoredOldDefaultFuseMarginIsKeptWithANotice(t *testing.T) {
	dir := t.TempDir()
	path, database := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.db")
	yaml := strings.Replace(minimalYAML, "  max_amps: 16\n", "  max_amps: 16\n  safety_margin_a: 0.5\n", 1)
	if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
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
	for range 2 {
		loaded, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ConfigDatabase == "" {
			t.Fatal("loaded from the YAML file, not from stored settings")
		}
		if got := loaded.Fuse.EffectiveSafetyMarginA(); got != 0.5 {
			t.Fatalf("stored margin = %v, want 0.5", got)
		}
		if len(loaded.Retired) != 1 || !strings.Contains(loaded.Retired[0], "safety_margin_a is 0.5 A") {
			t.Fatalf("notices = %q, want one naming the old 0.5 A default", loaded.Retired)
		}
		if removed, err := DropRetiredSettings(st, path, loaded); err != nil || len(removed) != 0 {
			t.Fatalf("DropRetiredSettings = %v, %v; the margin is a setting, not a retired one", removed, err)
		}
	}
	after, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after.Document), `"safety_margin_a":0.5`) {
		t.Fatalf("stored settings lost the margin: %s", after.Document)
	}
}
