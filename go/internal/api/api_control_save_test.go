package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
)

// What the page's control routes do when the box cannot save: the mode, the
// grid target and battery_covers_ev are saved before they are applied, so a
// write that fails changes nothing and is not answered with 200.

func postControl(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

// A mode the box cannot save is one it does not run: control, the word on
// selling and a standing hold all stay as a restart would find them.
func TestAnUnsavedModeIsNotUsed(t *testing.T) {
	srv, ctrl := siteServer(t)
	now := time.Now()
	ctrl.SetBatteryManualHold(control.BatteryManualHold{PowerW: -2000, ExpiresAt: now.Add(time.Hour)})
	if rr := postControl(t, srv, "/api/mode", `{"mode":"peak_shaving"}`); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	ctrl.SetBatteryManualHold(control.BatteryManualHold{PowerW: -2000, ExpiresAt: now.Add(time.Hour)})

	_ = srv.deps.State.Close()
	rr := postControl(t, srv, "/api/mode", `{"mode":"planner_arbitrage"}`)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body: %s", rr.Code, rr.Body.String())
	}
	if ctrl.Mode != control.ModePeakShaving {
		t.Errorf("mode = %q; a mode that was not saved runs", ctrl.Mode)
	}
	if _, export, _ := srv.deps.PlannerPrefs.Get(); export != config.BatteryExportNotAllowed {
		t.Errorf("battery export = %q; a mode that was not saved let the battery sell", export)
	}
	if _, held := ctrl.GetBatteryManualHold(now); !held {
		t.Error("a mode that was not saved dropped the hold")
	}
}

// The mode and the word on selling it carries are one write, so a restart
// finds both or neither.
func TestAModeIsSavedWithItsWordOnSelling(t *testing.T) {
	srv, ctrl := siteServer(t)
	if rr := postControl(t, srv, "/api/mode", `{"mode":"planner_arbitrage"}`); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if ctrl.Mode != control.ModePlannerArbitrage {
		t.Errorf("mode = %q", ctrl.Mode)
	}
	if _, export, _ := srv.deps.PlannerPrefs.Get(); export != config.BatteryExportAllowed {
		t.Errorf("battery export = %q", export)
	}
	for key, want := range map[string]string{"mode": "planner_arbitrage", config.StateKeyBatteryExport: "allowed"} {
		if got, _ := srv.deps.State.LoadConfig(key); got != want {
			t.Errorf("%s is saved as %q, want %q", key, got, want)
		}
	}
	// A manual mode says nothing about selling.
	if rr := postControl(t, srv, "/api/mode", `{"mode":"idle"}`); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if got, _ := srv.deps.State.LoadConfig(config.StateKeyBatteryExport); got != "allowed" {
		t.Errorf("a manual mode changed the saved word on selling to %q", got)
	}
}

func TestAnUnsavedBatteryCoversEVIsNotUsed(t *testing.T) {
	srv, ctrl := siteServer(t)
	if rr := postControl(t, srv, "/api/battery_covers_ev", `{"enabled":true}`); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if got, _ := srv.deps.State.LoadConfig("battery_covers_ev"); !ctrl.BatteryCoversEV || got != "true" {
		t.Fatalf("on: runs %v, saved %q", ctrl.BatteryCoversEV, got)
	}

	_ = srv.deps.State.Close()
	rr := postControl(t, srv, "/api/battery_covers_ev", `{"enabled":false}`)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body: %s", rr.Code, rr.Body.String())
	}
	if !ctrl.BatteryCoversEV {
		t.Error("a choice that was not saved runs")
	}
}

// The page's grid target keeps to the fuse, as a session's does and as the
// peak limit does. JSON carries no NaN, but 1e308 is a number.
func TestThePagesGridTargetStaysUnderTheFuse(t *testing.T) {
	srv, ctrl := siteServer(t)
	fuseW, _ := ctrl.PeakLimitIsDead()
	if fuseW <= 0 {
		t.Fatal("the fuse is not described")
	}
	if rr := postControl(t, srv, "/api/target", `{"grid_target_w":-500}`); rr.Code != http.StatusOK || ctrl.GridTargetW != -500 {
		t.Fatalf("status = %d, target %v; body: %s", rr.Code, ctrl.GridTargetW, rr.Body.String())
	}
	for _, body := range []string{`{"grid_target_w":1e308}`, `{"grid_target_w":-1e308}`, `{"grid_target_w":` + strconv.FormatFloat(fuseW+1, 'f', 1, 64) + `}`} {
		rr := postControl(t, srv, "/api/target", body)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400; body: %s", body, rr.Code, rr.Body.String())
		}
		if ctrl.GridTargetW != -500 || ctrl.PI.Setpoint != -500 {
			t.Errorf("%s: a refused target runs: %v, setpoint %v", body, ctrl.GridTargetW, ctrl.PI.Setpoint)
		}
		if got, _ := srv.deps.State.LoadConfig("grid_target_w"); got != "-500.0" {
			t.Errorf("%s: a refused target is saved as %q", body, got)
		}
	}
}
