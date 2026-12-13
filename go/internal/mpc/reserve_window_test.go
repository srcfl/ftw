package mpc

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestReserveWindowValidates(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	soon := now.Add(6 * time.Hour).UnixMilli()
	later := now.Add(12 * time.Hour).UnixMilli()
	ok := []ReserveWindow{
		{ID: "storm", SoC: 0.95, FromMs: soon, UntilMs: later},
		{ID: "w1", SoC: 1, FromMs: soon},
		{ID: "", SoC: 0.4, FromMs: now.Add(-time.Hour).UnixMilli(), UntilMs: later},
	}
	for _, w := range ok {
		if err := w.Validate(now); err != nil {
			t.Fatalf("%+v: %v", w, err)
		}
	}
	bad := []ReserveWindow{
		{ID: "storm", SoC: 0, FromMs: soon, UntilMs: later},
		{ID: "storm", SoC: 1.2, FromMs: soon},
		{ID: "storm", SoC: math.NaN(), FromMs: soon},
		{ID: "has space", SoC: 0.4, FromMs: soon},
		{ID: "storm", SoC: 0.4, FromMs: now.UnixMilli()},
		{ID: "storm", SoC: 0.4, FromMs: now.Add(-time.Hour).UnixMilli()},
		{ID: "storm", SoC: 0.4, FromMs: later, UntilMs: soon},
		{ID: "storm", SoC: 0.4, FromMs: soon, UntilMs: soon},
		{ID: "storm", SoC: 0.4, FromMs: soon, UntilMs: now.Add(15 * 24 * time.Hour).UnixMilli()},
		{ID: "storm", SoC: 0.4, FromMs: now.Add(15 * 24 * time.Hour).UnixMilli()},
	}
	for _, w := range bad {
		if w.Validate(now) == nil {
			t.Fatalf("%+v accepted", w)
		}
	}
}

// No window and no goal leaves the timeline alone, which is what the Core DP
// golden cases rely on.
func TestNoWindowLeavesTheTimelineAlone(t *testing.T) {
	slots := reserveSlots(4, 1000, 0)
	got := splitForBatteryNeeds(append([]Slot(nil), slots...), nil, nil, time.Now().UnixMilli())
	if len(got) != len(slots) {
		t.Fatalf("length %d", len(got))
	}
	for i := range slots {
		if got[i].StartMs != slots[i].StartMs || got[i].LenMin != slots[i].LenMin || got[i].SoCFloor != 0 || got[i].SoCTarget != 0 {
			t.Fatalf("slot %d changed: %+v", i, got[i])
		}
	}
	if plans := applyReserveWindows([][]Slot{got}, got, reserveParams(ModePassiveArbitrage), nil); len(plans) != 0 {
		t.Fatalf("plans %+v", plans)
	}
}

// "Tomorrow at 13:00, at least 95 %" is a point window: a target on the slot
// that ends then, and no floor afterwards. Above the operating top it is
// planned at the top.
func TestAPointWindowIsABatteryGoal(t *testing.T) {
	slots := reserveSlots(6, 1000, 0)
	p := reserveParams(ModePassiveArbitrage)
	by := time.UnixMilli(slots[2].StartMs)
	set := append([]Slot(nil), slots...)
	plan := applyOneReserveWindow([][]Slot{set}, slots, p, ReserveWindow{ID: "by", SoC: 1, FromMs: by.UnixMilli()})
	if !plan.InHorizon || plan.PlannedSoC != p.SoCMax {
		t.Fatalf("%+v", plan)
	}
	for i, s := range set {
		want := 0.0
		if i == 1 {
			want = p.SoCMax
		}
		if s.SoCTarget != want || s.SoCFloor != 0 {
			t.Fatalf("slot %d target %.2f floor %.2f", i, s.SoCTarget, s.SoCFloor)
		}
	}
	later := time.UnixMilli(slots[5].StartMs).Add(48 * time.Hour)
	set = append([]Slot(nil), slots...)
	plan = applyOneReserveWindow([][]Slot{set}, slots, p, ReserveWindow{ID: "later", SoC: 0.9, FromMs: later.UnixMilli()})
	if plan.InHorizon {
		t.Fatalf("a window past the horizon was planned: %+v", plan)
	}
	for i, s := range set {
		if s.SoCTarget != 0 || s.SoCFloor != 0 {
			t.Fatalf("slot %d touched for a window past the horizon", i)
		}
	}
}

// "Tomorrow 13:00–18:00, at least 95 %" reaches the level by 13:00 and holds
// it until 18:00. Slots outside the hold are not floored.
func TestAHoldWindowFloorsOnlyInsideIt(t *testing.T) {
	slots := reserveSlots(8, 1000, 0)
	p := reserveParams(ModePassiveArbitrage)
	from := time.UnixMilli(slots[2].StartMs)
	until := time.UnixMilli(slots[6].StartMs)
	set := append([]Slot(nil), slots...)
	plan := applyOneReserveWindow([][]Slot{set}, slots, p, ReserveWindow{ID: "storm", SoC: 0.9, FromMs: from.UnixMilli(), UntilMs: until.UnixMilli()})
	if !plan.InHorizon || plan.PlannedSoC != 0.9 {
		t.Fatalf("%+v", plan)
	}
	for i, s := range set {
		wantFloor, wantTarget := 0.0, 0.0
		if i == 1 {
			wantTarget = 0.9 // arrive by the start
		}
		if i >= 2 && i < 6 {
			wantFloor, wantTarget = 0.9, 0.9
		}
		if math.Abs(s.SoCFloor-wantFloor) > 1e-12 || math.Abs(s.SoCTarget-wantTarget) > 1e-12 {
			t.Fatalf("slot %d floor %.2f target %.2f, want floor %.2f target %.2f", i, s.SoCFloor, s.SoCTarget, wantFloor, wantTarget)
		}
	}
}

// "Next week, at least 40 %" is a hold. Two overlapping holds take the higher
// floor. A cut inside an hour splits that hour so the floor starts on time.
func TestOverlappingHoldsTakeTheHigherFloor(t *testing.T) {
	slots := reserveSlots(4, 1000, 0)
	p := reserveParams(ModePassiveArbitrage)
	from := time.UnixMilli(slots[1].StartMs).Add(30 * time.Minute)
	until := time.UnixMilli(slots[3].StartMs)
	cut := splitForBatteryNeeds(append([]Slot(nil), slots...), nil, []ReserveWindow{
		{ID: "week", SoC: 0.4, FromMs: from.UnixMilli(), UntilMs: until.UnixMilli()},
	}, time.UnixMilli(slots[0].StartMs).Add(-time.Minute).UnixMilli())
	if len(cut) != len(slots)+1 || cut[1].LenMin != 30 || cut[2].LenMin != 30 {
		t.Fatalf("split = %+v", cut)
	}
	low := ReserveWindow{ID: "week", SoC: 0.4, FromMs: from.UnixMilli(), UntilMs: until.UnixMilli()}
	high := ReserveWindow{ID: "storm", SoC: 0.7, FromMs: slots[2].StartMs, UntilMs: until.UnixMilli()}
	set := append([]Slot(nil), cut...)
	plans := applyReserveWindows([][]Slot{set}, cut, p, []ReserveWindow{low, high})
	if len(plans) != 2 {
		t.Fatalf("%+v", plans)
	}
	// The second half of the split hour is the 40 % hold. The next full hour
	// is both, so 70 %.
	if set[2].SoCFloor != 0.4 || set[3].SoCFloor != 0.7 {
		t.Fatalf("floors %.2f %.2f", set[2].SoCFloor, set[3].SoCFloor)
	}
}

func TestReserveWindowFloorIsTheHoldNowAndZeroOffGrid(t *testing.T) {
	svc := &Service{}
	svc.Defaults.SoCMax = 0.95
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	svc.SetReserveWindows([]ReserveWindow{
		{ID: "point", SoC: 0.99, FromMs: now.Add(time.Hour).UnixMilli()},
		{ID: "week", SoC: 0.4, FromMs: now.Add(-time.Hour).UnixMilli(), UntilMs: now.Add(24 * time.Hour).UnixMilli()},
		{ID: "full", SoC: 1, FromMs: now.Add(-time.Minute).UnixMilli(), UntilMs: now.Add(2 * time.Hour).UnixMilli()},
		{ID: "past", SoC: 0.8, FromMs: now.Add(-2 * time.Hour).UnixMilli(), UntilMs: now.Add(-time.Minute).UnixMilli()},
	})
	if got := svc.ReserveWindows(now); len(got) != 3 {
		t.Fatalf("live %+v", got)
	}
	// The point goal does not hold. The full request is planned at the top.
	if floor := svc.ReserveWindowFloorSoC(now); math.Abs(floor-0.95) > 1e-12 {
		t.Fatalf("floor %.3f", floor)
	}
	svc.SetSiteOffGrid(true)
	if svc.ReserveWindowFloorSoC(now) != 0 {
		t.Fatal("off grid the floor is still enforced")
	}
	svc.SetSiteOffGrid(false)
	if svc.ReserveWindowFloorSoC(now.Add(3*time.Hour)) != 0.4 {
		t.Fatalf("after the full window, floor %.3f", svc.ReserveWindowFloorSoC(now.Add(3*time.Hour)))
	}
}

// The three asks, planned by Core DP. A point charges by its time and may
// fall after it. A hold is reached by its start and not discharged below
// during it. A window past the horizon changes nothing yet.
func TestCoreDPPlansTheThreeReserveWindows(t *testing.T) {
	p := reserveParams(ModePassiveArbitrage)
	p.InitialSoC = 0.3
	p.TerminalSoCPrice = 1

	// Point: at least 60 % by the start of slot 2. One cheap hour is enough.
	slots := reserveSlots(6, 500, 0)
	slots[0].PriceOre, slots[1].PriceOre = 10, 400
	point := ReserveWindow{ID: "tomorrow", SoC: 0.6, FromMs: slots[2].StartMs}
	set := splitForBatteryNeeds(append([]Slot(nil), slots...), nil, []ReserveWindow{point}, time.UnixMilli(slots[0].StartMs).Add(-time.Minute).UnixMilli())
	applyReserveWindows([][]Slot{set}, set, p, []ReserveWindow{point})
	plan := Optimize(set, p)
	if plan.Actions[1].SoC < 0.55 {
		t.Fatalf("point window ends the arrival slot at %.3f", plan.Actions[1].SoC)
	}
	if plan.Actions[0].BatteryW <= plan.Actions[1].BatteryW {
		t.Fatalf("charged %.0f W in the cheap hour and %.0f W in the dear one", plan.Actions[0].BatteryW, plan.Actions[1].BatteryW)
	}

	// Hold: 13:00–18:00 on this timeline is slots 2, 3 and 4. Arrive by
	// slot 2 and do not go under 60 % until slot 5.
	hold := ReserveWindow{ID: "outage", SoC: 0.6, FromMs: slots[2].StartMs, UntilMs: slots[5].StartMs}
	set = splitForBatteryNeeds(append([]Slot(nil), slots...), nil, []ReserveWindow{hold}, time.UnixMilli(slots[0].StartMs).Add(-time.Minute).UnixMilli())
	for i := range set {
		set[i].PriceOre = 300
	}
	set[5].PriceOre = 900
	applyReserveWindows([][]Slot{set}, set, p, []ReserveWindow{hold})
	plan = Optimize(set, p)
	holdsFloors(t, set, p, plan)
	if plan.Actions[1].SoC < 0.55 {
		t.Fatalf("hold starts from %.3f", plan.Actions[1].SoC)
	}
	for _, i := range []int{2, 3, 4} {
		if plan.Actions[i].SoC < 0.55 {
			t.Fatalf("slot %d at %.3f during the hold", i, plan.Actions[i].SoC)
		}
	}
	if plan.Actions[5].SoC > plan.Actions[4].SoC-0.05 {
		t.Fatalf("after the hold the battery stayed at %.3f (during %.3f)", plan.Actions[5].SoC, plan.Actions[4].SoC)
	}

	// Next week: stored, not applied to these slots.
	week := ReserveWindow{ID: "week", SoC: 0.9, FromMs: time.UnixMilli(slots[0].StartMs).Add(10 * 24 * time.Hour).UnixMilli(),
		UntilMs: time.UnixMilli(slots[0].StartMs).Add(12 * 24 * time.Hour).UnixMilli()}
	bare := append([]Slot(nil), slots...)
	weekPlan := applyOneReserveWindow([][]Slot{bare}, slots, p, week)
	if weekPlan.InHorizon {
		t.Fatal("next week is inside a six-hour plan")
	}
	for i, s := range bare {
		if s.SoCFloor != 0 || s.SoCTarget != 0 {
			t.Fatalf("slot %d touched for next week", i)
		}
	}
}

// A window the battery cannot reach keeps the target and reports how far
// short the plan is.
func TestAnUnreachableWindowReportsTheShortfall(t *testing.T) {
	slots := reserveSlots(2, 500, 0)
	p := reserveParams(ModePassiveArbitrage)
	p.InitialSoC = 0.2
	p.MaxChargeW = 2000
	w := ReserveWindow{ID: "full", SoC: 1, FromMs: time.UnixMilli(slots[0].StartMs).Add(30 * time.Minute).UnixMilli()}
	set := append([]Slot(nil), slots...)
	plan := applyOneReserveWindow([][]Slot{set}, slots, p, w)
	if plan.PlannedSoC != p.SoCMax {
		t.Fatalf("planned %.2f", plan.PlannedSoC)
	}
	solved := Optimize(set, p)
	short := windowShortWh(set, solved, plan, p)
	if short < 1000 {
		t.Fatalf("short %.0f Wh, plan %+v", short, plan)
	}
}

func TestReplanPlansAPointWindowLikeABatteryGoal(t *testing.T) {
	svc := shadowTestService(t)
	start := time.Now().UTC().Truncate(time.Hour)
	svc.now = func() time.Time { return start.Add(5 * time.Minute) }
	by := start.Add(3 * time.Hour)
	svc.SetReserveWindows([]ReserveWindow{{ID: "tomorrow", SoC: 0.8, FromMs: by.UnixMilli()}})
	plan := svc.Replan(context.Background())
	if plan == nil || len(plan.Windows) != 1 || !plan.Windows[0].InHorizon {
		t.Fatalf("%+v", plan)
	}
	if soc := plan.Actions[2].SoC; soc < 0.8-0.06 {
		t.Fatalf("slot 2 ends at %.3f under the 0.8 window (short %.0f Wh)", soc, plan.Windows[0].ShortWh)
	}
	svc.SetReserveWindows([]ReserveWindow{{ID: "full", SoC: 1, FromMs: start.Add(time.Hour).UnixMilli()}})
	plan = svc.Replan(context.Background())
	if len(plan.Windows) != 1 || plan.Windows[0].PlannedSoC != 0.95 || plan.Windows[0].ShortWh < 1000 {
		t.Fatalf("a window out of reach: %+v", plan.Windows)
	}
}

func TestReplanHoldsAWindowAndReleasesItOffGrid(t *testing.T) {
	svc := shadowTestService(t)
	start := time.Now().UTC().Truncate(time.Hour)
	svc.now = func() time.Time { return start.Add(5 * time.Minute) }
	w := ReserveWindow{ID: "outage", SoC: 0.8, FromMs: start.Add(2 * time.Hour).UnixMilli(), UntilMs: start.Add(3 * time.Hour).UnixMilli()}
	svc.SetReserveWindows([]ReserveWindow{w})
	plan := svc.Replan(context.Background())
	if plan == nil || len(plan.Windows) != 1 || plan.Windows[0].Released || plan.Actions[1].SoC < 0.8-0.08 {
		t.Fatalf("on grid: %+v actions %+v", plan.Windows, plan.Actions)
	}
	svc.SetSiteOffGrid(true)
	plan = svc.Replan(context.Background())
	if len(plan.Windows) != 1 || !plan.Windows[0].Released || plan.Windows[0].ShortWh != 0 {
		t.Fatalf("off grid: %+v", plan.Windows)
	}
	if plan.Actions[1].SoC > 0.7 {
		t.Fatalf("off grid the plan still charged to %.3f", plan.Actions[1].SoC)
	}
}

func TestAWindowSurvivesStrippingTheBackupReserve(t *testing.T) {
	slots := reserveSlots(6, 1000, 0)
	for i := range slots {
		slots[i].SoCFloor = 0.5
	}
	w := WindowPlan{Window: ReserveWindow{ID: "week", SoC: 0.4, FromMs: slots[2].StartMs, UntilMs: slots[4].StartMs},
		PlannedSoC: 0.4, InHorizon: true}
	out := withoutReserve(slots, nil, []WindowPlan{w})
	if out[1].SoCTarget != 0.4 || out[2].SoCFloor != 0.4 || out[3].SoCFloor != 0.4 || out[4].SoCFloor != 0 {
		t.Fatalf("stripped %+v", out)
	}
	if slots[0].SoCFloor != 0.5 {
		t.Fatal("withoutReserve changed its input")
	}
}
