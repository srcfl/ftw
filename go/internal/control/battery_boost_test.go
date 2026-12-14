package control

import (
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestBatteryBoostEnergyDispatchCoversOnlyLeasedLoadpointWatts(t *testing.T) {
	store := seedStore(10000, []struct {
		name          string
		currentW, soc float64
	}{{"battery", 0, 0.8}})
	store.Update("leased-ev", telemetry.DerEV, 3000, nil, nil)
	store.DriverHealthMut("leased-ev").RecordSuccess()
	store.Update("plain-ev", telemetry.DerEV, 6000, nil, nil)
	store.DriverHealthMut("plain-ev").RecordSuccess()
	now := time.Now()
	state := NewState(0, 0, "ferroamp")
	state.Mode = ModePlannerArbitrage
	state.UseEnergyDispatch = true
	state.SlewRateW = 100000
	state.MinDispatchIntervalS = 0
	state.BatteryBoostEVChargingW = 3000
	state.SlotDirective = func(time.Time) (SlotDirective, bool) {
		return SlotDirective{
			SlotStart: now, SlotEnd: now.Add(15 * time.Minute),
			BatteryEnergyWh: -2250, // stale plan asks for -9 kW
		}, true
	}
	targets := ComputeDispatch(store, state, map[string]float64{"battery": 10000}, 50000)
	if len(targets) != 1 || targets[0].TargetW != -4000 {
		t.Fatalf("targets = %+v, want leased 3 kW + house 1 kW only", targets)
	}
}

func TestBatteryBoostCoverageIsLimitedToAuthorisedLiveWatts(t *testing.T) {
	state := &State{EVChargingW: 9000, BatteryBoostEVChargingW: 3000}
	if got := state.coveredEVChargingW(); got != 3000 {
		t.Fatalf("covered = %.0f, want 3000", got)
	}
	if got := state.uncoveredEVChargingW(); got != 6000 {
		t.Fatalf("uncovered = %.0f, want 6000", got)
	}
	state.BatteryCoversEV = true
	if got := state.coveredEVChargingW(); got != 9000 {
		t.Fatalf("legacy covered = %.0f, want 9000", got)
	}
}

func TestBatteryBoostReserveClampsNormalDischarge(t *testing.T) {
	store := telemetry.NewStore()
	soc := 0.30
	store.Update("battery", telemetry.DerBattery, 0, &soc, nil)
	state := &State{BatteryBoostReserveSoC: 0.30}
	got := applyBatteryBoostReserve([]DispatchTarget{{Driver: "battery", TargetW: -4000}}, store, state, map[string]float64{"battery": 10000})
	if len(got) != 1 || got[0].TargetW != 0 || !got[0].Clamped {
		t.Fatalf("reserve clamp = %+v", got)
	}

	soc = 0.31
	store.Update("battery", telemetry.DerBattery, 0, &soc, nil)
	got = applyBatteryBoostReserve([]DispatchTarget{{Driver: "battery", TargetW: -4000}}, store, state, map[string]float64{"battery": 10000})
	if got[0].TargetW != -4000 {
		t.Fatalf("above reserve target = %.0f, want -4000", got[0].TargetW)
	}
}

func TestSocBandClampsBothWaysUntilItIsReleased(t *testing.T) {
	store := telemetry.NewStore()
	soc := 0.40
	store.Update("battery", telemetry.DerBattery, 0, &soc, nil)
	state := &State{SocBandFloorSoC: 0.50, SocBandCeilingSoC: 0.60}
	got := applyBatteryBoostReserve([]DispatchTarget{{Driver: "battery", TargetW: -4000}}, store, state, map[string]float64{"battery": 10000})
	if len(got) != 1 || got[0].TargetW != 0 || !got[0].Clamped {
		t.Fatalf("under the floor = %+v", got)
	}
	soc = 0.70
	store.Update("battery", telemetry.DerBattery, 0, &soc, nil)
	got = applySocBandCeiling([]DispatchTarget{{Driver: "battery", TargetW: 4000}}, store, state, map[string]float64{"battery": 10000})
	if len(got) != 1 || got[0].TargetW != 0 || !got[0].Clamped {
		t.Fatalf("over the ceiling = %+v", got)
	}
	// Off the grid the control loop stores 0 for both: the band is released
	// and the plan's charge and discharge are left alone.
	state.SocBandFloorSoC, state.SocBandCeilingSoC = 0, 0
	soc = 0.40
	store.Update("battery", telemetry.DerBattery, 0, &soc, nil)
	got = applyBatteryBoostReserve([]DispatchTarget{{Driver: "battery", TargetW: -4000}}, store, state, map[string]float64{"battery": 10000})
	if got[0].TargetW != -4000 || got[0].Clamped {
		t.Fatalf("released floor = %+v", got)
	}
	got = applySocBandCeiling([]DispatchTarget{{Driver: "battery", TargetW: 4000}}, store, state, map[string]float64{"battery": 10000})
	if got[0].TargetW != 4000 || got[0].Clamped {
		t.Fatalf("released ceiling = %+v", got)
	}
}

func TestBatteryBoostReserveFailsClosedWithoutSoC(t *testing.T) {
	store := telemetry.NewStore()
	store.Update("battery", telemetry.DerBattery, 0, nil, nil)
	state := &State{BatteryBoostReserveSoC: 0.30}
	got := applyBatteryBoostReserve([]DispatchTarget{{Driver: "battery", TargetW: -1000}}, store, state, map[string]float64{"battery": 10000})
	if got[0].TargetW != 0 {
		t.Fatalf("missing SoC target = %.0f, want 0", got[0].TargetW)
	}
}

func TestBatteryBoostReserveCapsBetweenTickOvershoot(t *testing.T) {
	store := telemetry.NewStore()
	soc := 0.3001 // only 1 Wh above a 30% reserve on a 10 kWh pack
	store.Update("battery", telemetry.DerBattery, 0, &soc, nil)
	state := &State{BatteryBoostReserveSoC: 0.30, MinDispatchIntervalS: 5}
	got := applyBatteryBoostReserve(
		[]DispatchTarget{{Driver: "battery", TargetW: -4000}}, store, state,
		map[string]float64{"battery": 10000},
	)
	// 1 Wh headroom × 0.9 efficiency × 3600 / 5 s = 648 W.
	if got[0].TargetW < -649 || got[0].TargetW > -647 {
		t.Fatalf("near-reserve target = %.1f W, want about -648 W", got[0].TargetW)
	}
}

func TestFuseEmergencyRemainsSuperiorToBatteryBoostReserve(t *testing.T) {
	store := seedStore(7000, []struct {
		name          string
		currentW, soc float64
	}{{"battery", 0, 0.30}})
	state := NewState(0, 0, "ferroamp")
	state.BatteryBoostReserveSoC = 0.30
	state.DriverLimits = map[string]PowerLimits{"battery": {MaxDischargeW: 5000}}
	targets := applyDispatchSafetyPipeline(
		[]DispatchTarget{{Driver: "battery", TargetW: -1000}},
		store, state, map[string]float64{"battery": 10000}, 5000,
		dispatchSafetyOptions{},
	)
	if len(targets) != 1 || targets[0].TargetW >= 0 {
		t.Fatalf("fuse emergency did not override lease reserve: %+v", targets)
	}
}

// A boost covers the house and the boosted car even when the arbitrage plan
// keeps the battery for later (idle slot) or charges it (charge slot). The
// battery stops at grid zero: car draw the charger still reports but the
// meter no longer shows is never exported.
func TestBatteryBoostCoversCarWhatTheSlotSays(t *testing.T) {
	slots := map[string]SlotDirective{
		"idle":   {BatteryEnergyWh: 0, HasPlannedGridW: true, PlannedGridW: 500},
		"charge": {BatteryEnergyWh: 500, HasPlannedGridW: true, PlannedGridW: 0},
	}
	for name, slot := range slots {
		for _, tc := range []struct {
			gridW, boostW, want float64
		}{
			{8500, 0, 0},        // no boost: the battery does not cover the car
			{8500, 8000, -8500}, // car 8 kW + house 0.5 kW from the battery
			{500, 8000, -500},   // the car stopped; Easee still reports it
		} {
			store := seedStore(tc.gridW, []struct {
				name          string
				currentW, soc float64
			}{{"battery", 0, 0.6}})
			store.Update("easee", telemetry.DerEV, 8000, nil, nil)
			store.DriverHealthMut("easee").RecordSuccess()
			now := time.Now()
			state := NewState(0, 0, "ferroamp")
			state.Mode = ModePlannerArbitrage
			state.UseEnergyDispatch = true
			state.SlewRateW = 100000
			state.MinDispatchIntervalS = 0
			state.DriverLimits = map[string]PowerLimits{"battery": {MaxChargeW: 10000, MaxDischargeW: 10000}}
			state.BatteryBoostEVChargingW = tc.boostW
			dir := slot
			dir.SlotStart, dir.SlotEnd = now, now.Add(15*time.Minute)
			state.SlotDirective = func(time.Time) (SlotDirective, bool) { return dir, true }
			targets := ComputeDispatch(store, state, map[string]float64{"battery": 20000}, 50000)
			var got float64
			for _, tg := range targets {
				got += tg.TargetW
			}
			// Without a boost a slot may still cover the 0.5 kW house, never the car.
			if (tc.want == 0 && got < -501) || (tc.want < 0 && math.Abs(got-tc.want) > 1) {
				t.Errorf("%s slot, grid %.0f, boost %.0f: target %.0f, want %.0f (%+v)",
					name, tc.gridW, tc.boostW, got, tc.want, targets)
			}
		}
	}
}

// The battery follows a boosted car both ways within a tick: down when the
// car slows, and straight to the house (or the plan's idle) when it stops,
// instead of exporting while a controller eases it down. More discharge
// keeps the slew limit; a cut of discharge passes it.
func TestBatteryBoostFollowsTheCarBothWays(t *testing.T) {
	coverLoad := SlotDirective{BatteryEnergyWh: -600, HasPlannedGridW: true, PlannedGridW: 0}
	for _, tc := range []struct {
		name                string
		slot                SlotDirective
		slewW               float64
		rises, slows, stops float64
	}{
		// The idle slot's no-discharge rails return once the car stops.
		{"idle slot", boostIdleSlot, 100000, -8500, -5500, 0},
		{"idle slot, 500 W slew", boostIdleSlot, 500, -500, -5500, 0},
		// A cover-load slot goes on covering the 0.5 kW house.
		{"cover-load slot", coverLoad, 100000, -8500, -5500, -500},
		{"cover-load slot, 500 W slew", coverLoad, 500, -500, -5500, -500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			state := NewState(0, 0, "ferroamp")
			state.Mode = ModePlannerArbitrage
			state.UseEnergyDispatch = true
			state.SlewRateW = tc.slewW
			state.MinDispatchIntervalS = 0
			state.DriverLimits = map[string]PowerLimits{"battery": {MaxChargeW: 10000, MaxDischargeW: 10000}}
			state.clock = func() time.Time { return now }
			dir := tc.slot
			dir.SlotStart, dir.SlotEnd = now, now.Add(15*time.Minute)
			state.SlotDirective = func(time.Time) (SlotDirective, bool) { return dir, true }

			tick := func(batteryW, gridW, carW, boostW float64) float64 {
				t.Helper()
				store := seedStore(gridW, []struct {
					name          string
					currentW, soc float64
				}{{"battery", batteryW, 0.6}})
				store.Update("easee", telemetry.DerEV, carW, nil, nil)
				store.DriverHealthMut("easee").RecordSuccess()
				state.BatteryBoostEVChargingW = boostW
				var sum float64
				for _, tg := range ComputeDispatch(store, state, map[string]float64{"battery": 20000}, 50000) {
					sum += tg.TargetW
				}
				now = now.Add(5 * time.Second)
				return sum
			}

			// House 0.5 kW, car 8 kW: the battery takes both, within the slew.
			if got := tick(0, 8500, 8000, 8000); math.Abs(got-tc.rises) > 1 {
				t.Fatalf("car 8 kW: target %.0f, want %.0f", got, tc.rises)
			}
			// The car slows to 5 kW: the meter shows 3 kW export; back to -5.5 kW now.
			if got := tick(-8500, -3000, 5000, 5000); math.Abs(got-tc.slows) > 1 {
				t.Fatalf("car 5 kW: target %.0f, want %.0f", got, tc.slows)
			}
			// The car stops. The charger reading is 0 while the loadpoint
			// still says 5 kW.
			if got := tick(-5500, -5000, 0, 5000); math.Abs(got-tc.stops) > 1 {
				t.Fatalf("car stopped: target %.0f, want %.0f", got, tc.stops)
			}
		})
	}
}

// boostSite is a closed loop: one battery that follows each command within
// a tick, a house, and a car the boost covers. The site meter and the
// battery share the "ferroamp" driver; the charger is "easee".
type boostSite struct {
	t       *testing.T
	store   *telemetry.Store
	st      *State
	now     time.Time
	battery float64
	slot    SlotDirective
}

func newBoostSite(t *testing.T, mode Mode, slot SlotDirective, toleranceW, slewW float64) *boostSite {
	t.Helper()
	s := &boostSite{t: t, now: time.Now()}
	s.store = seedStore(0, []struct {
		name          string
		currentW, soc float64
	}{{"ferroamp", 0, 0.6}})
	s.st = NewState(0, toleranceW, "ferroamp")
	s.st.Mode = mode
	s.st.UseEnergyDispatch = true
	s.st.SlewRateW = slewW
	s.st.MinDispatchIntervalS = 0
	s.st.DriverLimits = map[string]PowerLimits{"ferroamp": {MaxChargeW: 10000, MaxDischargeW: 10000}}
	s.st.clock = func() time.Time { return s.now }
	s.setSlot(slot)
	s.st.SlotDirective = func(time.Time) (SlotDirective, bool) { return s.slot, true }
	return s
}

// setSlot starts a new 15-minute plan slot now.
func (s *boostSite) setSlot(slot SlotDirective) {
	slot.SlotStart, slot.SlotEnd = s.now, s.now.Add(15*time.Minute)
	s.slot = slot
}

// tick puts the house, the car and the battery's last command on the
// meter, then dispatches. chargerW is the charger's report and leaseW the
// loadpoint's copy of it; both may lag the car. It returns this tick's grid.
func (s *boostSite) tick(houseW, carW, chargerW, leaseW float64) float64 {
	s.t.Helper()
	grid, soc := houseW+carW+s.battery, 0.6
	s.store.Update("ferroamp", telemetry.DerMeter, grid, nil, nil)
	s.store.Update("ferroamp", telemetry.DerBattery, s.battery, &soc, nil)
	s.store.Update("easee", telemetry.DerEV, chargerW, nil, nil)
	s.store.DriverHealthMut("easee").RecordSuccess()
	s.st.BatteryBoostEVChargingW = leaseW
	targets := ComputeDispatch(s.store, s.st, map[string]float64{"ferroamp": 20000}, 50000)
	switch len(targets) {
	case 0: // the dead band keeps the last command
	case 1:
		s.battery = targets[0].TargetW
	default:
		s.t.Fatalf("want one target, got %+v", targets)
	}
	s.now = s.now.Add(5 * time.Second)
	return grid
}

var (
	boostIdleSlot   = SlotDirective{BatteryEnergyWh: 0, HasPlannedGridW: true, PlannedGridW: 500}
	boostChargeSlot = SlotDirective{BatteryEnergyWh: 1250, HasPlannedGridW: true, PlannedGridW: 5500}
)

// The modes whose battery may not sell hold the dead band above 0 W while
// a boost covers the car, as they do without one (#1969). Aimed at 0 W,
// meter and charger lag sold battery energy. planner_arbitrage may export
// and keeps 0 W. The setup guide's slew of 500 W a tick ramps the cover.
func TestBatteryBoostKeepsTheNoExportBand(t *testing.T) {
	const tol = 42.0
	for _, tc := range []struct {
		name string
		mode Mode
		slot SlotDirective
	}{
		{"planner_self", ModePlannerSelf, boostIdleSlot},
		{"planner_cheap idle", ModePlannerCheap, boostIdleSlot},
		{"planner_cheap charge", ModePlannerCheap, boostChargeSlot},
		{"passive idle", ModePlannerPassiveArbitrage, boostIdleSlot},
		{"passive charge", ModePlannerPassiveArbitrage, boostChargeSlot},
		{"arbitrage idle", ModePlannerArbitrage, boostIdleSlot},
		{"arbitrage charge", ModePlannerArbitrage, boostChargeSlot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := newBoostSite(t, tc.mode, tc.slot, tol, 500)
			var grid float64
			for i := range 40 {
				grid = site.tick(500, 8000, 8000, 8000)
				if grid < 0 && tc.mode.batteryMayNotExport() {
					t.Fatalf("tick %d: battery %.0f W exports %.0f W", i, site.battery, -grid)
				}
			}
			grid = site.tick(500, 8000, 8000, 8000)
			lo, hi := tol-1, 2*tol
			if !tc.mode.batteryMayNotExport() {
				lo, hi = -tol, tol
			}
			if grid < lo || grid > hi {
				t.Fatalf("settled with the battery at %.0f W and the grid at %.0f W, want %.0f to %.0f W", site.battery, grid, lo, hi)
			}
		})
	}
}

// The car stops. The charger reports it a tick later and the loadpoint a
// tick after that, and the meter's smoothing shows the drop late. A
// battery that may not export cuts its cover on the next tick, past the
// slew limit, from the latest meter sample: only the tick the car stops
// on exports.
func TestBatteryBoostNoExportCutsAtOnceWhenTheCarStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode Mode
		slot SlotDirective
	}{
		{"planner_self", ModePlannerSelf, boostIdleSlot},
		{"planner_cheap idle", ModePlannerCheap, boostIdleSlot},
		{"planner_cheap charge", ModePlannerCheap, boostChargeSlot},
		{"passive idle", ModePlannerPassiveArbitrage, boostIdleSlot},
		{"passive charge", ModePlannerPassiveArbitrage, boostChargeSlot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, lagTicks := range []int{0, 1} {
				site := newBoostSite(t, tc.mode, tc.slot, 42, 500)
				for range 40 {
					site.tick(500, 8000, 8000, 8000)
				}
				var exportTicks int
				var exportWh float64
				for i := range 12 {
					charger, lease := 0.0, 0.0
					if i < lagTicks {
						charger = 8000
					}
					if i < 2*lagTicks {
						lease = 8000
					}
					if grid := site.tick(500, 0, charger, lease); grid < 0 {
						exportTicks++
						exportWh -= grid * 5 / 3600
					}
				}
				t.Logf("lag %d: %d export ticks, %.1f Wh, battery settled at %.0f W", lagTicks, exportTicks, exportWh, site.battery)
				if exportTicks > 1 {
					t.Fatalf("lag %d: exported on %d ticks (%.1f Wh), want only the tick the car stopped on", lagTicks, exportTicks, exportWh)
				}
			}
		})
	}
}

// A boost that ends where the plan's charge slot begins: the car stops as
// the slot turns. The hold after the boost does not hold the charge back.
// The discharge stops on the next tick, past the slew limit, and the
// battery reaches the plan's charge within the 500 W slew ramp, on the
// energy path and on the legacy grid-target path.
func TestBatteryBoostEndingAtAChargeSlotCharges(t *testing.T) {
	for _, mode := range []Mode{ModePlannerArbitrage, ModePlannerCheap} {
		for _, legacy := range []bool{false, true} {
			name := string(mode)
			if legacy {
				name += " legacy"
			}
			t.Run(name, func(t *testing.T) {
				site := newBoostSite(t, mode, boostIdleSlot, 42, 500)
				planGridW := 500.0
				if legacy {
					site.st.UseEnergyDispatch = false
					site.st.SlotDirective = nil
					site.st.PlanTarget = func(time.Time) (string, float64, string, bool) {
						return string(ModeSelfConsumption), planGridW, "plan", true
					}
				}
				for range 40 {
					site.tick(500, 8000, 8000, 8000)
				}
				if site.battery > -8000 {
					t.Fatalf("boost: battery %.0f W, want the 8.5 kW covered", site.battery)
				}
				site.setSlot(boostChargeSlot)
				planGridW = boostChargeSlot.PlannedGridW
				var grid float64
				for i := range 20 {
					grid = site.tick(500, 0, 0, 0)
					if site.battery < 0 {
						t.Fatalf("tick %d after the boost: battery %.0f W, want the discharge cut", i, site.battery)
					}
				}
				if math.Abs(site.battery-5000) > 100 || math.Abs(grid-5500) > 100 {
					t.Fatalf("charge slot: battery %.0f W, grid %.0f W, want the plan's 5 kW charge at 5.5 kW import", site.battery, grid)
				}
			})
		}
	}
}
