package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/fullcharge"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func fullChargeRows(t *testing.T, srv *Server) (rows []map[string]any, present bool) {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var body struct {
		FullCharge *[]map[string]any `json:"full_charge"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); rr.Code != http.StatusOK || err != nil {
		t.Fatalf("GET /api/status: %d %v", rr.Code, err)
	}
	if body.FullCharge == nil {
		return nil, false
	}
	return *body.FullCharge, true
}

func TestStatusCarriesTheFullCharge(t *testing.T) {
	deps := &Deps{
		Tel: telemetry.NewStore(), Ctrl: &control.State{}, CtrlMu: &sync.Mutex{}, CapMu: &sync.RWMutex{}, CfgMu: &sync.RWMutex{},
		Cfg: &config.Config{}, MPC: mpc.New(nil, nil, "SE3", mpc.Params{Mode: mpc.ModeArbitrage}),
	}
	keeper := fullcharge.New("")
	deps.FullCharge = keeper
	srv := New(deps)
	if _, present := fullChargeRows(t, srv); present {
		t.Fatal("the status names a full charge though no battery has one")
	}

	now := time.Now()
	battery := fullcharge.Battery{Driver: "inv", Days: 14, Ready: true, SoC: .5, Full: 1}
	keeper.Seed("inv", now.Add(-20*24*time.Hour))
	keeper.Step(now, fullcharge.Input{Batteries: []fullcharge.Battery{battery}, CanPlan: true, PricesUntil: now.Add(30 * time.Hour)})
	deps.Ctrl.Mode = control.ModePlannerArbitrage
	rows, _ := fullChargeRows(t, srv)
	if len(rows) != 1 || rows[0]["driver"] != "inv" || rows[0]["days"] != 14.0 || rows[0]["state"] != "looking" || rows[0]["last_full_ms"] == nil {
		t.Fatalf("rows %v", rows)
	}
	deps.Ctrl.Mode = control.ModeSelfConsumption
	if rows, _ = fullChargeRows(t, srv); rows[0]["state"] != "no_plan" {
		t.Fatalf("state %v without a planner mode", rows[0]["state"])
	}

	if !keeper.Found(&mpc.FullChargeWindow{Drivers: []string{"inv"}, FromMs: now.Add(time.Hour).UnixMilli(),
		UntilMs: now.Add(4 * time.Hour).UnixMilli(), CostOre: 42}, false, now) {
		t.Fatal("the window was not taken")
	}
	if rows, _ = fullChargeRows(t, srv); rows[0]["state"] != "planned" || rows[0]["cost_ore"] != 42.0 {
		t.Fatalf("rows %v", rows)
	}
}
