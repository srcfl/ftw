package config

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"
)

// The planner's soc_min tells an unset level from a chosen 0, through both
// file formats and Validate's unit pass. Unset means the 10 % default; 0 is
// the whole battery.
func TestPlannerSoCMinKeepsAChosenZero(t *testing.T) {
	for _, tc := range []struct {
		name, json string
		level      float64
		chosen     bool
	}{
		{"unset", `{}`, DefaultPlannerSoCMin, false},
		{"null, a cleared field", `{"soc_min":null}`, DefaultPlannerSoCMin, false},
		{"zero", `{"soc_min":0}`, 0, true},
		{"under Core's 5 %", `{"soc_min":0.03}`, 0.03, true},
		{"usual", `{"soc_min":0.15}`, 0.15, true},
		{"legacy percent", `{"soc_min_pct":12}`, 0.12, true},
		{"legacy 0 % meant unset", `{"soc_min_pct":0}`, DefaultPlannerSoCMin, false},
		{"legacy percent beside a 0", `{"soc_min":0,"soc_min_pct":20}`, 0.20, true},
		{"the new key beats the legacy one", `{"soc_min":0.15,"soc_min_pct":20}`, 0.15, true},
		{"negative is no level", `{"soc_min":-0.2}`, DefaultPlannerSoCMin, false},
		{"negative percent is no level", `{"soc_min_pct":-5}`, DefaultPlannerSoCMin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p Planner
			if err := json.Unmarshal([]byte(tc.json), &p); err != nil {
				t.Fatal(err)
			}
			check := func(when string, p *Planner) {
				t.Helper()
				if level, chosen := p.SoCFloor(); level != tc.level || chosen != tc.chosen {
					t.Fatalf("%s: SoCFloor = %v, %v, want %v, %v", when, level, chosen, tc.level, tc.chosen)
				}
			}
			c := &Config{Planner: &p}
			c.NormalizeUnits()
			check("normalized", c.Planner)
			c.NormalizeUnits() // a save validates the same config again
			check("normalized twice", c.Planner)

			var fromJSON, fromYAML Planner
			b, err := json.Marshal(c.Planner)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &fromJSON); err != nil {
				t.Fatal(err)
			}
			check("json round trip", &fromJSON)
			y, err := yaml.Marshal(c.Planner)
			if err != nil {
				t.Fatal(err)
			}
			if err := yaml.Unmarshal(y, &fromYAML); err != nil {
				t.Fatal(err)
			}
			check("yaml round trip", &fromYAML)
		})
	}
	if level, chosen := (*Planner)(nil).SoCFloor(); level != DefaultPlannerSoCMin || chosen {
		t.Fatalf("no planner: %v, %v", level, chosen)
	}
}
