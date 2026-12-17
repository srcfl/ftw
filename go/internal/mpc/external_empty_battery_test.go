package mpc

import (
	"encoding/json"
	"testing"
)

// A solver that empties the battery can report a hair under 0. The plan says
// 0, so no page shows "-0 %".
func TestExternalPlanShowsAnEmptyBatteryAsZero(t *testing.T) {
	var r externalResponse
	r.Plan.Actions = []externalAction{{SoCPct: -5.08e-12}, {SoCPct: 40}}
	plan := r.toPlan(make([]Slot, 2), Params{CapacityWh: 10000})
	if got := plan.Actions[0].SoC; got != 0 {
		t.Fatalf("SoC = %v, want 0", got)
	}
	if got := plan.Actions[1].SoC; got != 0.40 {
		t.Fatalf("SoC = %v, want 0.40", got)
	}
	if b, _ := json.Marshal(plan.Actions[0].SoC); string(b) != "0" {
		t.Fatalf("on the wire: %s, want 0", b)
	}
}
