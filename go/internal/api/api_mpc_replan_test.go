package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// heldOptimizer blocks its first solve until the test releases it.
type heldOptimizer struct {
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
}

func (o *heldOptimizer) Optimize(ctx context.Context, slots []mpc.Slot, p mpc.Params) (mpc.Plan, error) {
	o.startOnce.Do(func() { close(o.started) })
	select {
	case <-o.release:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		return mpc.Plan{}, err
	}
	plan := mpc.Optimize(slots, p)
	plan.Solver = &mpc.SolverInfo{Engine: "test", Backend: "held", Status: "optimal"}
	return plan, nil
}

func (*heldOptimizer) Close() error { return nil }

// A client that drops its connection while the planner runs must not turn
// the plan it asked for into a fallback plan.
func TestReplanOutlivesClientDisconnect(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{name: "replan", path: "/api/mpc/replan"},
		{name: "load profile", path: "/api/loadmodel/profile", body: `{"profile":"away"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			now := time.Now().UTC().Truncate(time.Hour)
			for i := 0; i < 4; i++ {
				if err := st.SavePrices([]state.PricePoint{{
					Zone: "SE3", SlotTsMs: now.Add(time.Duration(i) * time.Hour).UnixMilli(),
					SlotLenMin: 60, SpotOreKwh: float64(40 + 20*i), TotalOreKwh: float64(90 + 20*i),
					Source: "test", FetchedAtMs: now.UnixMilli(),
				}}); err != nil {
					t.Fatal(err)
				}
			}
			svc := mpc.New(st, nil, "SE3", mpc.Params{
				Mode: mpc.ModeSelfConsumption, SoCLevels: 11, CapacityWh: 10000,
				SoCMin: 0.1, SoCMax: 0.95, InitialSoC: 0.5,
				ActionLevels: 5, MaxChargeW: 3000, MaxDischargeW: 3000,
				ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
			})
			svc.BaseLoad = 500
			opt := &heldOptimizer{started: make(chan struct{}), release: make(chan struct{})}
			svc.Optimizer = opt
			lm := loadmodel.NewService(nil, telemetry.NewStore(), "site", 4000, 17250)
			srv := New(&Deps{MPC: svc, State: st, LoadModel: lm})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { srv.Handler().ServeHTTP(rr, req); close(done) }()
			select {
			case <-opt.started:
			case <-time.After(5 * time.Second):
				t.Fatal("solve did not start")
			}
			cancel()
			close(opt.release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("handler did not return")
			}
			deadline := time.Now().Add(5 * time.Second)
			for svc.IsReplanning() {
				if time.Now().After(deadline) {
					t.Fatal("planner did not finish")
				}
				time.Sleep(time.Millisecond)
			}
			plan := svc.Latest()
			if plan == nil || plan.Solver == nil {
				t.Fatal("no plan published")
			}
			if plan.Solver.Fallback {
				t.Fatalf("client disconnect produced a fallback plan: %+v", plan.Solver)
			}
		})
	}
}
