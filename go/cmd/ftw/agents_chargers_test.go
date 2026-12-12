package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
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

func TestAgentChargerChecksKeepDetailsLocal(t *testing.T) {
	cfg := &config.Config{Drivers: []config.Driver{{Name: "private garage", Lua: "home_assistant_charger.lua", Config: map[string]any{"on_off": true, "max_a": 16, "phases": 3, "password": "secret"}}}, Fuse: config.Fuse{MaxAmps: 16, Phases: 3, Voltage: 230}}
	p := agentPorts{cfg: cfg, cfgMu: &sync.RWMutex{}, key: []byte("test")}
	checks := p.chargerChecks(nil)
	if len(checks) != 1 || checks[0].Code != "add_charger" || checks[0].ID != "" {
		t.Fatal(checks)
	}
	point := config.Loadpoint{ID: "owner car", DriverName: "private garage", MinChargeW: 4140, MaxChargeW: 11000, PhaseMode: "3p"}
	cfg.Loadpoints = []config.Loadpoint{point}
	if got := p.chargerChecks(nil); len(got) != 0 {
		t.Fatal(got)
	}
	zero := int64(0)
	row := cloudwire.Loadpoint{ID: cloudwire.LoadpointID(p.key, point.ID), Src: cloudwire.SourceID(p.key, point.DriverName), CommandedW: &zero, CommandedReason: "fuse_limit"}
	test := func(want string) {
		t.Helper()
		got := p.chargerChecks([]cloudwire.Loadpoint{row})
		if want == "" {
			if len(got) != 0 {
				t.Fatal(got)
			}
			return
		}
		if len(got) != 1 || got[0].Code != want || got[0].ID != row.ID {
			t.Fatal(got)
		}
		raw, err := protocol.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"private garage", "secret", "owner car", "11040", "max_a", "phases", "password"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("exposed %s", secret)
			}
		}
	}
	test("review_step")
	cfg.Loadpoints[0].MinChargeW = 11040
	cfg.Loadpoints[0].MaxChargeW = 11040
	cfg.Loadpoints[0].AllowedStepsW = []float64{0, 11040}
	test("fuse_limit")
	row.CommandedReason = "import_limit"
	test("import_limit")
	row.CommandedReason = "site_meter_stale"
	test("site_meter_stale")
	row.CommandedReason = "charger_limit"
	test("full_step_required")
	row.CommandedReason = "fuse_limit"
	row.CommandedW = nil
	test("")
	positive := int64(11040)
	row.CommandedW = &positive
	test("")
	row.CommandedW = &zero
	row.Src = "other"
	test("")
}
