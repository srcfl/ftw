package mpc

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// floorPlanJSON drops the generation time so two solves of the same inputs
// compare byte for byte.
func floorPlanJSON(t *testing.T, plan Plan) string {
	t.Helper()
	plan.GeneratedAtMs = 0
	b, err := json.Marshal(plan.Actions)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "|" + fmtCost(plan.TotalCostOre)
}

func fmtCost(v float64) string { b, _ := json.Marshal(v); return string(b) }

// A floor that is unset, zero or at the operating band's own minimum leaves
// every plan exactly as before, in each mode.
func TestSoCFloorUnsetLeavesPlanUnchanged(t *testing.T) {
	prices := []float64{40, 20, 150, 300, 80, 10, 250, 60}
	for _, mode := range []Mode{ModeSelfConsumption, ModeCheapCharge, ModePassiveArbitrage, ModeArbitrage} {
		p := baseParams(mode)
		want := floorPlanJSON(t, Optimize(flatLoadSlots(prices), p))
		for _, floor := range []float64{0, p.SoCMin, p.SoCMin / 2, math.NaN()} {
			slots := flatLoadSlots(prices)
			for i := range slots {
				slots[i].SoCFloor = floor
			}
			if got := floorPlanJSON(t, Optimize(slots, p)); got != want {
				t.Fatalf("%s: floor %v changed the plan\n got %s\nwant %s", mode, floor, got, want)
			}
		}
	}
}

// The plan never discharges below a stated floor, even where the price
// would pay for it.
func TestSoCFloorHoldsAgainstExpensiveHours(t *testing.T) {
	slots := flatLoadSlots([]float64{100, 400, 400, 400})
	for i := range slots {
		slots[i].SoCFloor = 0.6
	}
	p := baseParams(ModeSelfConsumption)
	p.InitialSoC = 0.8
	plan := Optimize(slots, p)
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatalf("plan rejected: %v", err)
	}
	for i, a := range plan.Actions {
		if a.SoC < 0.6-1e-6 {
			t.Fatalf("slot %d ends at SoC %.4f below the 0.6 floor", i, a.SoC)
		}
	}
	unfloored := Optimize(flatLoadSlots([]float64{100, 400, 400, 400}), p)
	if planMinSoC(unfloored) >= 0.6 {
		t.Fatalf("test needs a plan that would discharge below 0.6 without the floor, min %.3f", planMinSoC(unfloored))
	}
}

// A floor later in the horizon is met by charging ahead of it, at the
// cheapest hours that still reach it, instead of only at the floor slot.
func TestSoCFloorGoalChargesAheadOfDeadline(t *testing.T) {
	prices := []float64{30, 10, 200, 300, 300}
	slots := flatLoadSlots(prices)
	slots[3].SoCFloor = 0.9 // "at least 90 % at the end of hour 3"
	p := baseParams(ModeCheapCharge)
	p.InitialSoC = 0.3
	plan := Optimize(slots, p)
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatalf("plan rejected: %v", err)
	}
	if got := plan.Actions[3].SoC; got < 0.9-0.03 {
		t.Fatalf("SoC at the floor slot %.4f, want about 0.9 or more", got)
	}
	if plan.Actions[1].BatteryW <= 0 {
		t.Fatalf("cheapest hour before the floor should charge, got %.0f W", plan.Actions[1].BatteryW)
	}
	// After the floor slot the plan may use the energy again.
	if plan.Actions[4].BatteryW >= 0 {
		t.Fatalf("the hour after the floor should discharge, got %.0f W", plan.Actions[4].BatteryW)
	}
}

// A floor the battery cannot reach in time stays a shortfall: the plan is
// still valid and charges as hard as it can.
func TestSoCFloorUnreachableKeepsAValidPlan(t *testing.T) {
	slots := flatLoadSlots([]float64{100, 100})
	slots[1].SoCFloor = 0.95
	p := baseParams(ModeCheapCharge)
	p.InitialSoC = 0.1
	p.MaxChargeW = 1000
	plan := Optimize(slots, p)
	if len(plan.Actions) != 2 {
		t.Fatalf("want a two-slot plan, got %d actions", len(plan.Actions))
	}
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatalf("plan rejected: %v", err)
	}
	for i, a := range plan.Actions {
		if a.BatteryW < 1000-60 {
			t.Fatalf("slot %d charges %.0f W, want close to the 1000 W limit", i, a.BatteryW)
		}
	}
	if plan.Actions[1].SoC >= 0.95 {
		t.Fatalf("test needs an unreachable floor, plan reached %.3f", plan.Actions[1].SoC)
	}
}

// The validator holds every planner's output to the floor: discharging
// below it is refused, holding below it is a shortfall and passes.
func TestValidatePlanRejectsDischargeBelowSoCFloor(t *testing.T) {
	slots := flatLoadSlots([]float64{100})
	slots[0].SoCFloor = 0.5
	p := baseParams(ModeSelfConsumption)
	p.InitialSoC = 0.55
	discharge := Plan{Actions: []Action{{SlotStartMs: slots[0].StartMs, SlotLenMin: 60,
		BatteryW: -1000, GridW: 0, SoC: 0.55 - 1000/0.95/p.CapacityWh}}}
	if err := ValidatePlan(slots, p, &discharge); err == nil || !strings.Contains(err.Error(), "below its floor") {
		t.Fatalf("a discharge to below the floor: got %v, want the floor error", err)
	}
	p.InitialSoC = 0.4
	hold := Plan{TotalCostOre: 100, Actions: []Action{{SlotStartMs: slots[0].StartMs, SlotLenMin: 60,
		BatteryW: 0, GridW: 1000, SoC: 0.4, CostOre: 100}}}
	if err := ValidatePlan(slots, p, &hold); err != nil {
		t.Fatalf("holding below the floor was refused: %v", err)
	}
}

// Above the operating band's top a floor means "full": soc_max, never more.
func TestSlotSoCFloorStaysInsideBand(t *testing.T) {
	p := baseParams(ModeCheapCharge)
	if got := slotSoCFloor(Slot{SoCFloor: 1}, p); got != p.SoCMax {
		t.Fatalf("floor 1.0 → %.3f, want soc_max %.3f", got, p.SoCMax)
	}
	if got := slotSoCFloor(Slot{SoCFloor: math.Inf(1)}, p); got != p.SoCMin {
		t.Fatalf("non-finite floor → %.3f, want soc_min", got)
	}
}
