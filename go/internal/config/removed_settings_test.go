package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/state"
)

// Settings FTW has removed must not stop Core, from an old config.yaml or
// from stored settings. Every box with a nova section stored
// reconcile_interval_h. A heat section is from the heat control Core no
// longer has; it is dropped and nothing reads it.
func TestRemovedSettingsDoNotStopCore(t *testing.T) {
	const removed = `,"nova":{"enabled":false,"reconcile_interval_h":24},` +
		`"planner":{"enabled":true,"soc_safety_floor_pct":20,"safety_floor_penalty_ore_kwh_hour":5},` +
		`"state":{"path":"state.db","cold_retention_days":-1},` +
		`"heat":{"write":true,"zones":[{"name":"hall","sensor":"wiser/room_temp_c","boundary":"outdoor","source":"direct_electric","heat_kw":0.6}]}`
	check := func(cfg *Config, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("a removed setting stopped Core: %v", err)
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"reconcile_interval_h", "soc_safety_floor_pct", "safety_floor_penalty", "cold_retention_days", `"heat":`, "heat_kw"} {
			if strings.Contains(string(raw), key) {
				t.Errorf("loaded settings still carry %q", key)
			}
		}
	}

	// JSON is YAML too, so one document serves both.
	seed := `{"site":{"name":"Old box"},"fuse":{"max_amps":16}` + removed + `}`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	check(Load(path))

	_, database, st := importedLiveSettings(t)
	current, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]any
	if err := json.Unmarshal([]byte(`{"config":`+seed+`}`), &doc); err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(current.Document, &stored); err != nil {
		t.Fatal(err)
	}
	config := stored["config"].(map[string]any)
	for _, key := range []string{"nova", "planner", "state", "heat"} {
		config[key] = doc["config"][key]
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	check(decodeStored(state.Configuration{Document: raw, Revision: current.Revision}, database, t.TempDir()))
}
