package mpc

import (
	"context"
	"testing"
	"time"
)

// exportRoomFixture is a summer day with a 3 kW export limit: the house uses
// 1 kW and midday PV goes well past what the grid may take. Caution (k 0.3,
// σ 0.5) takes 15 % off every PV slot.
func exportRoomFixture(genW []float64) (point, risk []Slot, p Params) {
	start := time.Date(2026, 6, 21, 6, 0, 0, 0, time.UTC).UnixMilli()
	spot := []float64{5, 5, 40, 40, 40, 40, 30, 30, 80, 80}
	for i, g := range genW {
		point = append(point, Slot{StartMs: start + int64(i)*3600000, LenMin: 60, PVW: -g, LoadW: 1000,
			PriceOre: 100 + spot[i], SpotOre: spot[i], Limits: PowerLimits{MaxImportW: 16000, MaxExportW: 3000}})
	}
	risk = append([]Slot(nil), point...)
	applyPVDownsidePerSlot(risk, .3, .5, 0)
	p = Params{Mode: ModeSelfConsumption, CapacityWh: 16000, InitialSoC: .1, SoCMin: .1, SoCMax: .95,
		SoCLevels: 81, ActionLevels: 81, MaxChargeW: 6000, MaxDischargeW: 6000,
		ChargeEfficiency: .95, DischargeEfficiency: .95, TerminalSoCPrice: 60}
	return point, risk, p
}

// pointOverrunKWh is the energy above the export limit when the plan's
// battery and car run as planned but PV arrives as the point forecast said.
// Planned spill counts: on these sites nothing in Core cuts it.
func pointOverrunKWh(point, used []Slot, plan Plan) float64 {
	var kwh float64
	for i, a := range plan.Actions {
		gridW := a.GridW - a.PVSpillW + point[i].PVW - used[i].PVW
		if over := -gridW - point[i].Limits.MaxExportW; over > 0 {
			kwh += over * a.DurationHours() / 1000
		}
	}
	return kwh
}

func cautionChoice(t *testing.T, point, risk []Slot, p Params, solve forecastSolve) forecastChoice {
	t.Helper()
	now := func() time.Time { return time.UnixMilli(point[0].ExecutionStart()) }
	choice, err := planWithForecastMargin(context.Background(), point, risk, p, now, solve)
	if err != nil {
		t.Fatal(err)
	}
	if choice.withoutCaution || !sameForecast(choice.slots, risk) {
		t.Fatalf("the plan dropped forecast caution: %s", choice.warning)
	}
	return choice
}

func TestCautionKeepsBatteryRoomForThePointForecastPeak(t *testing.T) {
	point, risk, p := exportRoomFixture([]float64{2000, 4000, 6000, 8000, 8000, 6000, 4000, 2000, 0, 0})
	for _, mode := range []Mode{ModeSelfConsumption, ModePassiveArbitrage, ModeArbitrage} {
		p.Mode = mode
		plain, used, err := corePlanWithRecovery(context.Background(), risk, p)
		if err != nil {
			t.Fatal(err)
		}
		// Without the room the fixture shows the fault: the cautious plan
		// fills the battery in the morning and spills the point forecast's peak.
		if spill := pointOverrunKWh(point, used, plain); spill < 3 {
			t.Fatalf("%s: plain caution spills %.2f kWh; the fixture no longer shows the fault", mode, spill)
		}
		choice := cautionChoice(t, point, risk, p, corePlanWithRecovery)
		if spill := pointOverrunKWh(point, choice.slots, choice.plan); spill > .01 {
			t.Fatalf("%s: caution spills %.2f kWh of the point forecast above the export limit", mode, spill)
		}
		if choice.plan.Solver != nil && choice.plan.Solver.Fallback {
			t.Fatalf("%s: room cost the optimised plan: %+v", mode, choice.plan.Solver)
		}
	}
}

func TestCautionKeepsRoomWhenThePointPeakCannotFit(t *testing.T) {
	// At 10.5 kW the point forecast leaves 9.5 kW, more than the 6 kW charger
	// and 3 kW export can take; the cautious 8.9 kW fits. The room solve
	// spills against the lowered limit; under the real limit that spill is
	// export, so the room plan stands and the point forecast overruns only
	// by the 0.5 kWh no plan can avoid.
	point, risk, p := exportRoomFixture([]float64{2000, 4000, 10500, 4000, 2000, 0, 0, 0, 0, 0})
	plain, used, err := corePlanWithRecovery(context.Background(), risk, p)
	if err != nil || plain.Solver == nil || plain.Solver.Fallback {
		t.Fatalf("the plain cautious plan must be an optimised plan: %v %+v", err, plain.Solver)
	}
	var limits [][]float64
	choice := cautionChoice(t, point, risk, p, func(ctx context.Context, inputs []Slot, p Params) (Plan, []Slot, error) {
		row := make([]float64, len(inputs))
		for i, s := range inputs {
			row[i] = s.Limits.MaxExportW
		}
		limits = append(limits, row)
		return corePlanWithRecovery(ctx, inputs, p)
	})
	if len(limits) != 1 || limits[0][2] >= 3000 {
		t.Fatalf("want one solve with room, got export limits %v", limits)
	}
	if choice.plan.Solver == nil || choice.plan.Solver.Fallback {
		t.Fatalf("room cost the optimised plan: %+v", choice.plan.Solver)
	}
	for i, s := range choice.slots {
		if s.Limits != risk[i].Limits {
			t.Fatalf("slot %d keeps the room's limits %+v, want the site's %+v", i, s.Limits, risk[i].Limits)
		}
		if a := choice.plan.Actions[i]; a.PVSpillW > 0 {
			t.Fatalf("slot %d spills %.0f W of the cautious forecast, which fits", i, a.PVSpillW)
		}
	}
	plainKWh, roomKWh := pointOverrunKWh(point, used, plain), pointOverrunKWh(point, choice.slots, choice.plan)
	if roomKWh > .51 || roomKWh > plainKWh+.01 {
		t.Fatalf("the point forecast overruns the room plan by %.2f kWh (plain caution %.2f, unavoidable 0.50)", roomKWh, plainKWh)
	}
}

func TestPointExportRoomOnlyLowersLimitsCautionCut(t *testing.T) {
	point := []Slot{
		{PVW: -8000, Limits: PowerLimits{MaxExportW: 3000}}, // cut 1200 W
		{PVW: -8000, Limits: PowerLimits{MaxExportW: 1000}}, // cut beyond the limit
		{PVW: -8000}, // no export limit
		{PVW: 0, Limits: PowerLimits{MaxExportW: 3000}}, // night
	}
	risk := append([]Slot(nil), point...)
	risk[0].PVW, risk[1].PVW, risk[2].PVW = -6800, -6800, -6800
	got := withPointExportRoom(point, risk, Params{})
	if got == nil {
		t.Fatal("caution cut PV under an export limit, so the limit must drop")
	}
	want := []float64{1800, 1, 0, 3000}
	for i, w := range want {
		if got[i].Limits.MaxExportW != w {
			t.Fatalf("slot %d export limit %g, want %g", i, got[i].Limits.MaxExportW, w)
		}
	}
	if risk[0].Limits.MaxExportW != 3000 {
		t.Fatal("the caller's cautious slots must stay unchanged")
	}
	if withPointExportRoom(point, point, Params{}) != nil {
		t.Fatal("without a PV cut no limit changes")
	}
	curtailable := Params{PVCurtailment: PVCurtailment{Driver: "pv", Proof: "proof", MinW: 2, MaxW: 20000}}
	if withPointExportRoom(point, risk, curtailable) != nil {
		t.Fatal("planned curtailment is an absolute PV cap; a curtailable site keeps its limits")
	}
}

func TestNativeEnergyplanCautionKeepsBatteryRoomForThePointForecastPeak(t *testing.T) {
	worker := nativeWorker(t, 500*time.Millisecond)
	t.Cleanup(func() { _ = worker.Close() })
	solve := func(ctx context.Context, inputs []Slot, p Params) (Plan, []Slot, error) {
		plan, err := worker.Optimize(ctx, inputs, p)
		return plan, inputs, err
	}
	point, risk, p := exportRoomFixture([]float64{2000, 4000, 6000, 8000, 8000, 6000, 4000, 2000, 0, 0})
	for _, mode := range []Mode{ModeSelfConsumption, ModePassiveArbitrage, ModeArbitrage} {
		p.Mode = mode
		plain, used, err := solve(context.Background(), risk, p)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: plain caution spills %.2f kWh", mode, pointOverrunKWh(point, used, plain))
		choice := cautionChoice(t, point, risk, p, solve)
		if spill := pointOverrunKWh(point, choice.slots, choice.plan); spill > .01 {
			t.Fatalf("Energyplan, %s: caution spills %.2f kWh of the point forecast above the export limit", mode, spill)
		}
	}
}
