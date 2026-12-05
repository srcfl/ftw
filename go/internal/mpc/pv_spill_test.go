package mpc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// spillFixture is a summer day on a site that cannot curtail PV: a 3 kW export
// limit, a 6 kW battery of 16 kWh and a house that uses 1 kW. The peak needs
// more than the battery's power and more than its room.
func spillFixture(genW []float64) ([]Slot, Params) {
	start := time.Date(2026, 6, 21, 6, 0, 0, 0, time.UTC).UnixMilli()
	var slots []Slot
	for i, g := range genW {
		slots = append(slots, Slot{StartMs: start + int64(i)*3600000, LenMin: 60, PVW: -g, LoadW: 1000,
			PriceOre: 140, SpotOre: 40, Limits: PowerLimits{MaxImportW: 16000, MaxExportW: 3000}})
	}
	p := Params{Mode: ModeSelfConsumption, CapacityWh: 16000, InitialSoC: .1, SoCMin: .1, SoCMax: .95,
		SoCLevels: 81, ActionLevels: 81, MaxChargeW: 6000, MaxDischargeW: 6000,
		ChargeEfficiency: .95, DischargeEfficiency: .95, TerminalSoCPrice: 60}
	return slots, p
}

var heddanPeakW = []float64{4000, 9000, 14000, 16000, 16000, 14000, 9000, 4000, 0, 0}

// unavoidableSpillKWh is the export past the limit that no plan avoids when
// the battery cannot discharge between the peak's slots: what exceeds its
// charge power, and what exceeds its room from the start to full.
func unavoidableSpillKWh(slots []Slot, p Params) float64 {
	var pastPower, absorbable float64
	for _, s := range slots {
		overKWh := s.Limits.spillW(s.LoadW+s.PVW) * s.DurationHours() / 1000
		chargeKWh := p.MaxChargeW * s.DurationHours() / 1000
		pastPower += max(0, overKWh-chargeKWh)
		absorbable += min(overKWh, chargeKWh)
	}
	roomKWh := (p.SoCMax - p.InitialSoC) * p.CapacityWh / p.ChargeEfficiency / 1000
	return pastPower + max(0, absorbable-roomKWh)
}

func planSpillKWh(plan Plan) float64 {
	var kwh float64
	for _, a := range plan.Actions {
		kwh += a.PVSpillW * a.DurationHours() / 1000
	}
	return kwh
}

func checkSpillPlan(t *testing.T, slots []Slot, p Params, plan Plan) {
	t.Helper()
	if len(plan.Actions) != len(slots) {
		t.Fatalf("plan covers %d of %d slots", len(plan.Actions), len(slots))
	}
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatal(err)
	}
	for i, a := range plan.Actions {
		if a.GridW < -slots[i].Limits.MaxExportW-solverGridLimitToleranceW {
			t.Fatalf("slot %d schedules export %.0f W past the %.0f W limit", i, -a.GridW, slots[i].Limits.MaxExportW)
		}
	}
	if spill, least := planSpillKWh(plan), unavoidableSpillKWh(slots, p); spill > least+.25 {
		t.Fatalf("plan spills %.2f kWh; only %.2f kWh is unavoidable", spill, least)
	}
}

// Before the fix both planners called the peak infeasible, and Core published
// a reserve plan that ended before it.
func TestCorePlansThroughAPVPeakBeyondBatteryAndExportLimit(t *testing.T) {
	slots, p := spillFixture(heddanPeakW)
	slots[4].SpotOre = -20 // a curtailment hint beside the spill
	for _, mode := range []Mode{ModeSelfConsumption, ModePassiveArbitrage, ModeArbitrage} {
		p.Mode = mode
		plan, used, err := corePlanWithRecovery(context.Background(), slots, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(used) != len(slots) || plan.Solver == nil || plan.Solver.Fallback {
			t.Fatalf("%s: plan stops at slot %d of %d: %+v", mode, len(used), len(slots), plan.Solver)
		}
		checkSpillPlan(t, slots, p, plan)
		if plan.Actions[3].PVSpillW <= 0 || !strings.Contains(plan.Actions[3].Reason, "PV above export limit") {
			t.Fatalf("%s: the peak's spill is hidden: %+v", mode, plan.Actions[3])
		}
	}
}

// A car with a departure goal sends Core straight to the reserve builder.
// Before the fix it called the peak infeasible and published a plan that
// ended before it.
func TestCoreReservePlansThroughAPVPeakForACarWithAGoal(t *testing.T) {
	slots, p := spillFixture(heddanPeakW)
	p.Loadpoint = &LoadpointSpec{ID: "car", CapacityWh: 60000, InitialSoC: .5, SoCMax: 1, Levels: 11,
		PluggedIn: true, TargetSoC: .8, TargetSlotIdx: 8, MinChargeW: 4140, MaxChargeW: 11040,
		AllowedStepsW: []float64{0, 4140, 7360, 11040}, ChargeEfficiency: .9, NoBatteryToEV: true}
	for _, mode := range []Mode{ModeSelfConsumption, ModePassiveArbitrage, ModeArbitrage} {
		p.Mode = mode
		plan, used, err := corePlanWithRecovery(context.Background(), slots, p)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if len(used) != len(slots) || plan.Solver == nil || plan.Solver.Fallback {
			t.Fatalf("%s: plan stops at slot %d of %d: %+v", mode, len(used), len(slots), plan.Solver)
		}
		checkSpillPlan(t, slots, p, plan)
		if missing := plan.LoadpointShortfallWh["car"]; missing > 0 {
			t.Fatalf("%s: car misses its goal by %.0f Wh", mode, missing)
		}
	}
}

// The car's goal fits in PV the site would cut. Before the fix the pricing
// pass never moved car charging into a slot that spills, so the car charged
// from the grid in the morning while the noon peak was cut.
func TestCoreReserveChargesTheCarFromPVSpill(t *testing.T) {
	slots, p := spillFixture(heddanPeakW)
	p.Loadpoint = &LoadpointSpec{ID: "car", CapacityWh: 60000, InitialSoC: .5, SoCMax: 1, Levels: 11,
		PluggedIn: true, TargetSoC: .8, TargetSlotIdx: 8, MinChargeW: 4140, MaxChargeW: 11040,
		AllowedStepsW: []float64{0, 4140, 7360, 11040}, ChargeEfficiency: .9, NoBatteryToEV: true}
	for _, mode := range []Mode{ModeSelfConsumption, ModePassiveArbitrage, ModeArbitrage} {
		p.Mode = mode
		plan, _, err := corePlanWithRecovery(context.Background(), slots, p)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		checkSpillPlan(t, slots, p, plan)
		if missing := plan.LoadpointShortfallWh["car"]; missing > 0 {
			t.Fatalf("%s: car misses its goal by %.0f Wh", mode, missing)
		}
		var carKWh float64
		for i, a := range plan.Actions {
			carKWh += a.LoadpointW * a.DurationHours() / 1000
			if -slots[i].PVW < slots[i].LoadW {
				continue
			}
			pulseGridW(a, func(share, gridW float64) {
				if gridW > solverGridLimitToleranceW {
					t.Fatalf("%s: slot %d imports %.0f W for %.0f%% of the slot while PV covers the house", mode, i, gridW, share*100)
				}
			})
		}
		if spill, least := planSpillKWh(plan), unavoidableSpillKWh(slots, p); spill > least-carKWh+.25 {
			t.Fatalf("%s: plan spills %.2f kWh; the car takes %.2f kWh of the %.2f kWh the battery cannot", mode, spill, carKWh, least)
		}
	}
}

// Whole-slot charges rarely add up to the goal. The car takes the smallest
// one that covers the rest from spill, never past its own ceiling.
func TestCoreReserveTopsUpTheCarFromSpillBelowItsCeiling(t *testing.T) {
	slots, p := spillFixture(heddanPeakW)
	for _, ceiling := range []float64{1, .8} {
		p.Loadpoint = &LoadpointSpec{ID: "car", CapacityWh: 60000, InitialSoC: .5, SoCMax: ceiling, Levels: 11,
			PluggedIn: true, TargetSoC: .8, TargetSlotIdx: 8, MinChargeW: 4140, MaxChargeW: 11040,
			AllowedStepsW: []float64{0, 4140, 7360, 11040}, ChargeEfficiency: .9, NoBatteryToEV: true}
		plan, _, err := corePlanWithRecovery(context.Background(), slots, p)
		if err != nil {
			t.Fatalf("ceiling %.1f: %v", ceiling, err)
		}
		checkSpillPlan(t, slots, p, plan)
		// One hour at the smallest step.
		stepSoC := 4140 * .9 / 60000
		if got := plan.Actions[len(plan.Actions)-1].LoadpointSoC; got < .8-1e-6 || got > min(ceiling, .8+stepSoC)+1e-6 {
			t.Fatalf("ceiling %.1f: car ends at %.4f; want the goal 0.8 plus at most one step, and no more than its ceiling", ceiling, got)
		}
	}
}

// A negative export price pays the battery to fill in the morning. The plan
// still keeps room for the peak, since that spill would go past the limit on
// a site whose inverter does not cut it.
func TestCoreKeepsBatteryRoomForAPVPeakAtNegativePrices(t *testing.T) {
	slots, p := spillFixture([]float64{4000, 4000, 4000, 12000, 12000, 0, 0, 0})
	for i := range 3 {
		slots[i].SpotOre = -100
	}
	for _, mode := range []Mode{ModeSelfConsumption, ModePassiveArbitrage, ModeArbitrage} {
		p.Mode = mode
		plan, err := OptimizeContext(context.Background(), slots, p)
		if err != nil {
			t.Fatal(err)
		}
		checkSpillPlan(t, slots, p, plan)
	}
}

// A full battery before a peak should serve the house first, even when the
// owner's wear price is higher than anything the energy is worth: spill past
// the limit is not a price the plan may weigh against wear.
func TestCoreDischargesForPVPeakRoomDespiteTheWearPrice(t *testing.T) {
	slots, p := spillFixture([]float64{0, 0, 0, 12000, 12000, 0})
	for i := range slots {
		slots[i].PriceOre, slots[i].SpotOre = 20, 5
	}
	p.InitialSoC = p.SoCMax
	spill := func(wearOreKwh float64) float64 {
		q := p
		q.BatteryWearOreKwh = wearOreKwh
		plan, err := OptimizeContext(context.Background(), slots, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Actions) != len(slots) {
			t.Fatalf("wear %.0f: plan covers %d of %d slots", wearOreKwh, len(plan.Actions), len(slots))
		}
		if err := ValidatePlan(slots, q, &plan); err != nil {
			t.Fatalf("wear %.0f: %v", wearOreKwh, err)
		}
		return planSpillKWh(plan)
	}
	if free, worn := spill(0), spill(1000); worn > free+.25 {
		t.Fatalf("wear price 1000 öre/kWh: plan spills %.2f kWh; %.2f kWh without wear", worn, free)
	}
}

func TestValidatePlanAcceptsSpillOnlyWhileTheBatteryTakesAllItCan(t *testing.T) {
	slots, p := spillFixture([]float64{16000})
	action := func(batteryW, gridW, spillW float64) Plan {
		a := Action{SlotStartMs: slots[0].StartMs, SlotLenMin: 60, PVW: slots[0].PVW, LoadW: 1000,
			BatteryW: batteryW, GridW: gridW, PVSpillW: spillW,
			SoC: p.InitialSoC + batteryW*p.ChargeEfficiency/p.CapacityWh}
		a.CostOre = reserveSlotCost(slots[0], p, a)
		return Plan{Actions: []Action{a}, TotalCostOre: a.CostOre}
	}
	good := action(6000, -3000, 6000)
	if err := ValidatePlan(slots, p, &good); err != nil {
		t.Fatalf("full charge at the export limit: %v", err)
	}
	full := p
	full.InitialSoC = p.SoCMax - 2000*p.ChargeEfficiency/p.CapacityWh
	filling := action(2000, -3000, 10000)
	filling.Actions[0].SoC = p.SoCMax
	if err := ValidatePlan(slots, full, &filling); err != nil {
		t.Fatalf("a battery that ends full: %v", err)
	}
	curtailed := action(6000, -3000, 6000)
	curtailed.Actions[0].PVCurtailActive, curtailed.Actions[0].PVLimitW = true, 10000
	for name, tc := range map[string]struct {
		plan Plan
		want string
	}{
		"battery could charge more": {action(5000, -3000, 7000), "can still charge"},
		"export past the limit":     {action(6000, -3500, 5500), "not at the export limit"},
		"raw export, no spill":      {action(6000, -9000, 0), "violates grid limits"},
		"more spill than PV":        {action(6000, -3000, 17000), "exceeds forecast generation"},
		"spill and curtailment":     {curtailed, "beside planned curtailment"},
	} {
		if err := ValidatePlan(slots, p, &tc.plan); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: ValidatePlan = %v, want %q", name, err, tc.want)
		}
	}
}

// Energyplan 0.8.1 has no spill and still answers infeasible. The service
// then publishes Core's plan for the whole horizon, not a plan that ends
// before the peak.
func TestNativeEnergyplanPVPeakBeyondBatteryGetsAFullCorePlan(t *testing.T) {
	svc := shadowTestService(t)
	worker := nativeWorker(t, 500*time.Millisecond)
	t.Cleanup(func() { svc.replanWG.Wait(); svc.shadowWG.Wait(); _ = worker.Close() })
	svc.Optimizer = &EnergyplanOptimizer{ExternalOptimizer: worker}
	start := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	svc.now = func() time.Time { return start }
	slots, p := spillFixture(heddanPeakW)
	svc.Defaults = p
	svc.FuseMaxW, svc.MaxExportW, svc.PVForecastSafetyK = 16000, 3000, 0
	for i, s := range slots {
		if err := svc.Store.SavePrices([]state.PricePoint{{Zone: "SE3", SlotTsMs: start.Add(time.Duration(i) * time.Hour).UnixMilli(),
			SlotLenMin: 60, SpotOreKwh: s.SpotOre, TotalOreKwh: s.PriceOre, Source: "test", FetchedAtMs: start.UnixMilli()}}); err != nil {
			t.Fatal(err)
		}
	}
	svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
		return ForecastInputs{Load: func(time.Time) float64 { return 1000 }, Resolve: func(_ context.Context, in []Slot) []Slot {
			for i := range in {
				in[i].PVW, in[i].LoadW = slots[min(i, len(slots)-1)].PVW, 1000
			}
			return in
		}}
	}
	plan := svc.Replan(context.Background())
	if plan == nil {
		t.Fatalf("no plan: %+v", svc.PlanningFailureSnapshot())
	}
	if plan.Solver == nil || plan.Solver.Engine != "core" || !strings.Contains(plan.Solver.FallbackReason, "infeasible") {
		t.Fatalf("want Core's plan after Energyplan's infeasible answer: %+v", plan.Solver)
	}
	if strings.Contains(plan.Solver.FallbackReason, "Plan ends at") {
		t.Fatalf("plan ends before the peak: %s", plan.Solver.FallbackReason)
	}
	checkSpillPlan(t, svc.lastSlots, svc.lastParams, *plan)
}
