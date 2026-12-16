package mpc

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestSocBandValidatesAndRefusesACross(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	soon := now.Add(6 * time.Hour).UnixMilli()
	later := now.Add(12 * time.Hour).UnixMilli()
	ok := []SocBand{
		{ID: "storm", MinSoC: 0.95, FromMs: soon, UntilMs: later},
		{ID: "target", MinSoC: 0.6, MaxSoC: 0.6, FromMs: soon, UntilMs: later},
		{ID: "cap", MaxSoC: 0.7, FromMs: soon},
		{ID: "", MinSoC: 0.4, FromMs: now.Add(-time.Hour).UnixMilli(), UntilMs: later},
	}
	for _, b := range ok {
		if err := b.Validate(now); err != nil {
			t.Fatalf("%+v: %v", b, err)
		}
	}
	bad := []SocBand{
		{ID: "x", FromMs: soon},
		{ID: "x", MinSoC: 0.7, MaxSoC: 0.4, FromMs: soon},
		{ID: "x", MinSoC: 1.2, FromMs: soon},
		{ID: "has space", MinSoC: 0.4, FromMs: soon},
		{ID: "x", MinSoC: 0.4, FromMs: now.UnixMilli()},
		{ID: "x", MinSoC: 0.4, FromMs: later, UntilMs: soon},
		{ID: "x", MinSoC: 0.4, UntilMs: now.Add(15 * 24 * time.Hour).UnixMilli(), FromMs: soon},
	}
	for _, b := range bad {
		if b.Validate(now) == nil {
			t.Fatalf("%+v accepted", b)
		}
	}
	hold := SocBand{ID: "storm", MaxSoC: 0.6, FromMs: soon, UntilMs: later}
	over := SocBand{ID: "week", MinSoC: 0.7, FromMs: soon, UntilMs: later}
	if err := BandsConflict([]SocBand{hold, over}); err == nil {
		t.Fatal("overlapping min above max was accepted")
	}
	apart := SocBand{ID: "later", MinSoC: 0.9, FromMs: later, UntilMs: now.Add(20 * time.Hour).UnixMilli()}
	if err := BandsConflict([]SocBand{hold, apart}); err != nil {
		t.Fatal(err)
	}
}

func TestNoBandLeavesTheTimelineAlone(t *testing.T) {
	slots := reserveSlots(4, 1000, 0)
	got := splitForSocBands(append([]Slot(nil), slots...), nil, time.Now().UnixMilli())
	if len(got) != len(slots) {
		t.Fatalf("length %d", len(got))
	}
	for i := range slots {
		if got[i].SoCFloor != 0 || got[i].SoCTarget != 0 || got[i].SoCCeiling != 0 || got[i].SoCCap != 0 {
			t.Fatalf("slot %d changed", i)
		}
	}
}

// A minimum point is the battery goal: a target on the arrival slot, no
// floor afterwards, and a level above the top planned at the top.
func TestAMinimumPointIsABatteryGoal(t *testing.T) {
	slots := reserveSlots(6, 1000, 0)
	p := reserveParams(ModePassiveArbitrage)
	by := time.UnixMilli(slots[2].StartMs)
	set := append([]Slot(nil), slots...)
	plan := applyOneSocBand([][]Slot{set}, slots, p, SocBand{ID: "by", MinSoC: 1, FromMs: by.UnixMilli()})
	if !plan.InHorizon || plan.PlannedMin != p.SoCMax || plan.PlannedMax != 0 {
		t.Fatalf("%+v", plan)
	}
	for i, s := range set {
		want := 0.0
		if i == 1 {
			want = p.SoCMax
		}
		if s.SoCTarget != want || s.SoCFloor != 0 || s.SoCCeiling != 0 {
			t.Fatalf("slot %d target %.2f floor %.2f ceiling %.2f", i, s.SoCTarget, s.SoCFloor, s.SoCCeiling)
		}
	}
}

// A hold minimum floors only the slots inside it, and targets the arrival.
func TestAHoldMinimumFloorsOnlyInsideIt(t *testing.T) {
	slots := reserveSlots(8, 1000, 0)
	p := reserveParams(ModePassiveArbitrage)
	from := time.UnixMilli(slots[2].StartMs)
	until := time.UnixMilli(slots[6].StartMs)
	set := append([]Slot(nil), slots...)
	plan := applyOneSocBand([][]Slot{set}, slots, p, SocBand{ID: "storm", MinSoC: 0.9, FromMs: from.UnixMilli(), UntilMs: until.UnixMilli()})
	if !plan.InHorizon || plan.PlannedMin != 0.9 {
		t.Fatalf("%+v", plan)
	}
	for i, s := range set {
		wantFloor, wantTarget := 0.0, 0.0
		if i == 1 {
			wantTarget = 0.9
		}
		if i >= 2 && i < 6 {
			wantFloor, wantTarget = 0.9, 0.9
		}
		if math.Abs(s.SoCFloor-wantFloor) > 1e-12 || math.Abs(s.SoCTarget-wantTarget) > 1e-12 || s.SoCCeiling != 0 {
			t.Fatalf("slot %d floor %.2f target %.2f ceiling %.2f", i, s.SoCFloor, s.SoCTarget, s.SoCCeiling)
		}
	}
}

func TestSocBandFloorAndCeilingReleaseOffGrid(t *testing.T) {
	svc := &Service{}
	svc.Defaults.SoCMax = 0.95
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	svc.SetSocBands([]SocBand{
		{ID: SocBandGoalID, MinSoC: 0.99, FromMs: now.Add(time.Hour).UnixMilli()},
		{ID: "week", MinSoC: 0.4, MaxSoC: 0.7, FromMs: now.Add(-time.Hour).UnixMilli(), UntilMs: now.Add(24 * time.Hour).UnixMilli()},
		{ID: "full", MinSoC: 1, FromMs: now.Add(-time.Minute).UnixMilli(), UntilMs: now.Add(2 * time.Hour).UnixMilli()},
	})
	if g := svc.BatteryGoal(now); g == nil || g.SoC != 0.99 {
		t.Fatalf("goal %+v", g)
	}
	if math.Abs(svc.SocBandFloorSoC(now)-0.95) > 1e-12 {
		t.Fatalf("floor %.3f", svc.SocBandFloorSoC(now))
	}
	if math.Abs(svc.SocBandCeilingSoC(now)-0.7) > 1e-12 {
		t.Fatalf("ceiling %.3f", svc.SocBandCeilingSoC(now))
	}
	svc.SetSiteOffGrid(true)
	if svc.SocBandFloorSoC(now) != 0 || svc.SocBandCeilingSoC(now) != 0 {
		t.Fatal("off grid a band still binds")
	}
}

func TestCoreDPPlansTheThreeMinimumsABandAndATarget(t *testing.T) {
	p := reserveParams(ModePassiveArbitrage)
	p.InitialSoC = 0.3
	p.TerminalSoCPrice = 1
	slots := reserveSlots(6, 500, 0)
	slots[0].PriceOre, slots[1].PriceOre = 10, 400
	nowMs := time.UnixMilli(slots[0].StartMs).Add(-time.Minute).UnixMilli()

	// Point minimum: charge in the cheap hour, be there by slot 2.
	point := SocBand{ID: "tomorrow", MinSoC: 0.6, FromMs: slots[2].StartMs}
	set := splitForSocBands(append([]Slot(nil), slots...), []SocBand{point}, nowMs)
	applySocBands([][]Slot{set}, set, p, []SocBand{point})
	plan := Optimize(set, p)
	if plan.Actions[1].SoC < 0.55 {
		t.Fatalf("point ends the arrival slot at %.3f", plan.Actions[1].SoC)
	}
	if plan.Actions[0].BatteryW <= plan.Actions[1].BatteryW {
		t.Fatalf("charged %.0f W in the cheap hour and %.0f W in the dear one", plan.Actions[0].BatteryW, plan.Actions[1].BatteryW)
	}

	// Hold minimum through slots 2–4, free to fall after.
	hold := SocBand{ID: "outage", MinSoC: 0.6, FromMs: slots[2].StartMs, UntilMs: slots[5].StartMs}
	set = splitForSocBands(append([]Slot(nil), slots...), []SocBand{hold}, nowMs)
	for i := range set {
		set[i].PriceOre = 300
	}
	set[5].PriceOre = 900
	applySocBands([][]Slot{set}, set, p, []SocBand{hold})
	plan = Optimize(set, p)
	holdsFloors(t, set, p, plan)
	for _, i := range []int{2, 3, 4} {
		if plan.Actions[i].SoC < 0.55 {
			t.Fatalf("slot %d at %.3f during the hold", i, plan.Actions[i].SoC)
		}
	}

	// Next week is stored and not applied.
	week := SocBand{ID: "week", MinSoC: 0.4, FromMs: time.UnixMilli(slots[0].StartMs).Add(10 * 24 * time.Hour).UnixMilli(),
		UntilMs: time.UnixMilli(slots[0].StartMs).Add(12 * 24 * time.Hour).UnixMilli()}
	bare := append([]Slot(nil), slots...)
	if weekPlan := applyOneSocBand([][]Slot{bare}, slots, p, week); weekPlan.InHorizon {
		t.Fatal("next week is inside a six-hour plan")
	}

	// Band 50–60 %: the house can take a full discharge, so the battery
	// comes down into the band and does not leave it while the band holds.
	// A target of 60 % from a low start sits on 60 %.
	p.InitialSoC = 0.9
	for i := range slots {
		slots[i].LoadW = 5000
	}
	band := SocBand{ID: "upgrade", MinSoC: 0.5, MaxSoC: 0.6, FromMs: slots[1].StartMs, UntilMs: slots[4].StartMs}
	set = splitForSocBands(append([]Slot(nil), slots...), []SocBand{band}, nowMs)
	for i := range set {
		set[i].PriceOre = 400
		set[i].LoadW = 5000
	}
	applySocBands([][]Slot{set}, set, p, []SocBand{band})
	plan = Optimize(set, p)
	for _, i := range []int{1, 2, 3} {
		if plan.Actions[i].SoC < 0.45 || plan.Actions[i].SoC > 0.66 {
			t.Fatalf("slot %d at %.3f outside 50–60%%", i, plan.Actions[i].SoC)
		}
	}

	p.InitialSoC = 0.3
	target := SocBand{ID: "park", MinSoC: 0.6, MaxSoC: 0.6, FromMs: slots[2].StartMs, UntilMs: slots[5].StartMs}
	set = splitForSocBands(append([]Slot(nil), slots...), []SocBand{target}, nowMs)
	for i := range set {
		set[i].PriceOre = 100
		set[i].LoadW = 1000
	}
	applySocBands([][]Slot{set}, set, p, []SocBand{target})
	plan = Optimize(set, p)
	for _, i := range []int{2, 3, 4} {
		if plan.Actions[i].SoC < 0.54 || plan.Actions[i].SoC > 0.66 {
			t.Fatalf("target slot %d at %.3f, want about 60%%", i, plan.Actions[i].SoC)
		}
	}
}

func TestACeilingExportsSurplusInsteadOfChargingThroughIt(t *testing.T) {
	p := reserveParams(ModePassiveArbitrage)
	p.InitialSoC = 0.5
	p.TerminalSoCPrice = 1
	slots := reserveSlots(3, 1000, -8000)
	for i := range slots {
		slots[i].Limits.MaxExportW = 20000
		slots[i].PriceOre = 10
	}
	band := SocBand{ID: "cap", MaxSoC: 0.5, FromMs: slots[0].StartMs, UntilMs: time.UnixMilli(slots[2].StartMs).Add(time.Hour).UnixMilli()}
	// The hold has already started, so the ceiling is on these slots.
	band.FromMs = time.UnixMilli(slots[0].StartMs).Add(-time.Minute).UnixMilli()
	set := append([]Slot(nil), slots...)
	applySocBands([][]Slot{set}, set, p, []SocBand{band})
	if set[0].SoCCeiling != 0.5 {
		t.Fatalf("ceiling %.2f", set[0].SoCCeiling)
	}
	plan := Optimize(set, p)
	for i, a := range plan.Actions {
		if a.SoC > 0.56 {
			t.Fatalf("slot %d charged to %.3f through the ceiling", i, a.SoC)
		}
		if a.GridW >= 0 {
			t.Fatalf("slot %d did not export the surplus (grid %.0f)", i, a.GridW)
		}
	}

	// Export limited to 500 W: the rest is spill, and the battery still
	// does not charge through the ceiling.
	for i := range set {
		set[i].Limits.MaxExportW = 500
	}
	plan = Optimize(set, p)
	spilled := false
	for i, a := range plan.Actions {
		if a.SoC > 0.56 {
			t.Fatalf("slot %d charged to %.3f when export is limited", i, a.SoC)
		}
		if a.PVSpillW > 100 {
			spilled = true
		}
	}
	if !spilled {
		t.Fatal("surplus past the export limit was not spilled")
	}
}

// A battery at its ceiling takes all it can, so spill beside it is valid and
// Core publishes its whole price plan.
func TestACeilingSpillPlanValidates(t *testing.T) {
	p := reserveParams(ModePassiveArbitrage)
	p.InitialSoC = 0.4
	p.SoCMax = 0.95
	slots := reserveSlots(8, 500, -6000)
	for i := range slots {
		slots[i].SoCCeiling = 0.5
		slots[i].Limits.MaxExportW = 2000
	}
	plan := Optimize(slots, p)
	spill := 0.0
	for _, a := range plan.Actions {
		spill += a.PVSpillW
	}
	if spill < 1000 {
		t.Fatalf("spill %.0f W, want the surplus past the export limit", spill)
	}
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatalf("Core rejects its own plan: %v", err)
	}
	plan, used, err := corePlanWithRecovery(context.Background(), slots, p)
	if err != nil || len(used) != len(slots) || plan.Solver.Fallback {
		t.Fatalf("err=%v slots=%d of %d fallback=%v, want the whole price plan", err, len(used), len(slots), plan.Solver != nil && plan.Solver.Fallback)
	}
}

func TestReplanPlansAPointBandLikeABatteryGoal(t *testing.T) {
	svc := plannerTestService(t)
	start := time.Now().UTC().Truncate(time.Hour)
	svc.now = func() time.Time { return start.Add(5 * time.Minute) }
	by := start.Add(3 * time.Hour)
	svc.SetBatteryGoal(&BatteryGoal{SoC: 0.8, ByMs: by.UnixMilli()})
	plan := svc.Replan(context.Background())
	if plan == nil || plan.Goal == nil || !plan.Goal.InHorizon || len(plan.Bands) != 1 {
		t.Fatalf("%+v", plan)
	}
	if soc := plan.Actions[2].SoC; soc < 0.8-0.06 {
		t.Fatalf("slot 2 ends at %.3f (short %.0f Wh)", soc, plan.Goal.ShortWh)
	}
	svc.SetBatteryGoal(&BatteryGoal{SoC: 1, ByMs: start.Add(time.Hour).UnixMilli()})
	plan = svc.Replan(context.Background())
	if plan.Goal == nil || plan.Goal.PlannedSoC != 0.95 || plan.Goal.ShortWh < 1000 {
		t.Fatalf("a goal out of reach: %+v", plan.Goal)
	}
}

func TestReplanReleasesTheWholeBandOffGrid(t *testing.T) {
	svc := plannerTestService(t)
	start := time.Now().UTC().Truncate(time.Hour)
	svc.now = func() time.Time { return start.Add(5 * time.Minute) }
	b := SocBand{ID: "outage", MinSoC: 0.8, MaxSoC: 0.9, FromMs: start.Add(2 * time.Hour).UnixMilli(), UntilMs: start.Add(4 * time.Hour).UnixMilli()}
	svc.SetSocBands([]SocBand{b})
	plan := svc.Replan(context.Background())
	if plan == nil || len(plan.Bands) != 1 || plan.Bands[0].Released || plan.Actions[1].SoC < 0.8-0.08 {
		t.Fatalf("on grid: %+v", plan)
	}
	svc.SetSiteOffGrid(true)
	plan = svc.Replan(context.Background())
	if len(plan.Bands) != 1 || !plan.Bands[0].Released || plan.Bands[0].ShortWh != 0 {
		t.Fatalf("off grid: %+v", plan.Bands)
	}
	if svc.SocBandFloorSoC(start) != 0 || svc.SocBandCeilingSoC(start) != 0 {
		t.Fatal("off grid the dispatch bounds are still set")
	}
	if plan.Actions[1].SoC > 0.7 {
		t.Fatalf("off grid the plan still chased the band to %.3f", plan.Actions[1].SoC)
	}
}
