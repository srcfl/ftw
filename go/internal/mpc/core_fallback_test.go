package mpc

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func plannerTestService(t *testing.T) *Service {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Hour)
	for i := 0; i < 4; i++ {
		if err := st.SavePrices([]state.PricePoint{{
			Zone: "SE3", SlotTsMs: now.Add(time.Duration(i) * time.Hour).UnixMilli(),
			SlotLenMin: 60, SpotOreKwh: 50 + float64(i)*40, TotalOreKwh: 100 + float64(i)*80,
			Source: "test", FetchedAtMs: now.UnixMilli(),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	svc := New(st, nil, "SE3", Params{
		Mode: ModePassiveArbitrage, SoCLevels: 11, CapacityWh: 10000,
		SoCMin: 0.1, SoCMax: 0.95, InitialSoC: 0.5,
		ActionLevels: 5, MaxChargeW: 2000, MaxDischargeW: 2000,
		ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
		// Pinned so the terminal credit is an exact number the test can
		// assert by hand instead of a price-derived default.
		TerminalSoCPrice: 200,
	})
	svc.BaseLoad = 500
	return svc
}

// waitFor polls until cond holds, for work that lands in the background.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// plannerGoroutines counts the goroutines a planner service has started and
// that still run.
func plannerGoroutines() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Count(string(buf[:n]), "created by github.com/srcfl/ftw/go/internal/mpc.(*Service).")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// fixedPlanner stands in for the Energyplan worker.
type fixedPlanner struct {
	calls int
	plan  func([]Slot, Params) (Plan, error)
}

func (o *fixedPlanner) Optimize(_ context.Context, slots []Slot, p Params) (Plan, error) {
	o.calls++
	return o.plan(slots, p)
}

func (*fixedPlanner) Close() error { return nil }

// Core publishes the worker's plan as it is. It saves one diagnostic and
// solves nothing after it: a Raspberry Pi 4 spent up to 10 s of CPU on a
// comparison nobody read (#1957).
func TestAcceptedWorkerPlanStartsNoSecondSolve(t *testing.T) {
	svc := plannerTestService(t)
	// The grid a box uses, so a solve in the background still runs below.
	svc.Defaults.SoCLevels, svc.Defaults.ActionLevels = 201, 401
	worker := &fixedPlanner{plan: func(slots []Slot, p Params) (Plan, error) {
		p.SoCLevels, p.ActionLevels = 11, 5
		plan := Optimize(slots, p)
		plan.Solver = &SolverInfo{Engine: "energyplan", Status: "optimal"}
		return plan, nil
	}}
	svc.Optimizer = worker
	saved := 0
	svc.SaveDiag = func(*Diagnostic, string) error { saved++; return nil }
	before := plannerGoroutines()

	plan := svc.Replan(context.Background())
	if running := plannerGoroutines() - before; running != 0 {
		t.Fatalf("the planner left %d goroutines running", running)
	}
	if plan == nil || plan.Solver == nil || plan.Solver.Engine != "energyplan" || plan.Solver.Fallback {
		t.Fatalf("the worker's plan was not published: %+v", plan)
	}
	if svc.Latest() != plan || worker.calls != 1 || saved != 1 {
		t.Fatalf("same plan=%v, worker calls=%d, diagnostics=%d; want true, 1, 1", svc.Latest() == plan, worker.calls, saved)
	}
}

// Core's own planner is the fallback: it plans when the worker fails and when
// the worker's plan breaks a limit.
func TestCorePlansWhenTheWorkerCannot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		plan   func([]Slot, Params) (Plan, error)
		reason string
	}{
		{"worker fails", func([]Slot, Params) (Plan, error) {
			return Plan{}, context.DeadlineExceeded
		}, context.DeadlineExceeded.Error()},
		{"Core rejects the plan", func(slots []Slot, p Params) (Plan, error) {
			plan := Optimize(slots, p)
			plan.Solver = &SolverInfo{Engine: "energyplan", Status: "optimal"}
			plan.Actions[0].GridW = 1e12
			return plan, nil
		}, "grid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := plannerTestService(t)
			worker := &fixedPlanner{plan: tc.plan}
			svc.Optimizer = worker
			saved := 0
			svc.SaveDiag = func(*Diagnostic, string) error { saved++; return nil }

			plan := svc.Replan(context.Background())
			if plan == nil || plan.Solver == nil || plan.Solver.Engine != "core" || !plan.Solver.Fallback {
				t.Fatalf("no fallback plan: %+v", plan)
			}
			if !strings.Contains(plan.Solver.FallbackReason, tc.reason) {
				t.Fatalf("fallback reason %q does not say %q", plan.Solver.FallbackReason, tc.reason)
			}
			if err := ValidatePlan(svc.lastSlots, svc.lastParams, plan); err != nil {
				t.Fatal(err)
			}
			if svc.Latest() != plan || worker.calls != 1 || saved != 1 {
				t.Fatalf("same plan=%v, worker calls=%d, diagnostics=%d; want true, 1, 1", svc.Latest() == plan, worker.calls, saved)
			}
		})
	}
}

// Diagnostics saved before Core dropped its comparison carry a dp_shadow
// block. They still decode and restore, and Core does not write the block
// again.
func TestStoredDiagnosticWithDPShadowStillRestores(t *testing.T) {
	svc := plannerTestService(t)
	if svc.Replan(context.Background()) == nil {
		t.Fatal("no plan")
	}
	fresh, err := json.Marshal(svc.Diagnose())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fresh), "dp_shadow") {
		t.Fatal("Core still writes dp_shadow")
	}
	stored := strings.Replace(string(fresh), "{", `{"dp_shadow":{"total_cost_ore":12.5,"active_minus_shadow_ore":-3,`+
		`"forecast_basis":"same downside input, Core DP shadow","compared_slots":4,"first_action":{"battery_w":500},`+
		`"solver":{"engine":"core","backend":"dp","status":"optimal"}},`, 1)
	var d Diagnostic
	if err := json.Unmarshal([]byte(stored), &d); err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(&d)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(fresh) {
		t.Fatalf("decoded diagnostic changed:\n%s\nwant\n%s", again, fresh)
	}
	if !svc.RestoreDiagnostic(&d, time.Now(), "restart") {
		t.Fatal("a diagnostic with dp_shadow did not restore")
	}
}

// Stop waits for the reserve cost it started, so nothing touches the service
// after it returns.
func TestStopWaitsForTheReserveCost(t *testing.T) {
	svc := plannerTestService(t)
	svc.Start(context.Background())
	svc.reserveCostWG.Add(1)
	stopped := make(chan struct{})
	go func() {
		svc.Stop()
		close(stopped)
	}()
	<-svc.done
	select {
	case <-stopped:
		t.Fatal("Stop returned while the reserve cost ran")
	case <-time.After(20 * time.Millisecond):
	}
	svc.reserveCostWG.Done()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop did not return after the reserve cost ended")
	}
}
