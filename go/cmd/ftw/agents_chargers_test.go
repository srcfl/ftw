package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
)

func TestAgentChargerSetupBeforeFirstLoadpoint(t *testing.T) {
	cfg := &config.Config{Drivers: []config.Driver{
		{Name: "XY", Lua: "drivers/home_assistant_charger.lua", Config: map[string]any{"max_a": 16, "phases": 3, "on_off": true, "state_topic": "secret/garage", "password": "private"}},
		{Name: "adjustable", Lua: "drivers/home_assistant_charger.lua", Config: map[string]any{"max_a": 16, "on_off": false}},
	}, Fuse: config.Fuse{MaxAmps: 16, Phases: 3, Voltage: 230}}
	p := agentPorts{cfg: cfg, cfgMu: &sync.RWMutex{}, key: []byte("test")}
	doc, err := p.configDoc()
	if err != nil {
		t.Fatal(err)
	}
	r := p.redactor()
	out := r.Config(doc).(map[string]any)
	rows, ok := out["fixed_chargers"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatal(out["fixed_chargers"])
	}
	row := rows[0].(map[string]any)
	if row["name"] != r.ID("XY") || row["start_stop_only"] != true || row["amps"] != float64(16) || row["phases"] != float64(3) || row["step_w"] != float64(11040) || row["site_max_w"] != float64(11040) || row["setup_problem"] != nil {
		t.Fatal(row)
	}
	raw, _ := json.Marshal(rows)
	for _, secret := range []string{"secret/garage", "private", `"XY"`, "state_topic", "drivers/"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("leaked %q", secret)
		}
	}
	if out["fuse"] == nil || out["drivers"] == nil {
		t.Fatal("existing sections lost")
	}
}
