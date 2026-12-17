package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestFixedChargerProfiles(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		cfg        map[string]any
		fuse       Fuse
		want       FixedCharger
		problem    string
	}{
		{"three phase HA", "/data/driver-repository/effective/home_assistant_charger.lua", map[string]any{"on_off": true, "max_a": int64(16)}, Fuse{MaxAmps: 25, Phases: 3, Voltage: 230}, FixedCharger{Amps: 16, Phases: 3, RequiredW: 11040, StepW: 11520}, ""},
		{"single phase HA", "home_assistant_charger.lua", map[string]any{"on_off": true, "max_a": "16", "phases": "1"}, Fuse{}, FixedCharger{Amps: 16, Phases: 1, RequiredW: 3680, StepW: 3840}, ""},
		{"direct", "drivers/myenergi_zappi.lua", map[string]any{"max_a": 32.0}, Fuse{}, FixedCharger{Amps: 32, Phases: 1, RequiredW: 7360, StepW: 7680}, ""},
		{"site voltage", "myenergi_zappi.lua", map[string]any{"max_a": 16, "phases": 3}, Fuse{Voltage: 240}, FixedCharger{Amps: 16, Phases: 3, RequiredW: 11520, StepW: 11520}, ""},
		{"invalid", "home_assistant_charger.lua", map[string]any{"max_a": 16.5, "on_off": true}, Fuse{}, FixedCharger{}, "Check the maximum"},
		{"unknown rating", "home_assistant_charger.lua", map[string]any{"on_off": true}, Fuse{}, FixedCharger{}, "Check the maximum"},
		{"wrong phases", "myenergi_zappi.lua", map[string]any{"max_a": 16, "phases": 3}, Fuse{Phases: 1}, FixedCharger{}, "site has one"},
		{"too much", "myenergi_zappi.lua", map[string]any{"max_a": 32}, Fuse{MaxAmps: 20}, FixedCharger{}, "20 A"},
		{"full service", "myenergi_zappi.lua", map[string]any{"max_a": 16, "phases": 3}, Fuse{MaxAmps: 16, Voltage: 230}, FixedCharger{Amps: 16, Phases: 3, RequiredW: 11040, StepW: 11040, SiteMaxW: 11040}, ""},
		{"single phase at site rating", "home_assistant_charger.lua", map[string]any{"max_a": 16, "phases": 1, "on_off": true}, Fuse{MaxAmps: 16, Voltage: 230}, FixedCharger{Amps: 16, Phases: 1, RequiredW: 3680, StepW: 3680, SiteMaxW: 3680}, ""},
		{"planning allowance fits exactly", "myenergi_zappi.lua", map[string]any{"max_a": 23, "phases": 1}, Fuse{MaxAmps: 24, Voltage: 230}, FixedCharger{Amps: 23, Phases: 1, RequiredW: 5290, StepW: 5520, SiteMaxW: 5520}, ""},
		{"below driver minimum", "myenergi_zappi.lua", map[string]any{"max_a": 16, "phases": 3}, Fuse{MaxAmps: 16, Voltage: 220}, FixedCharger{}, "10560 W"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Drivers: []Driver{{Name: "garage", Lua: tc.path, Config: tc.cfg}}, Fuse: tc.fuse}
			got := c.FixedChargers()["garage"]
			if tc.problem != "" {
				if !strings.Contains(got.Problem+got.SetupProblem, tc.problem) {
					t.Fatal(got)
				}
			} else if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestFixedChargerWarningDoesNotRewriteLimits(t *testing.T) {
	c := Config{Drivers: []Driver{
		{Name: "fast", Lua: "drivers/home_assistant_charger.lua", Config: map[string]any{"max_a": 16, "on_off": true}},
		{Name: "zappi", Lua: "home_assistant_charger.lua", Config: map[string]any{"max_a": 16, "on_off": false}},
		{Name: "other", Lua: "different.lua", Config: map[string]any{"max_a": 16, "on_off": true}},
		{Name: "off", Lua: "myenergi_zappi.lua", Disabled: true},
	}}
	if len(c.FixedChargers()) != 1 {
		t.Fatal(c.FixedChargers())
	}
	lp := Loadpoint{ID: "Fast", DriverName: "fast", MinChargeW: 4140, MaxChargeW: 11000, PhaseMode: "3p", AllowedStepsW: []float64{0, 11000}}
	c.Loadpoints = []Loadpoint{lp}
	for i := 0; i < 2; i++ {
		if err := c.normalizeLoadpointSteps(); err != nil {
			t.Fatal(err)
		}
		if len(c.LoadpointWarnings) != 1 || !strings.Contains(c.LoadpointWarnings[0], "11040 W") || !strings.Contains(c.LoadpointWarnings[0], "11520 W") || !reflect.DeepEqual(lp, c.Loadpoints[0]) {
			t.Fatal(c.LoadpointWarnings, c.Loadpoints)
		}
	}
	for _, w := range []float64{11040, 11520} {
		lp.MinChargeW, lp.MaxChargeW, lp.AllowedStepsW = w, w, []float64{0, w}
		c.Loadpoints[0] = lp
		if err := c.normalizeLoadpointSteps(); err != nil || len(c.LoadpointWarnings) != 0 {
			t.Fatal(err, c.LoadpointWarnings)
		}
	}
}

func TestFixedStepAfterSiteLimitChange(t *testing.T) {
	c := Config{Drivers: []Driver{{Name: "garage", Lua: "myenergi_zappi.lua", Config: map[string]any{"max_a": 16, "phases": 3}}}, Fuse: Fuse{MaxAmps: 16, Phases: 3, Voltage: 230}}
	for _, w := range []float64{11520, 11040} {
		c.Loadpoints = []Loadpoint{{ID: "car", DriverName: "garage", PhaseMode: "3p", MinChargeW: w, MaxChargeW: w, AllowedStepsW: []float64{0, w}}}
		if err := c.normalizeLoadpointSteps(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(c.LoadpointWarnings, " "), "11040 W limit") != (w > 11040) {
			t.Fatalf("step %g warnings %v", w, c.LoadpointWarnings)
		}
	}
}

func TestFixedStepKeepsExistingFullOrder(t *testing.T) {
	lp := Loadpoint{ID: "Garage", DriverName: "mqtt", PhaseMode: "3p", MinChargeW: 4140, MaxChargeW: 11040, AllowedStepsW: []float64{0, 11040}}
	for _, amps := range []float64{16, 25} {
		c := Config{Drivers: []Driver{{Name: "mqtt", Lua: "home_assistant_charger.lua", Config: map[string]any{"on_off": true, "max_a": 16, "phases": 3}}}, Fuse: Fuse{MaxAmps: amps, Voltage: 230, Phases: 3}, Loadpoints: []Loadpoint{lp}}
		if err := c.normalizeLoadpointSteps(); err != nil {
			t.Fatal(err)
		}
		f := c.FixedChargers()["mqtt"]
		if f.StepW != 11040 || f.SetupProblem != "" || !reflect.DeepEqual(lp, c.Loadpoints[0]) || !strings.Contains(strings.Join(c.LoadpointWarnings, " "), "single 11040 W step") {
			t.Fatal(amps, f, c.LoadpointWarnings, c.Loadpoints)
		}
		c.Fuse.Voltage = 240
		if got := c.FixedChargers()["mqtt"].StepW; got != 11520 {
			t.Fatalf("step at 240 V: %g", got)
		}
	}
}

func TestFixedStepAddRemoveAndReadd(t *testing.T) {
	c := Config{
		Drivers: []Driver{{Name: "garage", Lua: "home_assistant_charger.lua", Config: map[string]any{"on_off": true, "max_a": 16, "phases": 3}}},
		Fuse:    Fuse{MaxAmps: 16, Voltage: 230, Phases: 3},
	}
	for i := 0; i < 2; i++ {
		f := c.FixedChargers()["garage"]
		if f.StepW != 11040 || f.RequiredW != 11040 || f.SiteMaxW != 11040 || f.SetupProblem != "" || f.Problem != "" {
			t.Fatalf("add #%d: %+v", i, f)
		}
		c.Loadpoints = []Loadpoint{{ID: "car", DriverName: "garage", PhaseMode: "3p", MinChargeW: f.StepW, MaxChargeW: f.StepW, AllowedStepsW: []float64{0, f.StepW}}}
		if err := c.normalizeLoadpointSteps(); err != nil || len(c.LoadpointWarnings) > 0 || c.FixedChargers()["garage"] != f {
			t.Fatalf("after add: %v %v %v", err, c.LoadpointWarnings, c.FixedChargers())
		}
		c.Loadpoints = nil
	}
}

// A charger that balances its own load starts on 6 A per phase, may be rated
// over the main fuse, and keeps its whole step for the plan.
func TestOwnBalancingChargerProfile(t *testing.T) {
	ha, zappi := "home_assistant_charger.lua", "myenergi_zappi.lua"
	for _, tc := range []struct {
		name, path string
		cfg        map[string]any
		fuse       Fuse
		want       FixedCharger
		problem    string
	}{
		{"three phase", ha, map[string]any{"on_off": true, "max_a": 16}, Fuse{MaxAmps: 25, Phases: 3, Voltage: 230},
			FixedCharger{Amps: 16, Phases: 3, RequiredW: 11040, StepW: 11520, OwnBalancing: true, StartW: 4140}, ""},
		{"lowest current set", ha, map[string]any{"on_off": true, "max_a": 16, "min_a": "8"}, Fuse{},
			FixedCharger{Amps: 16, Phases: 3, RequiredW: 11040, StepW: 11520, OwnBalancing: true, StartW: 5520}, ""},
		{"rated over the fuse", zappi, map[string]any{"max_a": 32}, Fuse{MaxAmps: 20, Phases: 3, Voltage: 230},
			FixedCharger{Amps: 32, Phases: 1, RequiredW: 4600, StepW: 4600, SiteMaxW: 4600, OwnBalancing: true, StartW: 1380}, ""},
		{"lowest over highest", ha, map[string]any{"on_off": true, "max_a": 10, "min_a": 12}, Fuse{}, FixedCharger{}, "lowest current"},
		{"no room for 6 A", zappi, map[string]any{"max_a": 16, "phases": 3}, Fuse{MaxAmps: 5, Phases: 3}, FixedCharger{}, "at least"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg["own_load_balancing"] = true
			c := Config{Drivers: []Driver{{Name: "garage", Lua: tc.path, Config: tc.cfg}}, Fuse: tc.fuse}
			got := c.FixedChargers()["garage"]
			mode := fmt.Sprintf("%dp", got.Phases)
			lp := Loadpoint{DriverName: "garage", PhaseMode: mode, MinChargeW: got.StepW, MaxChargeW: got.StepW, AllowedStepsW: []float64{0, got.StepW}}
			if tc.problem != "" {
				if !strings.Contains(got.Problem+got.SetupProblem, tc.problem) || got.FuseStartW(lp) != 0 {
					t.Fatalf("%+v starts on %g W", got, got.FuseStartW(lp))
				}
				return
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if got.FuseStartW(lp) != tc.want.StartW {
				t.Fatalf("starts on %g W, want %g", got.FuseStartW(lp), tc.want.StartW)
			}
			// A saved step that does not match keeps the old rule.
			lp.MinChargeW = 4140 - 1
			if got.FuseStartW(lp) != 0 {
				t.Fatalf("a mismatched step starts on %g W", got.FuseStartW(lp))
			}
			got.OwnBalancing = false
			lp.MinChargeW = got.StepW
			if got.FuseStartW(lp) != 0 {
				t.Fatal("an ordinary start/stop charger needs its whole step")
			}
		})
	}
	// The setting alone does not make an adjustable charger start/stop.
	c := Config{Drivers: []Driver{{Name: "a", Lua: ha, Config: map[string]any{"max_a": 16, "own_load_balancing": true}}}}
	if len(c.FixedChargers()) != 0 {
		t.Fatal(c.FixedChargers())
	}
	f := FixedCharger{OwnBalancing: true, RequiredW: 11040, Phases: 3, StartW: 4140}
	lp := Loadpoint{PhaseMode: "3p", MinChargeW: 11040, MaxChargeW: 11040, AllowedStepsW: []float64{0, 11040}}
	if check := CheckCharging(&f, &lp, "fuse_limit", true); check == nil || !strings.Contains(check.Message, "lowest current") || !strings.Contains(check.Next, "grid limit") {
		t.Fatal(check)
	}
	// Under an import limit it waits for the whole step (api sets StartW 0).
	f.StartW = 0
	if check := CheckCharging(&f, &lp, "fuse_limit", true); check == nil || !strings.Contains(check.Message, "full charging step") {
		t.Fatal(check)
	}
}
