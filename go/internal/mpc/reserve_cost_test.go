package mpc

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestWithoutReserveKeepsTheGoal(t *testing.T) {
	slots := reserveSlots(6, 1000, 0)
	for i := range slots {
		slots[i].SoCFloor = 0.4
	}
	slots[2].SoCTarget = 0.4 // a refill target
	slots[4].SoCTarget = 0.9 // the goal's
	goal := &GoalPlan{Goal: BatteryGoal{SoC: 0.9, ByMs: time.UnixMilli(slots[4].StartMs).Add(30 * time.Minute).UnixMilli()},
		PlannedSoC: 0.9, InHorizon: true}
	out := withoutReserve(slots, goal, nil)
	for i, s := range out {
		want := 0.0
		if i == 4 {
			want = 0.9
		}
		if s.SoCFloor != 0 || s.SoCTarget != want {
			t.Fatalf("slot %d floor %.2f target %.2f, want no floor and target %.2f", i, s.SoCFloor, s.SoCTarget, want)
		}
	}
	if slots[0].SoCFloor != 0.4 {
		t.Fatal("withoutReserve changed its input")
	}
}

// Holding back energy the dear hours would use costs what they would have
// saved, net of the energy left stored; a reserve at the operating floor
// costs nothing.
func TestTheReserveCostsWhatItHoldsBackFromTheDearHours(t *testing.T) {
	slots := reserveSlots(8, 1000, 0)
	for i := range slots {
		slots[i].PriceOre = 300
	}
	p := reserveParams(ModeSelfConsumption)
	p.TerminalSoCPrice = 100
	held := append([]Slot(nil), slots...)
	for i := range held {
		held[i].SoCFloor = 0.6
	}
	horizon, perDay, err := reserveCostOre(context.Background(), held, slots, p)
	if err != nil {
		t.Fatal(err)
	}
	// The reserve holds 5 kWh above the 0.1 floor back: about 4.75 kWh at
	// the house at 300 öre, less those 5 kWh's 500 öre terminal value,
	// about 925 öre, within the DP's grid.
	if horizon < 850 || horizon > 1050 || math.Abs(perDay-horizon*3) > 1e-9 {
		t.Fatalf("reserve costs %.0f öre over 8 h, %.0f per day", horizon, perDay)
	}
	for i := range held {
		held[i].SoCFloor = p.SoCMin
	}
	if horizon, _, err := reserveCostOre(context.Background(), held, slots, p); err != nil || math.Abs(horizon) > 1e-6 {
		t.Fatalf("a reserve at the floor costs %.3f öre (%v)", horizon, err)
	}
}

// A published plan with a reserve gains its cost once it is priced, and
// keeps its actions.
func TestReplanPricesTheReserve(t *testing.T) {
	svc := plannerTestService(t)
	start := time.Now().UTC().Truncate(time.Hour)
	svc.now = func() time.Time { return start.Add(5 * time.Minute) }
	svc.SetBackupReserve(BackupReserve{Kind: BackupReservePercent, Value: 50})
	plan := svc.Replan(context.Background())
	svc.reserveCostWG.Wait()
	latest := svc.Latest()
	if plan == nil || latest == nil || latest.Reserve == nil || latest.Reserve.CostPerDayOre == nil || latest.Reserve.CostOre == nil {
		t.Fatalf("no reserve cost: %+v", latest)
	}
	if latest.DecisionID != plan.DecisionID || len(latest.Actions) != len(plan.Actions) {
		t.Fatal("pricing the reserve changed the plan")
	}
	for i := range plan.Actions {
		if latest.Actions[i].BatteryW != plan.Actions[i].BatteryW {
			t.Fatalf("slot %d: %.0f W, was %.0f W", i, latest.Actions[i].BatteryW, plan.Actions[i].BatteryW)
		}
	}
	if *latest.Reserve.CostOre < -1e-6 {
		t.Fatalf("the reserve saves %.1f öre", -*latest.Reserve.CostOre)
	}
}

// When Core DP cannot satisfy a tight import limit and falls back to an
// invalid idle trajectory, reserveCostOre must reject it instead of publishing
// a bogus reserve cost.
func TestReserveCostRejectsInvalidCoreDPPlan(t *testing.T) {
	slots := reserveSlots(4, 8000, 0)
	for i := range slots {
		slots[i].Limits.MaxImportW = 1000
	}
	p := reserveParams(ModeArbitrage)
	p.InitialSoC = p.SoCMin
	held := append([]Slot(nil), slots...)
	for i := range held {
		held[i].SoCFloor = 0.5
	}
	if _, _, err := reserveCostOre(context.Background(), held, slots, p); err == nil {
		t.Fatal("expected reserveCostOre to reject infeasible Core DP idle fallback")
	}
}
