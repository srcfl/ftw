package control

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A planned full charge lifts the ceiling of the batteries in it, and only
// theirs, and keeps a held one from discharging.
func TestFullChargeLiftsTheCeilingAndHolds(t *testing.T) {
	store := telemetry.NewStore()
	soc := 0.96
	for _, name := range []string{"in", "out"} {
		store.Update(name, telemetry.DerBattery, 0, &soc, nil)
		store.RecordDriverSuccess(name)
	}
	caps := map[string]float64{"in": 10000, "out": 10000}
	state := NewState(0, 42, "meter")
	state.DriverLimits = map[string]PowerLimits{
		"in":  {MaxChargeW: 5000, MaxDischargeW: 5000, SoCMax: 0.8, SoCMaxSet: true},
		"out": {MaxChargeW: 5000, MaxDischargeW: 5000, SoCMax: 0.95, SoCMaxSet: true},
	}
	state.updateBatteryChargeFull(store, caps)
	if !state.BatteryChargePaused("in") || !state.BatteryChargePaused("out") {
		t.Fatal("both are over their maximum: neither may charge")
	}

	state.FullCharge = map[string]bool{"in": false}
	state.updateBatteryChargeFull(store, caps)
	if state.BatteryChargePaused("in") {
		t.Fatal("a battery in the full charge is still stopped at the owner's maximum")
	}
	if !state.BatteryChargePaused("out") {
		t.Fatal("the full charge lifted a battery that is not in it")
	}
	if got := state.limits()["in"]; got.socCeiling() != 1 || got.MaxChargeW != 5000 {
		t.Fatalf("limits in force %+v, want 100 %% and the same power", got)
	}
	if got := state.DriverLimits["in"].SoCMax; got != 0.8 {
		t.Fatalf("the owner's maximum was overwritten with %.2f", got)
	}

	discharge := func() []DispatchTarget {
		return applyBatteryBoostReserve([]DispatchTarget{{Driver: "in", TargetW: -3000}, {Driver: "out", TargetW: -3000}}, store, state, caps)
	}
	if got := discharge(); got[0].TargetW != -3000 {
		t.Fatalf("held before its window: %+v", got)
	}
	state.FullCharge = map[string]bool{"in": true}
	if got := discharge(); got[0].TargetW != 0 || !got[0].Clamped || got[1].TargetW != -3000 {
		t.Fatalf("targets %+v, want the held battery at 0 W and the other free", got)
	}

	state.FullCharge = nil
	state.updateBatteryChargeFull(store, caps)
	if !state.BatteryChargePaused("in") || state.limits()["in"].socCeiling() != 0.8 {
		t.Fatal("the owner's maximum did not come back")
	}
}

// Keeping the main fuse from tripping comes before the hold.
func TestFuseReliefMayUseABatteryHeldFull(t *testing.T) {
	store := telemetry.NewStore()
	soc := 1.0
	store.Update("battery", telemetry.DerBattery, 0, &soc, nil)
	store.RecordDriverSuccess("battery")
	r := store.Get("battery", telemetry.DerBattery)
	state := &State{FullCharge: map[string]bool{"battery": true}, DriverLimits: map[string]PowerLimits{"battery": {MaxDischargeW: 5000}}}
	if lower := boostReserveLowerW(r, "battery", 10000, state); lower != 0 {
		t.Fatalf("normal dispatch may discharge to %.0f W during the hold", lower)
	}
	if lower, _ := fuseTargetBounds(r, state.limits()["battery"]); lower != -5000 {
		t.Fatalf("fuse relief is held at %.0f W, want -5000", lower)
	}
}
