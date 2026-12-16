package mpc

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestBatteryGoalValidates(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ok := BatteryGoal{SoC: 0.8, ByMs: now.Add(6 * time.Hour).UnixMilli()}
	if err := ok.Validate(now); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []BatteryGoal{
		{SoC: 0, ByMs: ok.ByMs}, {SoC: 1.2, ByMs: ok.ByMs}, {SoC: math.NaN(), ByMs: ok.ByMs},
		{SoC: 0.8, ByMs: now.UnixMilli()}, {SoC: 0.8, ByMs: now.Add(-time.Hour).UnixMilli()},
		{SoC: 0.8, ByMs: now.Add(7*24*time.Hour + time.Minute).UnixMilli()},
	} {
		if bad.Validate(now) == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
}

// The goal is the target of the slot it is due in, at most the band's top,
// and the higher of it and a refill target holds. A goal past the horizon
// waits for its time to come into the plan.
func TestABatteryGoalTargetsTheSlotItIsDueIn(t *testing.T) {
	slots := reserveSlots(8, 1000, 0)
	p := reserveParams(ModePassiveArbitrage)
	by := time.UnixMilli(slots[4].StartMs).Add(30 * time.Minute)
	set := append([]Slot(nil), slots...)
	set[4].SoCTarget = 0.5
	plan := applyBatteryGoal([][]Slot{set}, slots, p, BatteryGoal{SoC: 1, ByMs: by.UnixMilli()})
	if !plan.InHorizon || plan.PlannedSoC != p.SoCMax {
		t.Fatalf("%+v", plan)
	}
	for i, s := range set {
		want := 0.0
		if i == 4 {
			want = p.SoCMax
		}
		if s.SoCTarget != want {
			t.Fatalf("slot %d target %.2f, want %.2f", i, s.SoCTarget, want)
		}
	}
	set = append([]Slot(nil), slots...)
	later := time.UnixMilli(slots[7].StartMs).Add(5 * time.Hour)
	plan = applyBatteryGoal([][]Slot{set}, slots, p, BatteryGoal{SoC: 0.8, ByMs: later.UnixMilli()})
	if plan.InHorizon {
		t.Fatalf("a goal past the horizon planned: %+v", plan)
	}
	for i, s := range set {
		if s.SoCTarget != 0 {
			t.Fatalf("slot %d target %.2f for a goal past the horizon", i, s.SoCTarget)
		}
	}
}

func TestABatteryGoalEndsWhenItIsDue(t *testing.T) {
	svc := &Service{}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	svc.SetBatteryGoal(&BatteryGoal{SoC: 0.8, ByMs: now.Add(time.Hour).UnixMilli()})
	if svc.BatteryGoal(now) == nil {
		t.Fatal("goal missing before it is due")
	}
	if svc.BatteryGoal(now.Add(time.Hour)) != nil {
		t.Fatal("goal kept once due")
	}
	svc.SetBatteryGoal(&BatteryGoal{SoC: 0.6, ByMs: now.Add(2 * time.Hour).UnixMilli()})
	if g := svc.BatteryGoal(now); g == nil || g.SoC != 0.6 {
		t.Fatalf("a new goal did not replace the old: %+v", g)
	}
	svc.SetBatteryGoal(nil)
	if svc.BatteryGoal(now) != nil {
		t.Fatal("goal kept after clearing")
	}
}

// A replan charges for the goal and publishes what it does for it,
// including a shortfall the batteries cannot close in time.
func TestReplanPlansForTheBatteryGoal(t *testing.T) {
	svc := plannerTestService(t)
	start := time.Now().UTC().Truncate(time.Hour)
	svc.now = func() time.Time { return start.Add(5 * time.Minute) }
	by := start.Add(3 * time.Hour)
	svc.SetBatteryGoal(&BatteryGoal{SoC: 0.8, ByMs: by.UnixMilli()})
	plan := svc.Replan(context.Background())
	if plan == nil || plan.Goal == nil || !plan.Goal.InHorizon {
		t.Fatalf("plan %+v", plan)
	}
	// Slot 2 ends at the goal's time; 2 kW for about three hours reaches it.
	if soc := plan.Actions[2].SoC; soc < 0.8-0.06 {
		t.Fatalf("slot 2 ends at %.3f under the 0.8 goal (short %.0f Wh)", soc, plan.Goal.ShortWh)
	}
	svc.SetBatteryGoal(&BatteryGoal{SoC: 1, ByMs: start.Add(time.Hour).UnixMilli()})
	plan = svc.Replan(context.Background())
	if plan.Goal == nil || plan.Goal.PlannedSoC != 0.95 || plan.Goal.ShortWh < 1000 {
		t.Fatalf("a goal out of reach in 55 minutes: %+v", plan.Goal)
	}
}

// An unreachable battery goal must not report a backup-reserve refill shortfall
// when the reserve's own refill target is met (or absent in self-consumption).
func TestBatteryGoalShortfallDoesNotLeakIntoReserveRefill(t *testing.T) {
	slots := reserveSlots(14, 500, 0)
	for i := range slots {
		slots[i].SoCFloor = 0.30
	}
	// Reserve refill due at slot 12 (30% floor); unreachable 95% goal at slot 1.
	slots[1].SoCTarget = 0.95
	slots[12].SoCTarget = 0.30
	actions := make([]Action, len(slots))
	for i := range actions {
		actions[i].SoC = 0.40 // well above 30% reserve floor, far below 95% goal
	}
	plan := Plan{Actions: actions}
	r := ReservePlan{
		Reserve:    BackupReserve{Kind: BackupReservePercent, Value: 30},
		FloorSoC:   0.30,
		RefillByMs: time.UnixMilli(slots[12].StartMs).Add(time.Hour).UnixMilli(),
	}
	if short := reserveRefillShortWh(slots, plan, r, ModeArbitrage, 10000); short != 0 {
		t.Fatalf("arbitrage reserve refill short %.1f Wh, want 0", short)
	}
	// Self-consumption has no refill target even if the slot ends below the floor.
	actions[12].SoC = 0.20
	if short := reserveRefillShortWh(slots, plan, r, ModeSelfConsumption, 10000); short != 0 {
		t.Fatalf("self-consumption reserve refill short %.1f Wh, want 0", short)
	}
	// In arbitrage, ending slot 12 at 20% under the 30% floor reports 1000 Wh short.
	if short := reserveRefillShortWh(slots, plan, r, ModeArbitrage, 10000); math.Abs(short-1000) > 1e-6 {
		t.Fatalf("arbitrage reserve refill short %.1f Wh, want 1000", short)
	}
}

func TestReplanDoesNotCountChargeAfterGoal(t *testing.T) {
	svc := plannerTestService(t)
	start := time.Now().UTC().Truncate(time.Hour)
	svc.now = func() time.Time { return start.Add(time.Minute) }
	by := start.Add(5*time.Minute + 30*time.Second)
	svc.SetBatteryGoal(&BatteryGoal{SoC: 0.95, ByMs: by.UnixMilli()})
	plan := svc.Replan(context.Background())
	if plan == nil || plan.Goal == nil || !plan.Goal.InHorizon || len(plan.Actions) < 2 {
		t.Fatalf("missing goal plan: %+v", plan)
	}
	first, next := plan.Actions[0], plan.Actions[1]
	if first.SlotLenMin != 5 || next.SlotStartMs != start.Add(5*time.Minute).UnixMilli() || next.SlotLenMin != 55 {
		t.Fatalf("deadline not split: %+v %+v", first, next)
	}
	if plan.Goal.ShortWh < 1000 {
		t.Fatalf("credited late energy: %+v", plan.Goal)
	}
}
