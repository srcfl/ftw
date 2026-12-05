package mpc

import (
	"context"
	"encoding/json"
	"testing"
)

// A plan that spills PV holds the grid at the export limit. Its snapshot must
// keep the spill and that limit, or the restored plan no longer balances and
// incident analysis cannot see where the PV went.
func TestDiagnosticKeepsPVSpillAndTheLimitItRestsOn(t *testing.T) {
	slots, p := spillFixture(heddanPeakW)
	plan, used, err := corePlanWithRecovery(context.Background(), slots, p)
	if err != nil {
		t.Fatal(err)
	}
	spilled := 0
	for _, a := range plan.Actions {
		if a.PVSpillW > 0 {
			spilled++
		}
	}
	if spilled == 0 {
		t.Fatal("fixture plan spills no PV")
	}
	plan.DecisionID = testDecisionID1
	plan.GeneratedAtMs = used[0].StartMs
	raw, err := json.Marshal(buildDiagnostic(&plan, used, p, "SE4", used[0].StartMs, "review"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted Diagnostic
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	restored, restoredSlots, restoredParams, _, ok := planFromDiagnostic(&persisted)
	if !ok {
		t.Fatal("snapshot did not restore")
	}
	for i, a := range restored.Actions {
		if a.PVSpillW != plan.Actions[i].PVSpillW || restoredSlots[i].Limits != used[i].Limits {
			t.Fatalf("slot %d: spill %.1f W and limits %+v, want %.1f W and %+v",
				i, a.PVSpillW, restoredSlots[i].Limits, plan.Actions[i].PVSpillW, used[i].Limits)
		}
	}
	if err := ValidatePlan(restoredSlots, restoredParams, restored); err != nil {
		t.Fatalf("restored spill plan does not replay: %v", err)
	}
}
