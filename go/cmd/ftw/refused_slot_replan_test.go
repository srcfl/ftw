package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A plan built on a solar limit that Core can no longer command is refused.
// The home covers itself, one replan follows, and the plan it brings no longer
// counts on that limit, so the retry stops.
func TestRefusedSlotReplansOnce(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	// The planner reads no price slot that began over 15 minutes ago.
	now := time.Now().UTC().Add(-time.Minute)
	var prices []state.PricePoint
	for i := range 4 {
		prices = append(prices, state.PricePoint{
			Zone: "SE3", SlotTsMs: now.Add(time.Duration(i) * time.Hour).UnixMilli(), SlotLenMin: 60,
			SpotOreKwh: float64(40 + i*20), TotalOreKwh: float64(90 + i*20), Source: "test", FetchedAtMs: now.UnixMilli(),
		})
	}
	if err := st.SavePrices(prices); err != nil {
		t.Fatal(err)
	}

	tel := telemetry.NewStore()
	soc := 0.5
	tel.Update("meter", telemetry.DerMeter, 1000, nil, nil)
	tel.Update("pv", telemetry.DerPV, -500, nil, nil)
	tel.Update("bat", telemetry.DerBattery, 0, &soc, nil)
	for _, d := range []string{"meter", "pv", "bat"} {
		tel.DriverHealthMut(d).RecordSuccess()
	}

	proof := mpc.PVCurtailment{Driver: "pv", Proof: "loaded", MinW: 2, MaxW: 15000}
	lookup := func(string) mpc.PVCurtailment { return proof }
	ctrl := control.NewState(0, 50, "meter")
	ctrl.Mode = control.ModePlannerArbitrage
	ctrl.UseEnergyDispatch = true
	ctrl.MinDispatchIntervalS = 0
	ctrl.SupportsPVCurtail = map[string]bool{"pv": true}
	ctrl.PVGenerationLimit = lookup

	svc := mpc.New(st, nil, "SE3", mpc.Params{
		Mode: mpc.ModeArbitrage, SoCLevels: 11, ActionLevels: 5,
		CapacityWh: 10000, InitialSoC: 0.5, SoCMin: 0.1, SoCMax: 0.95,
		MaxChargeW: 3000, MaxDischargeW: 3000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
	})
	svc.Horizon = 4 * time.Hour
	svc.BaseLoad = 500
	opt := &slowPlanOptimizer{solve: 30 * time.Millisecond}
	svc.Optimizer = opt
	svc.PVExecutionAllowed = func(p mpc.PVCurtailment) bool {
		return control.PVGenerationProofValid(tel, time.Now(), p, lookup)
	}
	canLimit := true
	svc.PVCurtailmentProbe = func() mpc.PVCurtailment {
		if !canLimit {
			return mpc.PVCurtailment{}
		}
		return proof
	}
	if svc.ReplanWithReason(context.Background(), "test") == nil {
		t.Fatal("no first plan")
	}
	ctrl.SlotDirective = func(at time.Time) (control.SlotDirective, bool) {
		d, ok := svc.SlotDirectiveAt(at)
		if !ok {
			return control.SlotDirective{}, false
		}
		dir := control.SlotDirectiveFromMPC(d)
		return dir, control.PlanningPVDirectiveValid(ctrl, tel, dir)
	}
	ctrl.PlanTarget = func(time.Time) (string, float64, string, bool) {
		return string(control.ModeCharge), 0, "refused", true
	}
	tick := func() []control.DispatchTarget {
		return control.ComputeDispatch(tel, ctrl, map[string]float64{"bat": 10000}, 11040)
	}
	if tick(); ctrl.PlanStale {
		t.Fatal("the first plan was refused before the limit went away")
	}
	before := opt.calls.Load()

	canLimit = false
	ctrl.SupportsPVCurtail = map[string]bool{}
	if tick(); !ctrl.PlanStale {
		t.Fatal("a plan that counts on a lost solar limit still ran")
	}
	var last time.Time
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		tick()
		if missingPlanRetryDue(svc, ctrl.PlanStale, last, 50*time.Millisecond) {
			last = time.Now()
			go svc.ReplanWithReason(context.Background(), "missing_plan_retry")
		}
	}
	if got := opt.calls.Load() - before; got != 1 || ctrl.PlanStale {
		t.Fatalf("%d replans, plan still refused %v; want one replan and a plan that runs", got, ctrl.PlanStale)
	}
}
