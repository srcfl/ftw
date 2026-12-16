package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/state"
)

func plannerPrefsServer(t *testing.T, mode control.Mode) (*Server, *control.State, *state.Store) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctrl := control.NewState(0, 50, "meter")
	ctrl.Mode = mode
	prefs := config.NewPlannerPrefs(config.ForecastTrustBalanced, config.BatteryExportUnknown, 1)
	srv := New(&Deps{
		Ctrl:         ctrl,
		CtrlMu:       &sync.Mutex{},
		State:        st,
		CfgMu:        &sync.RWMutex{},
		Cfg:          &config.Config{},
		PlannerPrefs: prefs,
	})
	return srv, ctrl, st
}

func TestGetPlannerPrefsDefaults(t *testing.T) {
	srv, _, _ := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodGet, "/api/planner/prefs", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["forecast_trust"] != "balanced" {
		t.Errorf("trust=%v", got["forecast_trust"])
	}
	if got["battery_export"] != "unknown" {
		t.Errorf("export=%v", got["battery_export"])
	}
	if got["mapped_mode"] != "planner_passive_arbitrage" {
		t.Errorf("mapped_mode=%v", got["mapped_mode"])
	}
	if got["mapped_k"] != 1.0 {
		t.Errorf("mapped_k=%v, want 1", got["mapped_k"])
	}
	if got["safety_k"] != 1.0 {
		t.Errorf("safety_k=%v, want 1", got["safety_k"])
	}
}

func TestPostPlannerPrefsSafetyKIsStoredVerbatim(t *testing.T) {
	srv, _, st := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodPost, "/api/planner/prefs",
		strings.NewReader(`{"safety_k":0.85,"battery_export":"not_allowed"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if v, _ := st.LoadConfig(config.StateKeySafetyK); v != "0.85" {
		t.Errorf("stored safety_k=%q, want 0.85", v)
	}
	// The enum stays a derived compatibility surface, written alongside.
	if v, _ := st.LoadConfig(config.StateKeyForecastTrust); v != "balanced" {
		t.Errorf("stored trust=%q, want balanced", v)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/planner/prefs", nil)
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["safety_k"] != 0.85 || got["mapped_k"] != 0.85 {
		t.Errorf("safety_k=%v mapped_k=%v, want 0.85", got["safety_k"], got["mapped_k"])
	}
	if got["forecast_trust"] != "balanced" {
		t.Errorf("forecast_trust=%v, want balanced (derived from 0.85)", got["forecast_trust"])
	}
}

func TestPostPlannerPrefsClampsSafetyK(t *testing.T) {
	srv, _, st := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodPost, "/api/planner/prefs",
		strings.NewReader(`{"safety_k":7,"battery_export":"not_allowed"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if v, _ := st.LoadConfig(config.StateKeySafetyK); v != "2" {
		t.Errorf("stored safety_k=%q, want 2", v)
	}
}

func TestPostPlannerPrefsOldClientEnumSetsK(t *testing.T) {
	// A client that only speaks forecast_trust still moves the primitive,
	// so the two never disagree.
	srv, _, st := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodPost, "/api/planner/prefs",
		strings.NewReader(`{"forecast_trust":"cautious","battery_export":"not_allowed"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if v, _ := st.LoadConfig(config.StateKeySafetyK); v != "2" {
		t.Errorf("stored safety_k=%q, want 2", v)
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["safety_k"] != 2.0 || got["forecast_trust"] != "cautious" {
		t.Errorf("safety_k=%v trust=%v", got["safety_k"], got["forecast_trust"])
	}
}

func TestPostPlannerPrefsUnknownNeverArbitrage(t *testing.T) {
	srv, ctrl, st := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodPost, "/api/planner/prefs",
		strings.NewReader(`{"forecast_trust":"bold","battery_export":"unknown"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if ctrl.Mode != control.ModePlannerPassiveArbitrage {
		t.Errorf("mode=%s, want passive (unknown must not export)", ctrl.Mode)
	}
	if v, _ := st.LoadConfig(config.StateKeyForecastTrust); v != "bold" {
		t.Errorf("stored trust=%q", v)
	}
	if v, _ := st.LoadConfig(config.StateKeySafetyK); v != "0" {
		t.Errorf("stored safety_k=%q, want 0", v)
	}
	if v, _ := st.LoadConfig(config.StateKeyBatteryExport); v != "unknown" {
		t.Errorf("stored export=%q", v)
	}
}

func TestPostPlannerPrefsAllowedMapsToArbitrage(t *testing.T) {
	srv, ctrl, _ := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodPost, "/api/planner/prefs",
		strings.NewReader(`{"forecast_trust":"cautious","battery_export":"allowed"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if ctrl.Mode != control.ModePlannerArbitrage {
		t.Errorf("mode=%s, want planner_arbitrage", ctrl.Mode)
	}
}

func TestPostPlannerPrefsRejectsJunk(t *testing.T) {
	srv, _, _ := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodPost, "/api/planner/prefs",
		strings.NewReader(`{"forecast_trust":"spicy","battery_export":"unknown"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", rr.Code)
	}
}

func TestSetModeActiveConfirmsExport(t *testing.T) {
	srv, _, st := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	req := httptest.NewRequest(http.MethodPost, "/api/mode",
		strings.NewReader(`{"mode":"planner_arbitrage"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if v, _ := st.LoadConfig(config.StateKeyBatteryExport); v != "allowed" {
		t.Errorf("export=%q, want allowed", v)
	}
}

func TestYAMLKNeverLocksTheSlider(t *testing.T) {
	// A pv_forecast_safety_k in YAML seeds the first boot and nothing
	// else — the slider owns the live value, so the prefs endpoint must
	// report the trust mapping, not the YAML number, and no lock flag.
	k := 0.25
	srv, _, _ := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	srv.deps.Cfg.Planner = &config.Planner{PVForecastSafetyK: &k}
	req := httptest.NewRequest(http.MethodGet, "/api/planner/prefs", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if _, present := got["yaml_custom"]; present {
		t.Errorf("yaml_custom still reported: %v", got["yaml_custom"])
	}
	if got["mapped_k"] != 1.0 {
		t.Errorf("mapped_k=%v, want 1.0 (balanced mapping, YAML ignored)", got["mapped_k"])
	}
}

func TestPlannerPrefsCommandIsTheActuateDoor(t *testing.T) {
	srv, ctrl, _ := plannerPrefsServer(t, control.ModePlannerPassiveArbitrage)
	facts := srv.Route(httptest.NewRequest(http.MethodPost, "/api/planner/prefs", nil))
	if facts.CmdOp != appproto.OpPlannerPrefsSet {
		t.Fatalf("cmd op = %q, want %s", facts.CmdOp, appproto.OpPlannerPrefsSet)
	}
	k, export := 0.4, "allowed"
	snap, err := srv.ApplyPlannerPrefs(&k, &export)
	if err != nil {
		t.Fatal(err)
	}
	if snap.MappedMode != "planner_arbitrage" || snap.SafetyK != 0.4 || snap.Export != "allowed" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if ctrl.Mode != control.ModePlannerArbitrage {
		t.Fatalf("mode = %q, want planner_arbitrage", ctrl.Mode)
	}
}

func TestPlannerPrefsCommandKeepsTheOtherPreference(t *testing.T) {
	for _, mode := range []control.Mode{control.ModePlannerPassiveArbitrage, control.ModeSelfConsumption} {
		t.Run(string(mode), func(t *testing.T) {
			srv, ctrl, _ := plannerPrefsServer(t, mode)
			k, export := 0.6, "allowed"
			if _, err := srv.ApplyPlannerPrefs(&k, &export); err != nil {
				t.Fatal(err)
			}
			k = 0.15
			snap, err := srv.ApplyPlannerPrefs(&k, nil)
			if err != nil || snap.Export != "allowed" || snap.SafetyK != 0.15 {
				t.Fatalf("style change: snapshot=%+v err=%v", snap, err)
			}
			export = "not_allowed"
			snap, err = srv.ApplyPlannerPrefs(nil, &export)
			if err != nil || snap.SafetyK != 0.15 || snap.Export != "not_allowed" {
				t.Fatalf("export change: snapshot=%+v err=%v", snap, err)
			}
			if mode == control.ModeSelfConsumption && ctrl.Mode != mode {
				t.Fatalf("preference write left manual mode: %s", ctrl.Mode)
			}
		})
	}
}

// A save that keeps the planner mode keeps a battery hold. A save that
// changes the mode ends it, as any mode change does.
func TestPlannerPrefsSaveKeepsAHoldUnlessTheModeChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   control.Mode
		export config.BatteryExport
		kept   bool
	}{
		{"safety_k only", control.ModePlannerPassiveArbitrage, config.BatteryExportNotAllowed, true},
		{"export, same mode", control.ModePlannerPassiveArbitrage, config.BatteryExportUnknown, true},
		{"export, new mode", control.ModePlannerPassiveArbitrage, config.BatteryExportAllowed, false},
		{"arbitrage to passive", control.ModePlannerArbitrage, config.BatteryExportNotAllowed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, ctrl := siteServer(t)
			ctrl.Mode = tc.mode
			now := time.Now()
			hold := control.BatteryManualHold{PowerW: 2000, SetBy: "agent:a", ExpiresAt: now.Add(30 * time.Minute)}
			if err := srv.HoldBattery(hold, now); err != nil {
				t.Fatal(err)
			}
			if err := srv.applyPlannerPrefs(0.7, tc.export); err != nil {
				t.Fatal(err)
			}
			if _, held := srv.BatteryHold(now); held != tc.kept {
				t.Fatalf("held = %v, want %v; mode=%s", held, tc.kept, ctrl.Mode)
			}
			if want := control.Mode(tc.export.PlannerModeKey()); ctrl.Mode != want {
				t.Fatalf("mode = %s, want %s", ctrl.Mode, want)
			}
		})
	}
}
