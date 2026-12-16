package control

import (
	"sort"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// stubSlotDirective returns a fixed directive whenever called. Lets us
// pin PVLimitW for the test without standing up a full mpc.Service.
func stubSlotDirective(d SlotDirective) SlotDirectiveFunc {
	return func(now time.Time) (SlotDirective, bool) {
		return d, true
	}
}

func staleSlotDirective() SlotDirectiveFunc {
	return func(now time.Time) (SlotDirective, bool) {
		return SlotDirective{}, false
	}
}

// emitPV pushes a fresh pv reading into the store via the public Update
// API, matching the path the lua host uses. RawW must be site-signed:
// negative = generation.
func emitPV(t *testing.T, s *telemetry.Store, driver string, w float64) {
	t.Helper()
	s.DriverHealthMut(driver).RecordSuccess()
	s.Update(driver, telemetry.DerPV, w, nil, nil)
}

// emitBattery pushes a battery reading with an explicit fractional SoC.
// Used by the live-curtail tests to vary absorption headroom.
func emitBattery(t *testing.T, s *telemetry.Store, driver string, w, soc float64) {
	t.Helper()
	s.DriverHealthMut(driver).RecordSuccess()
	s.Update(driver, telemetry.DerBattery, w, &soc, nil)
}

// emitMeter pushes a site-meter reading. Positive = importing, negative
// = exporting. Used by the live-curtail tests to vary load.
func emitMeter(t *testing.T, s *telemetry.Store, driver string, w float64) {
	t.Helper()
	s.DriverHealthMut(driver).RecordSuccess()
	s.Update(driver, telemetry.DerMeter, w, nil, nil)
}

// findCurtail returns the per-driver LimitW from a CurtailTarget slice
// for stable assertions independent of slice order.
func findCurtail(targets []CurtailTarget) map[string]float64 {
	out := map[string]float64{}
	for _, t := range targets {
		out[t.Driver] = t.LimitW
	}
	return out
}

func TestComputePVCurtail_NoDirective_DoesNothing(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = staleSlotDirective()
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -5000)
	if got := ComputePVCurtail(st, store); got != nil {
		t.Errorf("expected no targets when plan is stale; got %+v", got)
	}
}

func TestComputePVCurtail_LimitZero_DoesNothing(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0})
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -5000)
	if got := ComputePVCurtail(st, store); got != nil {
		t.Errorf("expected no targets when PVLimitW=0; got %+v", got)
	}
}

func exportGuardState(maxExportW float64) *State {
	st := NewState(0, 100, "meter")
	st.SiteFuseAmps = 16
	st.SiteFuseVoltage = 230
	st.SiteFusePhases = 3
	st.MaxExportW = maxExportW
	return st
}

func TestComputePVCurtail_ReactsToPVOnlyExportAboveCeiling(t *testing.T) {
	st := exportGuardState(5000)
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -7000)
	emitMeter(t, store, "meter", -6000)

	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["sungrow"]-6000) > 1e-3 {
		t.Fatalf("want a 6000 W cap to remove the 1000 W overage, got %+v", got)
	}
	if !st.PVExportGuardActive {
		t.Fatal("PVExportGuardActive = false while PV-only export is over the ceiling")
	}
	if st.PVExportResidualW != 0 {
		t.Fatalf("fully controllable overage left %.2f W residual", st.PVExportResidualW)
	}
}

func TestComputePVCurtail_UsesFuseCeilingAndSafetyMargin(t *testing.T) {
	st := exportGuardState(20000) // looser than the physical fuse
	st.SiteFuseSafetyA = 0.5
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -12000)
	emitMeter(t, store, "meter", -12000)

	// 16 A * 230 V * 3 phases = 11040 W. The 0.5 A safety margin is
	// 345 W, so the same effective ceiling as the battery guard is 10695 W.
	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["sungrow"]-10695) > 1e-3 {
		t.Fatalf("want fuse-minus-margin cap 10695 W, got %+v", got)
	}
}

func TestComputePVCurtail_DoesNotAttributeStorageExportToPV(t *testing.T) {
	st := exportGuardState(5000)
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -7000)
	emitBattery(t, store, "battery", -2000, 0.8)
	emitMeter(t, store, "meter", -6000)

	// Of the 6 kW site export, 2 kW comes from storage. Solar-attributable
	// export is therefore 4 kW, below the 5 kW ceiling.
	if got := ComputePVCurtail(st, store); got != nil {
		t.Fatalf("storage export must not trigger a PV cap, got %+v", got)
	}
	if st.PVExportGuardActive || st.PVExportResidualW != 0 {
		t.Fatalf("guard state = active:%v residual:%.2f, want inactive and zero",
			st.PVExportGuardActive, st.PVExportResidualW)
	}
}

func TestComputePVCurtail_ExportGuardNeverLoosensExistingCap(t *testing.T) {
	st := exportGuardState(5000)
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	st.SetPVManualHold(PVManualHold{
		LimitW:    4000,
		ExpiresAt: time.Now().Add(time.Minute),
	})
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -7000)
	emitMeter(t, store, "meter", -6000)

	// The live guard would allow 6 kW. The existing 4 kW manual cap must win.
	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["sungrow"]-4000) > 1e-3 {
		t.Fatalf("export guard loosened the existing 4000 W cap: %+v", got)
	}
}

func TestComputePVCurtail_ResidualUsesMergedStricterCap(t *testing.T) {
	st := exportGuardState(5000)
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	st.SetPVManualHold(PVManualHold{
		LimitW:    1.5,
		ExpiresAt: time.Now().Add(time.Minute),
	})
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -2000)
	emitPV(t, store, "unsupported", -6000)
	emitMeter(t, store, "meter", -8000)

	// The 1.5 W hold goes out as the 2 W floor, which the guard keeps.
	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["sungrow"]-reactivePVCurtailFloorW) > 1e-3 {
		t.Fatalf("want the hold at the 2 W floor, got %+v", got)
	}
	// The merged cap safely removes 1998 W of the 3000 W overage.
	if abs(st.PVExportResidualW-1002) > 1e-3 {
		t.Fatalf("residual = %.2f W, want 1002 W after the merged cap",
			st.PVExportResidualW)
	}
}

func TestComputePVCurtail_FullReductionUsesSafeFloorAndReportsResidual(t *testing.T) {
	st := exportGuardState(5000)
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -2000)
	emitPV(t, store, "unsupported", -6000)
	emitMeter(t, store, "meter", -8000)

	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["sungrow"]-reactivePVCurtailFloorW) > 1e-3 {
		t.Fatalf("want the safe positive floor %.0f W, got %+v",
			reactivePVCurtailFloorW, got)
	}
	// Required reduction is 3000 W. The only controllable PV can safely
	// shed 1998 W without using the ambiguous zero command.
	if abs(st.PVExportResidualW-1002) > 1e-3 {
		t.Fatalf("residual = %.2f W, want 1002 W", st.PVExportResidualW)
	}
}

func TestComputePVCurtail_UnsupportedPVOverageIsExposed(t *testing.T) {
	st := exportGuardState(5000)
	store := telemetry.NewStore()
	emitPV(t, store, "unsupported", -6000)
	emitMeter(t, store, "meter", -6000)

	if got := ComputePVCurtail(st, store); got != nil {
		t.Fatalf("unsupported PV must not receive a cap, got %+v", got)
	}
	if !st.PVExportGuardActive || abs(st.PVExportResidualW-1000) > 1e-3 {
		t.Fatalf("guard state = active:%v residual:%.2f, want active and 1000 W",
			st.PVExportGuardActive, st.PVExportResidualW)
	}
}

func TestComputePVCurtail_ReleasesReactiveCapBelowCeiling(t *testing.T) {
	st := exportGuardState(5000)
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	first := telemetry.NewStore()
	emitPV(t, first, "sungrow", -7000)
	emitMeter(t, first, "meter", -6000)
	if got := ComputePVCurtail(st, first); len(got) != 1 || got[0].LimitW <= 0 {
		t.Fatalf("first tick did not install a reactive cap: %+v", got)
	}

	// Use a fresh store so Kalman history from the violating sample does not
	// blur the release condition. Live load now absorbs enough PV that export
	// sits below the ceiling.
	second := telemetry.NewStore()
	emitPV(t, second, "sungrow", -7000)
	emitMeter(t, second, "meter", -4000)
	got := ComputePVCurtail(st, second)
	if len(got) != 1 || got[0].Driver != "sungrow" || got[0].LimitW != 0 {
		t.Fatalf("want one curtail release below the ceiling, got %+v", got)
	}
	if st.PVExportGuardActive || st.PVExportResidualW != 0 {
		t.Fatalf("guard state was not cleared: active:%v residual:%.2f",
			st.PVExportGuardActive, st.PVExportResidualW)
	}
}

func TestComputePVCurtail_AllocatesLimitProportionally(t *testing.T) {
	// Two PV drivers: sungrow producing 6 kW, ferroamp producing 4 kW.
	// Total = 10 kW; plan caps at 1500 W. Expect:
	//   sungrow  → 1500 × 6/10 = 900 W
	//   ferroamp → 1500 × 4/10 = 600 W
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 1500})
	st.SupportsPVCurtail = map[string]bool{
		"sungrow":  true,
		"ferroamp": true,
	}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -6000)
	emitPV(t, store, "ferroamp", -4000)

	got := findCurtail(ComputePVCurtail(st, store))
	if len(got) != 2 {
		t.Fatalf("want 2 targets, got %d: %+v", len(got), got)
	}
	if abs(got["sungrow"]-900) > 1e-3 {
		t.Errorf("sungrow limit: want 900, got %.2f", got["sungrow"])
	}
	if abs(got["ferroamp"]-600) > 1e-3 {
		t.Errorf("ferroamp limit: want 600, got %.2f", got["ferroamp"])
	}
}

func TestComputePVCurtail_SkipsNonSupportingDriver(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 1000})
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -3000)
	emitPV(t, store, "easee", -2000) // hypothetical PV reading on a non-curtail driver

	got := findCurtail(ComputePVCurtail(st, store))
	if len(got) != 1 {
		t.Fatalf("only sungrow should be curtailed; got %+v", got)
	}
	if abs(got["sungrow"]-1000) > 1e-3 {
		// 100% of limit (only one supporting driver in the pool).
		t.Errorf("sungrow limit: want 1000, got %.2f", got["sungrow"])
	}
}

func TestComputePVCurtail_SkipsDriverNotGenerating(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 800})
	st.SupportsPVCurtail = map[string]bool{
		"sungrow":  true,
		"ferroamp": true,
	}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -2000)
	emitPV(t, store, "ferroamp", 0) // night, not generating

	got := findCurtail(ComputePVCurtail(st, store))
	if _, ok := got["ferroamp"]; ok {
		t.Errorf("ferroamp not generating; should not receive curtail: %+v", got)
	}
	if abs(got["sungrow"]-800) > 1e-3 {
		t.Errorf("sungrow should get full limit; got %.2f", got["sungrow"])
	}
}

// Regression: when the plan stops asking for curtailment, the driver
// that was previously curtailed must receive a one-shot LimitW=0
// (translated to `curtail_disable` by main.go) — otherwise the cap
// stays applied silently after the slot rolls over.
func TestComputePVCurtail_ReleasesPreviouslyCurtailedDriver(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -3000)

	// Tick 1: plan caps PV at 1000 W → sungrow gets curtailed.
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 1000})
	tick1 := findCurtail(ComputePVCurtail(st, store))
	if abs(tick1["sungrow"]-1000) > 1e-3 {
		t.Fatalf("tick1: want sungrow=1000, got %+v", tick1)
	}
	if !st.LastCurtailedDrivers["sungrow"] {
		t.Fatalf("tick1: state should remember sungrow as curtailed")
	}

	// Tick 2: plan no longer caps (slot rolled over). Expect a
	// release target for sungrow with LimitW=0.
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0})
	tick2 := ComputePVCurtail(st, store)
	if len(tick2) != 1 {
		t.Fatalf("tick2: want one release target, got %+v", tick2)
	}
	if tick2[0].Driver != "sungrow" || tick2[0].LimitW != 0 {
		t.Errorf("tick2: want {sungrow, 0}, got %+v", tick2[0])
	}
	if len(st.LastCurtailedDrivers) != 0 {
		t.Errorf("tick2: state should have cleared LastCurtailedDrivers; got %+v",
			st.LastCurtailedDrivers)
	}

	// Tick 3: still no curtail, no driver to release. Expect nil.
	if got := ComputePVCurtail(st, store); got != nil {
		t.Errorf("tick3: want nil (idempotent release), got %+v", got)
	}
}

// Sanity: target slice is deterministic enough that callers can sort
// by driver name without relying on map iteration order.
func TestComputePVCurtail_DeterministicSortable(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 1000})
	st.SupportsPVCurtail = map[string]bool{"a": true, "b": true, "c": true}
	store := telemetry.NewStore()
	emitPV(t, store, "a", -1000)
	emitPV(t, store, "b", -1000)
	emitPV(t, store, "c", -1000)
	got := ComputePVCurtail(st, store)
	if len(got) != 3 {
		t.Fatalf("want 3 targets, got %d", len(got))
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Driver < got[j].Driver })
	for i, d := range []string{"a", "b", "c"} {
		if got[i].Driver != d {
			t.Errorf("idx %d: want driver %q, got %q", i, d, got[i].Driver)
		}
	}
}

// ---- Manual hold ----

// An active aggregate hold overrides whatever the planner directive
// says — including taking effect when the planner isn't curtailing at
// all. Used by the operator-side verification flow.
func TestComputePVCurtail_ManualHoldOverridesPlanner(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0}) // planner not curtailing
	st.SupportsPVCurtail = map[string]bool{"sungrow": true, "solaredge": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -2000)
	emitPV(t, store, "solaredge", -2000)

	st.SetPVManualHold(PVManualHold{LimitW: 1000, ExpiresAt: time.Now().Add(time.Minute)})

	got := findCurtail(ComputePVCurtail(st, store))
	if len(got) != 2 {
		t.Fatalf("want 2 targets (aggregate hold split across both), got %+v", got)
	}
	// 1000 W cap split proportionally over equal-output drivers → 500/500.
	if abs(got["sungrow"]-500) > 1e-3 {
		t.Errorf("sungrow: want 500, got %.2f", got["sungrow"])
	}
	if abs(got["solaredge"]-500) > 1e-3 {
		t.Errorf("solaredge: want 500, got %.2f", got["solaredge"])
	}
}

// Driver-scoped hold caps that one driver only and leaves the others
// uncurtailed. Lets the operator verify a single inverter's curtail
// implementation against live hardware without throttling the rest.
func TestComputePVCurtail_ManualHoldScopedToOneDriver(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0})
	st.SupportsPVCurtail = map[string]bool{"sungrow": true, "solaredge": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -2000)
	emitPV(t, store, "solaredge", -2000)

	st.SetPVManualHold(PVManualHold{
		Driver:    "solaredge",
		LimitW:    800,
		ExpiresAt: time.Now().Add(time.Minute),
	})

	got := findCurtail(ComputePVCurtail(st, store))
	if _, ok := got["sungrow"]; ok {
		t.Errorf("sungrow is out of scope; should not be curtailed: %+v", got)
	}
	if abs(got["solaredge"]-800) > 1e-3 {
		t.Errorf("solaredge: want 800, got %.2f", got["solaredge"])
	}
}

// Expired hold falls back cleanly. If the planner is also not asking
// for curtailment, and a previous tick had curtailed the driver under
// the hold, the driver must be released with LimitW=0.
func TestComputePVCurtail_ExpiredHoldReleasesDriver(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0})
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -2000)

	// Tick 1: hold active, driver capped.
	st.SetPVManualHold(PVManualHold{
		Driver:    "solaredge",
		LimitW:    500,
		ExpiresAt: time.Now().Add(100 * time.Millisecond),
	})
	t1 := findCurtail(ComputePVCurtail(st, store))
	if abs(t1["solaredge"]-500) > 1e-3 {
		t.Fatalf("tick1: want solaredge=500, got %+v", t1)
	}

	// Tick 2: simulate expiry by jumping past ExpiresAt.
	st.ManualPVHold.ExpiresAt = time.Now().Add(-time.Second)
	t2 := ComputePVCurtail(st, store)
	if len(t2) != 1 || t2[0].Driver != "solaredge" || t2[0].LimitW != 0 {
		t.Errorf("tick2: want a single release target {solaredge, 0}, got %+v", t2)
	}
	// And the hold itself should be evicted as a side effect of GetPVManualHold.
	if _, active := st.GetPVManualHold(time.Now()); active {
		t.Errorf("hold should be evicted after expiry")
	}
}

// A hold at 0 W or a share under 1 W goes out as the 2 W floor. A driver
// reads 0 W as no limit, so without the floor no command left at all.
func TestComputePVCurtail_ManualHoldSendsFloor(t *testing.T) {
	cases := map[string]struct {
		hold PVManualHold
		want map[string]float64
	}{
		"site off":     {PVManualHold{LimitW: 0}, map[string]float64{"sungrow": 2, "solaredge": 2}},
		"small shares": {PVManualHold{LimitW: 2}, map[string]float64{"sungrow": 2, "solaredge": 2}},
		"one off":      {PVManualHold{Driver: "sungrow", LimitW: 0}, map[string]float64{"sungrow": 2}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st := NewState(0, 100, "meter")
			st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0})
			st.SupportsPVCurtail = map[string]bool{"sungrow": true, "solaredge": true}
			store := telemetry.NewStore()
			emitPV(t, store, "sungrow", -3000)
			emitPV(t, store, "solaredge", -1000)
			tc.hold.ExpiresAt = time.Now().Add(time.Minute)
			st.SetPVManualHold(tc.hold)

			got := findCurtail(ComputePVCurtail(st, store))
			if len(got) != len(tc.want) {
				t.Fatalf("want %v, got %v", tc.want, got)
			}
			for d, w := range tc.want {
				if abs(got[d]-w) > 1e-3 {
					t.Errorf("%s: want %.1f W, got %v", d, w, got)
				}
			}
		})
	}
}

// A plan's cap that a 0 W hold replaced is still released when the hold ends.
func TestComputePVCurtail_ZeroHoldThenExpiryReleasesPlanCap(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -3000)

	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 1500})
	if got := findCurtail(ComputePVCurtail(st, store)); got["sungrow"] != 1500 {
		t.Fatalf("tick1: want sungrow=1500, got %v", got)
	}

	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0})
	st.SetPVManualHold(PVManualHold{LimitW: 0, ExpiresAt: time.Now().Add(time.Minute)})
	if got := findCurtail(ComputePVCurtail(st, store)); abs(got["sungrow"]-reactivePVCurtailFloorW) > 1e-3 {
		t.Fatalf("tick2: want sungrow at the 2 W floor, got %v", got)
	}

	st.ManualPVHold.ExpiresAt = time.Now().Add(-time.Second)
	t3 := ComputePVCurtail(st, store)
	if len(t3) != 1 || t3[0].Driver != "sungrow" || t3[0].LimitW != 0 {
		t.Fatalf("tick3: want a single release {sungrow, 0}, got %+v", t3)
	}
}

// Hold targeting a driver that doesn't advertise pv-curtail is silently
// skipped — ComputePVCurtail never dispatches to a driver that wouldn't
// know how to handle the payload.
func TestComputePVCurtail_ManualHoldOnUnsupportedDriverSkipped(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0})
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "easee", -1000)

	st.SetPVManualHold(PVManualHold{
		Driver:    "easee",
		LimitW:    500,
		ExpiresAt: time.Now().Add(time.Minute),
	})

	if got := ComputePVCurtail(st, store); got != nil {
		t.Errorf("unsupported driver should be skipped, got %+v", got)
	}
}

// ---- Live-limit behavior ----
//
// Planner says "curtail this slot" (PVLimitW > 0), but the limit
// dispatch sends should track live conditions: rising load lifts the
// cap, battery SoC headroom lifts the cap, EV PV-charging demand lifts
// the cap.

// Battery with SoC headroom suppresses curtail entirely — its
// MaxChargeW (5 kW default) plus live load comfortably exceeds PV.
func TestComputePVCurtail_BatteryHeadroomLiftsCap(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 800}) // planner wants curtail
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -3000)
	emitBattery(t, store, "pixii", 0, 0.60) // 60% SoC → 5 kW headroom available
	emitMeter(t, store, "meter", -2500)     // exporting 2.5 kW (load present but PV bigger)

	got := findCurtail(ComputePVCurtail(st, store))
	if len(got) != 0 {
		t.Errorf("battery headroom should suppress curtail (limit >> PV); got %+v", got)
	}
}

func TestComputePVCurtail_ExplicitZeroChargeLimitAddsNoBatteryHeadroom(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 500})
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	st.DriverLimits = map[string]PowerLimits{
		"pixii": {
			MaxChargeWSet:    true,
			MaxDischargeW:    5000,
			MaxDischargeWSet: true,
		},
	}
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -3000)
	emitBattery(t, store, "pixii", 0, 0.60)
	emitMeter(t, store, "meter", -2500)

	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["solaredge"]-500) > 1e-3 {
		t.Errorf("zero charge limit invented battery headroom: want 500 W PV limit, got %.2f", got["solaredge"])
	}
}

// Battery essentially full (SoC >= ceiling) and no EV reserve →
// planner-warranted curtail goes through, capped at live load only.
func TestComputePVCurtail_FullBatteryNoHeadroomCurtails(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 500})
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -3000)
	emitBattery(t, store, "pixii", 0, 0.995) // above ceiling — no headroom
	emitMeter(t, store, "meter", -2500)      // exporting 2.5 kW → live load = 500 W

	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["solaredge"]-500) > 1e-3 {
		t.Errorf("want solaredge capped at live load (500 W), got %.2f", got["solaredge"])
	}
}

// Load rising mid-slot lifts the cap — self-consumption preserved
// even when planner's stale forecast would have throttled PV.
func TestComputePVCurtail_RisingLoadLiftsCap(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 500}) // planner figured load ≈ 500 W
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -3000)
	emitBattery(t, store, "pixii", 0, 0.995) // full — no battery headroom
	// Live: load actually became 2500 W (heater turned on). Meter
	// reports import = load - pv = 2500 - 3000 = -500 W (still
	// exporting 500 W). live_load = -500 - (-3000) - 0 = 2500 W.
	emitMeter(t, store, "meter", -500)

	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["solaredge"]-2500) > 1e-3 {
		t.Errorf("rising load should lift cap to live load (2500 W), got %.2f", got["solaredge"])
	}
}

// EV PV-charging demand (EVSurplusOnlyReserveW) lifts the cap too,
// even with a full battery and no live load.
func TestComputePVCurtail_EVReserveLiftsCap(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 500})
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	st.EVSurplusOnlyReserveW = 3500 // wallbox wants 3.5 kW from PV
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -3000)
	emitBattery(t, store, "pixii", 0, 0.995)
	emitMeter(t, store, "meter", -3000) // all PV currently exporting

	got := findCurtail(ComputePVCurtail(st, store))
	if len(got) != 0 {
		t.Errorf("EV PV reserve should suppress curtail (3.5 kW > 3 kW PV); got %+v", got)
	}
}

// EVCurtailHeadroomW lifts the cap even when EVSurplusOnlyReserveW is
// zero (plugged-but-stopped EV with SoC headroom). That's the case
// main.go fills with loadpoint.SurplusPotentialW.
func TestComputePVCurtail_EVCurtailHeadroomLiftsCap(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 500})
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	st.EVSurplusOnlyReserveW = 0  // EV isn't drawing — dispatch reserve is 0
	st.EVCurtailHeadroomW = 11000 // but it COULD draw up to 11 kW if PV grew
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -3000)
	emitBattery(t, store, "pixii", 0, 0.995)
	emitMeter(t, store, "meter", -3000)

	got := findCurtail(ComputePVCurtail(st, store))
	if len(got) != 0 {
		t.Errorf("stopped-EV-with-headroom should suppress curtail; got %+v", got)
	}
}

// Manual hold ignores all the live-limit logic — operator override
// must be verbatim, including when the limit would otherwise be lifted.
func TestComputePVCurtail_ManualHoldBypassesLiveLimit(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 0}) // planner not curtailing
	st.SupportsPVCurtail = map[string]bool{"solaredge": true}
	store := telemetry.NewStore()
	emitPV(t, store, "solaredge", -3000)
	emitBattery(t, store, "pixii", 0, 0.50) // big headroom
	emitMeter(t, store, "meter", 0)
	st.SetPVManualHold(PVManualHold{
		Driver:    "solaredge",
		LimitW:    750,
		ExpiresAt: time.Now().Add(time.Minute),
	})

	got := findCurtail(ComputePVCurtail(st, store))
	if abs(got["solaredge"]-750) > 1e-3 {
		t.Errorf("manual hold must be verbatim, got %.2f want 750", got["solaredge"])
	}
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

// 2026-05-27 brick regression. A curtailed driver whose own |PV|
// dropped to ~0 (often because OUR curtail throttled it) used to be
// excluded from the proportional allocation, fall through the release
// path, and receive a `CurtailTarget{LimitW: 0}` → main.go translated
// to `curtail_disable` → Ferroamp Lua published `pplim arg=0` →
// sticky-lock until portal reset. The dispatcher must NOT emit that
// release while the curtail directive is still active and the driver
// is online + supports curtail.
func TestComputePVCurtail_DroppedDueToZeroPVDoesNotEmitRelease(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SupportsPVCurtail = map[string]bool{"ferroamp": true, "sungrow": true}
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 1000})
	store := telemetry.NewStore()

	// Tick 1: both drivers producing; both get curtailed.
	emitPV(t, store, "ferroamp", -2000)
	emitPV(t, store, "sungrow", -2000)
	tick1 := findCurtail(ComputePVCurtail(st, store))
	if !(tick1["ferroamp"] > 0 && tick1["sungrow"] > 0) {
		t.Fatalf("tick1: expected both drivers curtailed, got %+v", tick1)
	}

	// Tick 2: ferroamp's PV crashed to 0 (the curtail throttled it
	// down). Sungrow keeps generating. Directive still wants curtail.
	emitPV(t, store, "ferroamp", 0)
	emitPV(t, store, "sungrow", -2000)
	tick2 := ComputePVCurtail(st, store)
	for _, tg := range tick2 {
		if tg.Driver == "ferroamp" {
			t.Fatalf("ferroamp must NOT receive a release while curtail directive is still active and driver is online — got %+v (would publish pplim=0, sticky-lock trap)", tg)
		}
	}
	// Sungrow should still get a fresh non-zero target.
	gotSungrow := false
	for _, tg := range tick2 {
		if tg.Driver == "sungrow" && tg.LimitW > 0 {
			gotSungrow = true
		}
	}
	if !gotSungrow {
		t.Errorf("tick2: sungrow should still be curtailed, got %+v", tick2)
	}
	// Ferroamp must remain in LastCurtailedDrivers (suppressed-track),
	// so a future allocation knows its baseline.
	if !st.LastCurtailedDrivers["ferroamp"] {
		t.Errorf("ferroamp should remain tracked in LastCurtailedDrivers after suppression")
	}
}

// A per-driver share that rounds to ~0 (≤ curtailMinPerDriverW) must
// also be suppressed. Same trap as the above test, but the trigger is
// proportional-allocation rounding rather than a |PV|==0 reading.
func TestComputePVCurtail_TinyShareSuppressedNotPublishedAsZero(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SupportsPVCurtail = map[string]bool{"ferroamp": true, "sungrow": true}
	// Tiny PVLimitW vs huge sungrow PV → ferroamp's share is < 1 W.
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 100})
	store := telemetry.NewStore()
	emitPV(t, store, "ferroamp", -1) // 1 W abs
	emitPV(t, store, "sungrow", -10000)

	got := ComputePVCurtail(st, store)
	for _, tg := range got {
		if tg.LimitW > 0 && tg.LimitW <= 1.0 {
			t.Fatalf("per-driver share <= curtailMinPerDriverW must be suppressed (sticky-pplim trap), got %+v", tg)
		}
		if tg.Driver == "ferroamp" && tg.LimitW == 0 {
			t.Fatalf("ferroamp must not receive a zero release here (would publish pplim=0), got %+v", tg)
		}
	}
}

// Removing a driver from `SupportsPVCurtail` (operator opted out via
// config) IS a legitimate release event — the dispatcher won't be
// sending curtail to it anymore, so the driver-side pplim should be
// released. This stays as the existing semantics; the brick fix only
// changes the |PV|==0 suppression behaviour.
func TestComputePVCurtail_RemovedFromSupportsStillEmitsRelease(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SupportsPVCurtail = map[string]bool{"ferroamp": true}
	st.LastCurtailedDrivers = map[string]bool{"ferroamp": true}
	st.SlotDirective = stubSlotDirective(SlotDirective{PVLimitW: 1000})
	store := telemetry.NewStore()
	emitPV(t, store, "ferroamp", -2000)

	// Operator removes ferroamp from supports map between ticks.
	st.SupportsPVCurtail = map[string]bool{}

	got := ComputePVCurtail(st, store)
	if len(got) != 1 || got[0].Driver != "ferroamp" || got[0].LimitW != 0 {
		t.Fatalf("removed-from-supports driver must get a release, got %+v", got)
	}
}

// When the slot directive clears (curtail epoch ends), every previously
// curtailed driver must receive an explicit release — even ones whose
// |PV| has been 0 (which would otherwise be suppressed per the brick
// fix). This is the normal end-of-slot path that the original code
// was conflating with the |PV|==0 drop-out path.
func TestComputePVCurtail_SlotClearReleasesEvenZeroPVDrivers(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SupportsPVCurtail = map[string]bool{"ferroamp": true}
	st.LastCurtailedDrivers = map[string]bool{"ferroamp": true}
	st.SlotDirective = stubSlotDirective(SlotDirective{}) // PVLimitW=0 → curtail cleared
	store := telemetry.NewStore()
	emitPV(t, store, "ferroamp", 0) // |PV|==0 path

	got := ComputePVCurtail(st, store)
	if len(got) != 1 || got[0].Driver != "ferroamp" || got[0].LimitW != 0 {
		t.Fatalf("end-of-slot must release even zero-PV drivers, got %+v", got)
	}
	if len(st.LastCurtailedDrivers) != 0 {
		t.Errorf("LastCurtailedDrivers should be cleared after the release tick, got %+v", st.LastCurtailedDrivers)
	}
}
