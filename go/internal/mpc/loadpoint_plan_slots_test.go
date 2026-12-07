package mpc

import (
	"context"
	"math"
	"testing"
	"time"
)

// A car charged from the grid, from the sun, from both, from sun the site
// would spill, and from sun the plan curtails. Each slot says how much of the
// charge the site buys and what the charge adds to the plan's own cost.
func TestLoadpointPlanSlotsSplitTheGridFromTheSitesOwnPower(t *testing.T) {
	start := time.Now().UTC().Truncate(15 * time.Minute)
	at := func(i int) int64 { return start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli() }
	car := func(w float64) map[string]float64 { return map[string]float64{"garage": w} }
	plan := &Plan{GeneratedAtMs: time.Now().UnixMilli(), Actions: []Action{
		// Already over: never a slot.
		{SlotStartMs: at(-1), SlotLenMin: 15, PriceOre: 200, SpotOre: 100, LoadW: 500, GridW: 11500, LoadpointPowerW: car(11000)},
		// Night: all from the grid at the import price.
		{SlotStartMs: at(0), SlotLenMin: 15, PriceOre: 200, SpotOre: 100, LoadW: 500, GridW: 11500, LoadpointPowerW: car(11000)},
		// The site still exports 2 kW: all sun, worth its export price.
		{SlotStartMs: at(1), SlotLenMin: 15, PriceOre: 150, SpotOre: 80, LoadW: 1000, PVW: -6000, GridW: -2000, LoadpointPowerW: car(3000)},
		// 1 kW of sun, 2 kW bought.
		{SlotStartMs: at(2), SlotLenMin: 15, PriceOre: 150, SpotOre: 80, LoadW: 1000, PVW: -2000, GridW: 2000, LoadpointPowerW: car(3000)},
		// The site sits at its 3 kW export limit and spills: the car's
		// sun would otherwise be lost.
		{SlotStartMs: at(3), SlotLenMin: 15, PriceOre: 150, SpotOre: 80, LoadW: 1000, PVW: -10000, GridW: -3000, PVSpillW: 2000, LoadpointPowerW: car(4000)},
		// Without the car it would pass the limit by 1 kW: 2 kW of export
		// given up, 1 kW of spill.
		{SlotStartMs: at(4), SlotLenMin: 15, PriceOre: 150, SpotOre: 80, LoadW: 1000, PVW: -7000, GridW: -1000, LoadpointPowerW: car(5000)},
		// Export costs money, so the plan curtails PV: the car's sun is
		// free, not paid for.
		{SlotStartMs: at(5), SlotLenMin: 15, PriceOre: 30, SpotOre: -50, LoadW: 1000, PVW: -8000, GridW: 0, PVLimitW: 5000, PVCurtailActive: true, LoadpointPowerW: car(4000)},
		// Nothing for the car.
		{SlotStartMs: at(6), SlotLenMin: 15, PriceOre: 150, SpotOre: 80, LoadW: 1000, GridW: 1000, LoadpointPowerW: car(0)},
	}}
	var slots []Slot
	for _, a := range plan.Actions {
		slots = append(slots, Slot{StartMs: a.SlotStartMs, LenMin: 15})
	}
	// The export limit on the two slots that meet it.
	slots[4].Limits.MaxExportW, slots[5].Limits.MaxExportW = 3000, 3000
	// Export earns spot + 10 − 5.
	snapshot := PlanSnapshot{Plan: plan, slots: slots, params: Params{ExportBonusOreKwh: 10, ExportFeeOreKwh: 5}}

	got := snapshot.LoadpointPlanSlots("garage", start.Add(time.Minute))
	want := []struct{ w, gridW, costOre float64 }{
		{11000, 11000, 2.75 * 200},
		{3000, 0, 0.75 * 85},
		{3000, 2000, 0.5*150 + 0.25*85},
		{4000, 0, 0},
		{5000, 0, 0.5 * 85},
		{4000, 0, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("%d slots, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.PowerW != w.w || math.Abs(g.GridW-w.gridW) > 1e-9 || math.Abs(g.CostOre-w.costOre) > 1e-9 {
			t.Errorf("slot %d: %+v, want %v W, %v W from the grid, %v öre", i, g, w.w, w.gridW, w.costOre)
		}
		if !g.Start.Equal(time.UnixMilli(at(i))) || g.End.Sub(g.Start) != 15*time.Minute {
			t.Errorf("slot %d runs %v–%v", i, g.Start, g.End)
		}
	}
	if s := snapshot.LoadpointPlanSlots("carport", start); len(s) != 0 {
		t.Fatalf("a charger the plan has no power for got %+v", s)
	}
	snapshot.Outdated = true
	if s := snapshot.LoadpointPlanSlots("garage", start); len(s) != 0 {
		t.Fatalf("an outdated plan gave %d slots", len(s))
	}
}

// A Core reserve plan may run the car at 11 kW for a third of a slot. The
// site's 2 kW of sun covers only 2 kW of that pulse: the rest is bought, and
// the slot's mean flow would hide it.
func TestLoadpointPlanSlotsPriceEachPulseOnItsOwn(t *testing.T) {
	start := time.Now().UTC().Truncate(15 * time.Minute)
	a := Action{
		SlotStartMs: start.UnixMilli(), SlotLenMin: 15, PriceOre: 200, SpotOre: 75,
		LoadW: 1000, PVW: -3000, GridW: -2000 + 11000.0/3,
		LoadpointPowerW: map[string]float64{"easee": 11000.0 / 3}, LoadpointMaxPowerW: map[string]float64{"easee": 11000},
	}
	snapshot := PlanSnapshot{Plan: &Plan{GeneratedAtMs: time.Now().UnixMilli(), Actions: []Action{a}}}
	got := snapshot.LoadpointPlanSlots("easee", start)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	// On for a third: 9 kW bought, 2 kW of sun given up from export.
	wantCost := (9*0.25*200 + 2*0.25*75) / 3
	if math.Abs(got[0].GridW-3000) > 1e-9 || math.Abs(got[0].CostOre-wantCost) > 1e-9 {
		t.Fatalf("%+v, want 3000 W from the grid and %v öre", got[0], wantCost)
	}
	// The plan's own slot cost counts the same pulses.
	without := a
	without.GridW -= a.LoadpointPowerW["easee"]
	without.LoadpointPowerW, without.LoadpointMaxPowerW = nil, nil
	slot := Slot{StartMs: a.SlotStartMs, LenMin: 15, PriceOre: a.PriceOre, SpotOre: a.SpotOre}
	if added := reserveSlotCost(slot, Params{}, a) - reserveSlotCost(slot, Params{}, without); math.Abs(added-got[0].CostOre) > 1e-9 {
		t.Fatalf("the plan's slot cost adds %v öre for the car, the slot says %v", added, got[0].CostOre)
	}
}

// Each planner that plans a car gives slots in its own shape: Core's DP one
// charger in LoadpointW, Core's reserve per charger with an on-power, and
// Energyplan per charger through its worker answer. At night, with the house
// on the grid, every one of them buys the whole charge at the slot's price,
// and the slots hold the energy the windows count.
func TestEveryPlannerGivesTheCarsSlots(t *testing.T) {
	reserveSlots, reserveParams := nearTargetReserveFixture()
	reserve := mustCoreReservePlan(t, reserveSlots, reserveParams)

	// The worker answers with the reserve plan, as the duty round trip does.
	wire := externalResponse{Plan: externalPlan{TotalCostOre: reserve.TotalCostOre}}
	for _, a := range reserve.Actions {
		wire.Plan.Actions = append(wire.Plan.Actions, externalAction{
			SlotStartMs: a.SlotStartMs, ExecutionStartMs: a.ExecutionStartMs, SlotLenMin: a.SlotLenMin,
			BatteryW: a.BatteryW, GridW: a.GridW, SoCPct: a.SoC * 100, CostOre: a.CostOre,
			FlexPowerW: a.LoadpointPowerW, FlexMaxPowerW: a.LoadpointMaxPowerW,
			FlexEnergyWh: map[string]float64{"easee": a.LoadpointSoC * reserveParams.Loadpoint.CapacityWh},
		})
	}
	energyplan := wire.toPlan(reserveSlots, reserveParams)
	if err := ValidatePlan(reserveSlots, reserveParams, &energyplan); err != nil {
		t.Fatal(err)
	}

	dpSlots, dpParams := nightCarFixture()
	dp := Optimize(dpSlots, dpParams)

	for _, c := range []struct {
		name   string
		plan   Plan
		slots  []Slot
		params Params
		legacy string
	}{
		{"core dp", dp, dpSlots, dpParams, "easee"},
		{"core reserve", reserve, reserveSlots, reserveParams, ""},
		{"energyplan", energyplan, reserveSlots, reserveParams, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkNightCharge(t, c.plan, c.slots, c.params, c.legacy)
		})
	}
}

// The compiled Energyplan worker, when the host has one (make
// native-solver-test).
func TestNativePlanGivesTheCarsSlots(t *testing.T) {
	o := nativeWorker(t, 2*time.Second)
	defer o.Close()
	slots, p := nearTargetReserveFixture()
	slots = slots[:12]
	plan, err := o.Optimize(context.Background(), slots, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatal(err)
	}
	checkNightCharge(t, plan, slots, p, "")
}

// nightCarFixture is six night hours at one price, in quarters, and a car
// that needs 18 kWh by the end.
func nightCarFixture() ([]Slot, Params) {
	start := time.Now().UTC().Truncate(15 * time.Minute)
	slots := make([]Slot, 24)
	for i := range slots {
		slots[i] = Slot{StartMs: start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli(), LenMin: 15, PriceOre: 100, SpotOre: 10, LoadW: 500}
	}
	p := Params{
		Mode: ModeSelfConsumption, SoCLevels: 11, ActionLevels: 5,
		CapacityWh: 10000, InitialSoC: 0.5, SoCMin: 0.1, SoCMax: 0.95,
		MaxChargeW: 3000, MaxDischargeW: 3000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
		Loadpoint: &LoadpointSpec{
			ID: "easee", CapacityWh: 60000, Levels: 11, SoCMax: 1, InitialSoC: 0.3, PluggedIn: true,
			TargetSoC: 0.6, TargetSlotIdx: len(slots) - 1, MaxChargeW: 11000, AllowedStepsW: []float64{0, 11000},
			ChargeEfficiency: 0.9, NoBatteryToEV: true,
		},
	}
	return slots, p
}

func checkNightCharge(t *testing.T, plan Plan, slots []Slot, p Params, legacy string) {
	t.Helper()
	plan.GeneratedAtMs = time.Now().UnixMilli()
	snapshot := PlanSnapshot{Plan: &plan, slots: slots, params: p, loadpointID: legacy}
	now := time.UnixMilli(slots[0].StartMs)
	got := snapshot.LoadpointPlanSlots("easee", now)
	_, totalWh := snapshot.LoadpointPlanWindows("easee", now, 0)
	if len(got) == 0 || totalWh <= 0 {
		t.Fatalf("the plan charges nothing: %d slots, %v Wh", len(got), totalWh)
	}
	var wh, costOre float64
	for _, s := range got {
		if math.Abs(s.GridW-s.PowerW) > 1e-6 {
			t.Errorf("slot at %v: %v W, %v W of it from the grid, at night", s.Start, s.PowerW, s.GridW)
		}
		wh += s.PowerW * s.End.Sub(s.Start).Hours()
		costOre += s.CostOre
	}
	if math.Abs(wh-totalWh) > 1e-6 {
		t.Fatalf("the slots hold %v Wh, the windows %v", wh, totalWh)
	}
	if want := totalWh / 1000 * 100; math.Abs(costOre-want) > 1e-6 {
		t.Fatalf("the charge costs %v öre, want %v", costOre, want)
	}
}
