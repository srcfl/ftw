package main

import "testing"

// The same cases as testdata/smoke.mjs, which runs them against the TinyGo
// wasm build (scripts/tinygo-check.sh).
func TestExports(t *testing.T) {
	gates := []struct {
		name            string
		meterAge        int64
		l1, l2, l3      int64
		frozen, offGrid bool
		want            int32
	}{
		{"fresh", 1000, 1000, 1000, 1000, false, false, gateReady},
		{"meter stale", 61000, 0, 0, 0, false, false, gateMeterStale},
		{"meter never seen", -1, -1, -1, -1, false, false, gateMeterStale},
		{"one phase stale", 0, 0, 120000, 0, false, false, gatePhaseCurrentsStale},
		{"no phases sent", 0, -1, -1, -1, false, false, gateReady},
		{"frozen", 0, -1, -1, -1, true, false, gateMeterStale},
		{"off grid", 0, -1, -1, -1, false, true, gateOffGrid},
	}
	for _, g := range gates {
		if got := gateEvaluate(g.meterAge, 60000, 16, 3, g.l1, g.l2, g.l3, g.frozen, g.offGrid); got != g.want {
			t.Errorf("gate %s: %d, want %d", g.name, got, g.want)
		}
	}
	if got := batteryChargeCap(0, 0, -1, -1); got != 5000 {
		t.Errorf("charge cap default: %v", got)
	}
	if got := batteryChargeCap(4000, 4000, 0, 2000); got != 0 {
		t.Errorf("charge cap override 0: %v", got)
	}
	if got := batteryDischargeCap(4000, 3000, 0, 0); got != 3000 {
		t.Errorf("both-zero ignored: %v", got)
	}
	if got := modeCount(); got != 8 {
		t.Errorf("modes: %d", got)
	}
	frozen := meterFreezeObserve(0, 2000, 0, 0, 0)
	for s := int64(1); s <= 40; s++ {
		frozen = meterFreezeObserve(s*1000, 2000, 3000, 3000, s*1000)
	}
	if frozen != 1 {
		t.Error("a meter that repeats one total while the battery moves 3 kW for 40 s is not frozen")
	}
}
