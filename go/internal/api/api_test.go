package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestParseRangeSupports48h(t *testing.T) {
	const want = 48 * 60 * 60 * 1000
	if got := parseRange("48h"); got != want {
		t.Fatalf("parseRange(48h) = %d, want %d", got, want)
	}
}

func TestParseRangeCapsBeforeMultiplication(t *testing.T) {
	const max = int64(2) * 365 * 24 * 60 * 60 * 1000
	if got := parseRange("999999999999999999d"); got != max {
		t.Fatalf("parseRange(huge) = %d, want capped %d", got, max)
	}
}

// handleEVCommand rejects anything not in the allowlist with 400. The Lua
// driver's command hook silently returns nil for unknown actions, so
// without this gate the API would 200-OK typos.
func TestHandleEVCommandRejectsUnknownActions(t *testing.T) {
	srv := New(&Deps{}) // registry/tel unset — the 400 branches run first

	cases := []struct {
		name string
		body string
		want int
	}{
		{"unknown action", `{"action":"ev_nuke"}`, http.StatusBadRequest},
		{"empty action", `{"action":""}`, http.StatusBadRequest},
		{"missing action field", `{}`, http.StatusBadRequest},
		{"malformed json", `{`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/ev/command", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("body=%s: got status %d, want %d (body: %s)", tc.body, rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}

// Allowlisted actions pass the action-validation gate. With a nil
// Registry they then short-circuit to 503, which confirms they got past
// the 400 branch without us needing a real driver registry.
func TestHandleEVCommandAcceptsAllowlistedActions(t *testing.T) {
	srv := New(&Deps{})

	for action := range validEVActions {
		t.Run(action, func(t *testing.T) {
			body := `{"action":"` + action + `"}`
			req := httptest.NewRequest(http.MethodPost, "/api/ev/command", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, req)
			if rr.Code != http.StatusServiceUnavailable {
				t.Fatalf("action=%q: got status %d, want 503 (body: %s)", action, rr.Code, rr.Body.String())
			}
		})
	}
}

// Unknown driver in the JSON body must 404 before we touch the registry —
// otherwise the UI would silently fan a command to whichever charger
// happened to be first in the readings slice (the pre-fix behavior).
func TestHandleEVCommandRejectsUnknownDriver(t *testing.T) {
	tel := telemetry.NewStore()
	tel.Update("easee-1", telemetry.DerEV, 0, nil, nil)
	srv := New(&Deps{Tel: tel}) // Registry nil — known driver would 503

	req := httptest.NewRequest(http.MethodPost, "/api/ev/command",
		strings.NewReader(`{"action":"ev_start","driver":"does-not-exist"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown driver: got %d, want 404 (body: %s)", rr.Code, rr.Body.String())
	}
}

// Unknown driver on GET /api/ev/status must 404 — multi-EV UI needs to
// surface the mismatch rather than silently fall back to readings[0].
func TestHandleEVStatusRejectsUnknownDriver(t *testing.T) {
	tel := telemetry.NewStore()
	tel.Update("easee-1", telemetry.DerEV, 0, nil, nil)
	srv := New(&Deps{Tel: tel})

	req := httptest.NewRequest(http.MethodGet, "/api/ev/status?driver=does-not-exist", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown driver: got %d, want 404 (body: %s)", rr.Code, rr.Body.String())
	}
}

func TestHandlePostConfigDoesNotPersistEVPasswordOnInvalidConfig(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open state: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SaveConfig(evPasswordKey, "old-secret"); err != nil {
		t.Fatalf("seed password: %v", err)
	}

	cfg := &config.Config{
		Site:      config.Site{SmoothingAlpha: 0.3},
		Fuse:      config.Fuse{MaxAmps: 16},
		EVCharger: &config.EVCharger{Provider: "easee", Username: "old@example.com", Password: "old-secret"},
	}
	srv := New(&Deps{
		State:  st,
		CfgMu:  &sync.RWMutex{},
		Cfg:    cfg,
		CtrlMu: &sync.Mutex{},
		Ctrl:   control.NewState(0, 50, ""),
	})

	body, err := json.Marshal(config.Config{
		Site:      config.Site{SmoothingAlpha: 2},
		Fuse:      config.Fuse{MaxAmps: 16},
		EVCharger: &config.EVCharger{Provider: "easee", Username: "new@example.com", Password: "new-secret"},
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", configETag(srv.deps.Cfg.Revision))
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", rr.Code, rr.Body.String())
	}
	got, ok := st.LoadConfig(evPasswordKey)
	if !ok {
		t.Fatalf("password key missing after invalid config")
	}
	if got != "old-secret" {
		t.Fatalf("persisted password = %q, want old-secret", got)
	}
}

func TestHandleStatusKeepsOfflineFlowsUnavailable(t *testing.T) {
	tel := telemetry.NewStore()
	ctrl := &control.State{SiteMeterDriver: "site"}

	tel.Update("site", telemetry.DerMeter, 8000, nil, nil)
	tel.DriverHealthMut("site").RecordSuccess()

	tel.Update("pv-online", telemetry.DerPV, -2000, nil, nil)
	tel.DriverHealthMut("pv-online").RecordSuccess()
	tel.Update("pv-offline", telemetry.DerPV, -9000, nil, nil)
	tel.DriverHealthMut("pv-offline").SetOffline()

	onlineSoC := 0.8
	offlineSoC := 0.1
	tel.Update("bat-online", telemetry.DerBattery, -1000, &onlineSoC, nil)
	tel.DriverHealthMut("bat-online").RecordSuccess()
	tel.Update("bat-offline", telemetry.DerBattery, -6000, &offlineSoC, nil)
	tel.DriverHealthMut("bat-offline").SetOffline()

	tel.Update("charger", telemetry.DerEV, 1000, nil, nil)
	tel.DriverHealthMut("charger").RecordSuccess()

	srv := New(&Deps{
		Tel:        tel,
		Ctrl:       ctrl,
		CtrlMu:     &sync.Mutex{},
		CapMu:      &sync.RWMutex{},
		Capacities: map[string]float64{"bat-online": 10_000, "bat-offline": 10_000},
		CfgMu:      &sync.RWMutex{},
		Cfg:        &config.Config{},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	// Partial known flows do not prove the total PV, battery or household
	// balance. This policy also applies when the config callback is absent.
	for field, want := range map[string]any{
		"grid_w": float64(8000), "ev_w": float64(1000),
		"pv_w": nil, "bat_w": nil, "load_w": float64(10000), "bat_soc": nil,
		"history_quality": "incomplete", "load_quality": "estimated",
	} {
		if resp[field] != want {
			t.Fatalf("%s differs from the qualified live value", field)
		}
	}
	drivers := resp["drivers"].(map[string]any)
	pv := drivers["pv-offline"].(map[string]any)
	if pv["status"] != "offline" || pv["pv_w"] != nil {
		t.Fatal("offline source lost its status or kept a live power value")
	}
}

func TestHandleStatusKeepsFaultedSiteMeterReading(t *testing.T) {
	tel := telemetry.NewStore()
	ctrl := &control.State{SiteMeterDriver: "ferroamp"}

	tel.Update("ferroamp", telemetry.DerMeter, 2400, nil, nil)
	soc := 0.55
	tel.Update("ferroamp", telemetry.DerBattery, -500, &soc, nil)
	tel.RecordDriverSuccess("ferroamp")
	tel.SetDriverDeviceFault("ferroamp", true, "EnergyHub Fault Mode")

	srv := New(&Deps{
		Tel:        tel,
		Ctrl:       ctrl,
		CtrlMu:     &sync.Mutex{},
		CapMu:      &sync.RWMutex{},
		Capacities: map[string]float64{"ferroamp": 10_000},
		CfgMu:      &sync.RWMutex{},
		Cfg:        &config.Config{},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		GridW   float64                   `json:"grid_w"`
		BatW    float64                   `json:"bat_w"`
		LoadW   float64                   `json:"load_w"`
		Drivers map[string]map[string]any `json:"drivers"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.GridW != 2400 {
		t.Fatalf("grid_w = %v, want fresh faulted-device meter reading 2400", resp.GridW)
	}
	// A command fault does not erase fresh meter or battery observations.
	if resp.BatW != -500 {
		t.Fatalf("bat_w = %v, want the measured -500 W", resp.BatW)
	}
	if resp.LoadW != 2900 {
		t.Fatalf("load_w = %v, want 2900 from measured site and battery power", resp.LoadW)
	}
	var raw map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	socGot, _ := raw["bat_soc"].(float64)
	if math.Abs(socGot-0.55) > 1e-9 {
		t.Fatalf("bat_soc = %v, want 0.55 from the faulted battery", raw["bat_soc"])
	}
	if got := resp.Drivers["ferroamp"]["status"]; got != "fault" {
		t.Fatalf("driver status = %v, want fault", got)
	}
}

func TestHandleStatusExposesOffGridMetricsAndSoC(t *testing.T) {
	tel := telemetry.NewStore()
	ctrl := &control.State{SiteMeterDriver: "fox"}
	soc := 0.96
	tel.Update("fox", telemetry.DerMeter, 0, nil, nil)
	tel.Update("fox", telemetry.DerBattery, -1600, &soc, nil)
	tel.RecordDriverSuccess("fox")
	tel.SetDriverDeviceFault("fox", true, "39067=0x0980")
	tel.EmitMetric("fox", "eps_l1_v", 233, "V", "", "")
	tel.EmitMetric("fox", "eps_l1_a", 1.4, "A", "", "")
	tel.EmitMetric("fox", "eps_l1_w", 128, "W", "", "")
	tel.EmitMetric("fox", "eps_w", 1609, "W", "", "")
	tel.EmitMetric("fox", "eps_hz", 50.01, "Hz", "", "")
	tel.EmitMetric("fox", "house_load_w", 1609, "W", "", "")

	srv := New(&Deps{
		Tel:         tel,
		Ctrl:        ctrl,
		CtrlMu:      &sync.Mutex{},
		CapMu:       &sync.RWMutex{},
		Capacities:  map[string]float64{"fox": 10_000},
		CfgMu:       &sync.RWMutex{},
		Cfg:         &config.Config{Drivers: []config.Driver{{Name: "fox", ObserveOnly: true}}},
		OffGridHeld: func() bool { return true },
	})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	socGot, _ := resp["bat_soc"].(float64)
	if math.Abs(socGot-soc) > 1e-9 {
		t.Fatalf("bat_soc = %v, want %v", resp["bat_soc"], soc)
	}
	if resp["control_held"] != "off_grid" || resp["control_authority"] != "inverter" || resp["control_suspended_reason"] != "off_grid" {
		t.Fatalf("authority = held %v authority %v reason %v", resp["control_held"], resp["control_authority"], resp["control_suspended_reason"])
	}
	plan, _ := resp["plan_now"].(map[string]any)
	if plan["status"] != "suspended" || plan["why"] != "off_grid" {
		t.Fatalf("plan_now = %v, want suspended/off_grid", plan)
	}
	drivers := resp["drivers"].(map[string]any)
	fox := drivers["fox"].(map[string]any)
	if fox["status"] == "offline" {
		t.Fatalf("faulted observe-only driver marked offline: %v", fox["status"])
	}
	if fox["observe_only"] != true {
		t.Fatalf("observe_only = %v", fox["observe_only"])
	}
	metrics, _ := fox["metrics"].([]any)
	got := map[string]float64{}
	for _, raw := range metrics {
		m := raw.(map[string]any)
		got[m["name"].(string)] = m["value"].(float64)
	}
	for _, name := range []string{"eps_l1_v", "eps_l1_a", "eps_l1_w", "eps_w", "eps_hz", "house_load_w"} {
		if _, ok := got[name]; !ok {
			t.Fatalf("missing %s in %v", name, got)
		}
	}
	if got["house_load_w"] != 1609 || got["eps_hz"] != 50.01 {
		t.Fatalf("metrics = %v", got)
	}
}

func TestHandleStatusReportsOperatorSurplusCap(t *testing.T) {
	for _, cap := range []float64{0, 0.88} {
		srv := New(&Deps{
			Tel:        telemetry.NewStore(),
			Ctrl:       &control.State{PVSurplusAbsorbSoCCap: cap},
			CtrlMu:     &sync.Mutex{},
			CapMu:      &sync.RWMutex{},
			Capacities: map[string]float64{},
			CfgMu:      &sync.RWMutex{},
			Cfg:        &config.Config{},
		})
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
		var raw map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if got, ok := raw["pv_surplus_absorb_soc_cap"]; !ok || got != cap {
			t.Fatalf("pv_surplus_absorb_soc_cap = %v (sent %v), want %v", got, ok, cap)
		}
	}
}

func TestHandleStatusOmitsWattsWhenSiteMeterIsOffline(t *testing.T) {
	tel := telemetry.NewStore()
	ctrl := &control.State{SiteMeterDriver: "ferroamp"}

	tel.Update("ferroamp", telemetry.DerMeter, 2400, nil, nil)
	soc := 0.55
	tel.Update("ferroamp", telemetry.DerBattery, -500, &soc, nil)
	tel.Update("ferroamp", telemetry.DerPV, -1800, nil, nil)
	tel.RecordDriverSuccess("ferroamp")
	tel.DriverHealthMut("ferroamp").SetOffline()

	srv := New(&Deps{
		Tel:        tel,
		Ctrl:       ctrl,
		CtrlMu:     &sync.Mutex{},
		CapMu:      &sync.RWMutex{},
		Capacities: map[string]float64{"ferroamp": 10_000},
		CfgMu:      &sync.RWMutex{},
		Cfg:        &config.Config{},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}

	var raw map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["grid_w"]; !ok {
		t.Fatal("grid_w key missing; want explicit JSON null, not an omitted field")
	}
	if raw["grid_w"] != nil {
		t.Fatalf("grid_w = %v, want null so the UI cannot draw 0 W balanced", raw["grid_w"])
	}
	if raw["load_w"] != nil {
		t.Fatalf("load_w = %v, want null", raw["load_w"])
	}
	drivers, _ := raw["drivers"].(map[string]any)
	ferroamp, _ := drivers["ferroamp"].(map[string]any)
	if ferroamp["status"] != "offline" {
		t.Fatalf("driver status = %v, want offline", ferroamp["status"])
	}
	if ferroamp["pv_w"] != nil || ferroamp["bat_w"] != nil {
		t.Fatal("offline driver's last values became live observations")
	}
}

func TestHandleV2XPolicyReturnsLiveEnvelope(t *testing.T) {
	tel := telemetry.NewStore()
	tel.Update("meter", telemetry.DerMeter, 1500, nil, nil)
	tel.DriverHealthMut("meter").RecordSuccess()

	soc := 0.72
	v2xData := json.RawMessage(`{
		"connected": true,
		"capacity_wh": 77000,
		"charge_power_max_w": 7000,
		"discharge_power_max_w": 5000
	}`)
	tel.Update("dc2", telemetry.DerV2X, -500, &soc, v2xData)
	tel.DriverHealthMut("dc2").RecordSuccess()

	srv := New(&Deps{
		Tel:    tel,
		Ctrl:   &control.State{SiteMeterDriver: "meter"},
		CtrlMu: &sync.Mutex{},
		CfgMu:  &sync.RWMutex{},
		Cfg: &config.Config{V2X: &config.V2XPolicy{
			Enabled:             true,
			DriverName:          "dc2",
			MinReserveSoC:       0.20,
			MaxChargeW:          6000,
			MaxDischargeW:       4000,
			ExportAllowed:       false,
			GridChargingAllowed: true,
		}},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v2x/policy", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Drivers map[string]struct {
			MinPowerW     float64  `json:"min_power_w"`
			MaxPowerW     float64  `json:"max_power_w"`
			MaxDischargeW float64  `json:"max_discharge_w"`
			Reasons       []string `json:"reasons"`
		} `json:"drivers"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	env, ok := resp.Drivers["dc2"]
	if !ok {
		t.Fatalf("missing dc2 envelope: %+v", resp.Drivers)
	}
	if env.MaxPowerW != 6000 {
		t.Fatalf("max_power_w = %v, want 6000", env.MaxPowerW)
	}
	if env.MaxDischargeW != 1500 || env.MinPowerW != -1500 {
		t.Fatalf("discharge cap = max %v / min %v, want 1500 / -1500", env.MaxDischargeW, env.MinPowerW)
	}
	found := false
	for _, reason := range env.Reasons {
		if reason == "export_limited_to_import" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing export_limited_to_import reason: %+v", env.Reasons)
	}
}

// A non-setpoint V2X action (init / deinit / stop) must never forward a
// caller-supplied power_w to the driver. Regression for the leak where
// action="init" with power_w=9000 sailed past the v2x_set_power-only
// live-telemetry guard and handed the driver an arbitrary setpoint. The
// driver below echoes the power_w it actually received back as a metric;
// we assert it saw 0, not 9000.
func TestHandleV2XCommandForcesZeroPowerForNonSetpointActions(t *testing.T) {
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)

	// Lua driver whose command hook records the power_w it was handed.
	const src = `
function driver_init(config) end
function driver_poll() return 1000 end
function driver_command(action, w, cmd)
  host.emit_metric("last_command_power_w", w)
end
`
	dir := t.TempDir()
	luaPath := filepath.Join(dir, "fake_v2x.lua") // filename contains "v2x"
	if err := os.WriteFile(luaPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write driver: %v", err)
	}
	cfg := config.Driver{Name: "dc2", Lua: luaPath}
	if err := reg.Add(context.Background(), cfg); err != nil {
		t.Fatalf("registry add: %v", err)
	}
	defer reg.ShutdownAll()

	srv := New(&Deps{
		Tel:      tel,
		Registry: reg,
		Cfg:      &config.Config{Drivers: []config.Driver{cfg}},
		CfgMu:    &sync.RWMutex{},
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v2x/command",
		strings.NewReader(`{"action":"init","driver":"dc2","power_w":9000}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}

	// The response must echo the neutralized setpoint, not the 9000 input.
	var resp struct {
		PowerW float64 `json:"power_w"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.PowerW != 0 {
		t.Errorf("response power_w = %v, want 0 (init carries no setpoint)", resp.PowerW)
	}

	// The driver itself must have seen power_w=0. Send is synchronous, so by
	// the time the handler returned the command has been processed and the
	// metric is buffered in the telemetry store.
	var sawZero, sawNine bool
	for _, s := range tel.FlushSamples() {
		if s.Driver == "dc2" && s.Metric == "last_command_power_w" {
			switch s.Value {
			case 0:
				sawZero = true
			case 9000:
				sawNine = true
			}
		}
	}
	if sawNine {
		t.Errorf("driver received power_w=9000 from a non-setpoint action — setpoint leaked")
	}
	if !sawZero {
		t.Errorf("driver did not receive the forced power_w=0 (samples: %+v)", tel.FlushSamples())
	}
}

// A manual V2X setpoint reaches hardware outside the control tick, so it must
// pass the tick's site-dispatch gate: stale site-meter data stops dispatch.
// A stop stays allowed, because it is the standdown.
func TestHandleV2XCommandRefusesSetpointWhileSiteDispatchIsInhibited(t *testing.T) {
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	const src = `
function driver_init(config) end
function driver_poll() return 1000 end
function driver_command(action, w, cmd)
  host.emit_metric("last_command_power_w", w)
end
`
	luaPath := filepath.Join(t.TempDir(), "fake_v2x.lua")
	if err := os.WriteFile(luaPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write driver: %v", err)
	}
	cfg := config.Driver{Name: "dc2", Lua: luaPath}
	if err := reg.Add(context.Background(), cfg); err != nil {
		t.Fatalf("registry add: %v", err)
	}
	defer reg.ShutdownAll()
	tel.Update("dc2", telemetry.DerV2X, 0, nil, nil)
	tel.RecordDriverSuccess("dc2")

	blocked := "site_meter_stale"
	srv := New(&Deps{
		Tel:                 tel,
		Registry:            reg,
		Cfg:                 &config.Config{Drivers: []config.Driver{cfg}},
		CfgMu:               &sync.RWMutex{},
		SiteDispatchBlocked: func() string { return blocked },
	})
	send := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v2x/command", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr
	}
	lastCommand := func() (float64, bool) {
		v, _, ok := tel.LatestMetric("dc2", "last_command_power_w")
		return v, ok
	}

	rr := send(`{"action":"v2x_set_power","driver":"dc2","power_w":-5000}`)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "site_meter_stale") {
		t.Fatalf("setpoint while stale = %d %s, want 409 naming the reason", rr.Code, rr.Body.String())
	}
	if v, ok := lastCommand(); ok {
		t.Fatalf("driver was commanded %v W while site dispatch was inhibited", v)
	}

	if rr := send(`{"action":"v2x_stop","driver":"dc2"}`); rr.Code != http.StatusOK {
		t.Fatalf("stop while stale = %d %s, want 200", rr.Code, rr.Body.String())
	}
	if v, ok := lastCommand(); !ok || v != 0 {
		t.Fatalf("stop reached driver as %v (ok=%v), want 0", v, ok)
	}

	blocked = ""
	if rr := send(`{"action":"v2x_set_power","driver":"dc2","power_w":-5000}`); rr.Code != http.StatusOK {
		t.Fatalf("setpoint while fresh = %d %s, want 200", rr.Code, rr.Body.String())
	}
	if v, ok := lastCommand(); !ok || v != -5000 {
		t.Fatalf("setpoint reached driver as %v (ok=%v), want -5000", v, ok)
	}

	srv.deps.SiteDispatchBlocked = nil
	if rr := send(`{"action":"v2x_set_power","driver":"dc2","power_w":3000}`); rr.Code != http.StatusConflict {
		t.Fatalf("setpoint without a dispatch gate = %d %s, want 409", rr.Code, rr.Body.String())
	}
}

func TestLoadResearchDumpExportsHouseLoadWithEVSplit(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open state: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	ts := now.Add(-time.Hour).UnixMilli()
	js := `{"drivers":{"charger":{"ev_w":300}}}`
	if err := st.RecordHistory(state.HistoryPoint{
		TsMs:   ts,
		GridW:  1300,
		PVW:    -500,
		BatW:   0,
		LoadW:  1800, // legacy whole-site load: grid - bat - pv
		BatSoC: 0.55,
		JSON:   js,
	}); err != nil {
		t.Fatalf("record history: %v", err)
	}

	cfg := &config.Config{
		Fuse:       config.Fuse{MaxAmps: 16, Phases: 3, Voltage: 230},
		Price:      &config.Price{Provider: "none", Zone: "SE3"},
		Loadpoints: []config.Loadpoint{{ID: "ev", DriverName: "charger"}},
	}
	srv := New(&Deps{State: st, Cfg: cfg, Version: "test"})

	req := httptest.NewRequest(http.MethodGet, "/api/research/load/dump?days=1", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}

	files := readTarGz(t, rr.Body.Bytes())
	csv := string(files["timeseries_15m.csv"])
	if !strings.Contains(csv, ",300,0,1500,1800,") {
		t.Fatalf("timeseries does not carry ev_w=300, v2x_w=0, house_load_w=1500, recorded_load_w=1800:\n%s", csv)
	}
	siteJSON := string(files["site.json"])
	if !strings.Contains(siteJSON, `"has_ev": true`) {
		t.Fatalf("site.json does not mark EV presence:\n%s", siteJSON)
	}
}

func readTarGz(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s: %v", hdr.Name, err)
		}
		parts := strings.SplitN(hdr.Name, "/", 2)
		if len(parts) == 2 {
			files[parts[1]] = b
		}
	}
	return files
}

// With no state backing, /api/energy/daily returns an empty payload at
// 200 (the "history is optional" branch). Anything else would break
// dev/test harnesses that run without a DB.
func TestHandleEnergyDailyNoState(t *testing.T) {
	srv := New(&Deps{})
	req := httptest.NewRequest(http.MethodGet, "/api/energy/daily?days=7", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("nil state: got %d, want 200", rr.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v (body: %s)", err, rr.Body.String())
	}
	days, ok := body["days"].([]any)
	if !ok {
		t.Fatalf("missing days array: %#v", body)
	}
	if len(days) != 0 {
		t.Fatalf("expected empty days, got %d entries", len(days))
	}
}

// An empty history DB must still return N pre-seeded day buckets with
// zero-valued fields — that's what lets the UI distinguish "no data
// yet" (zeros) from a backend failure (500).
func TestHandleEnergyDailyEmptyDBReturnsZeroedDays(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := New(&Deps{State: st})

	req := httptest.NewRequest(http.MethodGet, "/api/energy/daily?days=5", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body struct {
		Days []map[string]any `json:"days"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body.Days) != 5 {
		t.Fatalf("want 5 day buckets, got %d", len(body.Days))
	}
	for i, d := range body.Days {
		if d["day"] == "" {
			t.Errorf("day[%d] missing date", i)
		}
		for _, f := range []string{"import_wh", "export_wh", "pv_wh", "bat_charged_wh", "bat_discharged_wh", "load_wh"} {
			if v, _ := d[f].(float64); v != 0 {
				t.Errorf("day[%d].%s = %v, want 0", i, f, v)
			}
		}
	}
}

// Dropping real history into a few buckets and confirming the
// integration math lands the expected Wh in the expected day buckets.
// This is the site-convention regression net: any future sign flip
// inside the driver layer will show up here.
func TestHandleEnergyDailyBucketsByLocalDay(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// Drop two samples inside today, separated by a short gap, both
	// strictly between todayMidnight and now. The two-sample slice
	// integrates to GridW * gap Wh of import. Keep the gap under
	// maxCostIntegrationGap so a long hole is not treated as energy.
	now := time.Now()
	loc := now.Location()
	todayMidnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	elapsed := now.Sub(todayMidnight)
	if elapsed < 15*time.Minute {
		t.Skip("too close to local midnight; skipping bucket test")
	}
	gap := 5 * time.Minute
	t1 := now.Add(-time.Minute)
	t0 := t1.Add(-gap)
	if t0.Before(todayMidnight) {
		t.Skip("too close to local midnight; skipping bucket test")
	}
	gapHours := gap.Seconds() / 3600.0
	expectedImport := 1000.0 * gapHours
	for _, p := range []state.HistoryPoint{
		{TsMs: t0.UnixMilli(), GridW: 1000},
		{TsMs: t1.UnixMilli(), GridW: 1000},
	} {
		if err := st.RecordHistory(p); err != nil {
			t.Fatalf("RecordHistory: %v", err)
		}
	}

	srv := New(&Deps{State: st})
	req := httptest.NewRequest(http.MethodGet, "/api/energy/daily?days=3", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body struct {
		Days []map[string]any `json:"days"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body.Days) != 3 {
		t.Fatalf("want 3 buckets, got %d", len(body.Days))
	}
	// Today is the last entry; the earlier two must be zero.
	for i, d := range body.Days[:2] {
		if v, _ := d["import_wh"].(float64); v != 0 {
			t.Errorf("day[%d].import_wh = %v, want 0 (older bucket should be empty)", i, v)
		}
	}
	todayImport, _ := body.Days[2]["import_wh"].(float64)
	// Allow 1% slop: SQLite ms-precision vs Go's time.Sub can differ.
	tolerance := 0.01 * expectedImport
	if tolerance < 1 {
		tolerance = 1
	}
	if diff := todayImport - expectedImport; diff < -tolerance || diff > tolerance {
		t.Errorf("today import_wh = %v, want ~%v (gap=%v)", todayImport, expectedImport, gap)
	}
}

func TestCurrentGridEnergySlotUsesFixedQuarterWindow(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Date(2026, 5, 23, 14, 7, 0, 0, time.Local)
	slotStart := time.Date(2026, 5, 23, 14, 0, 0, 0, time.Local)
	if err := st.RecordHistory(state.HistoryPoint{TsMs: slotStart.Add(time.Minute).UnixMilli(), GridW: 1200}); err != nil {
		t.Fatalf("RecordHistory import: %v", err)
	}
	if err := st.RecordHistory(state.HistoryPoint{TsMs: slotStart.Add(4 * time.Minute).UnixMilli(), GridW: 1200}); err != nil {
		t.Fatalf("RecordHistory import 2: %v", err)
	}
	if err := st.RecordHistory(state.HistoryPoint{TsMs: slotStart.Add(6 * time.Minute).UnixMilli(), GridW: -600}); err != nil {
		t.Fatalf("RecordHistory export: %v", err)
	}
	// Previous-slot noise must not leak into the current 14:00-14:15 bucket.
	if err := st.RecordHistory(state.HistoryPoint{TsMs: slotStart.Add(-time.Minute).UnixMilli(), GridW: 9000}); err != nil {
		t.Fatalf("RecordHistory previous slot: %v", err)
	}

	got, err := currentGridEnergySlot(st, now)
	if err != nil {
		t.Fatalf("currentGridEnergySlot: %v", err)
	}
	if got["slot_start_ms"].(int64) != slotStart.UnixMilli() {
		t.Fatalf("slot_start_ms = %v, want %v", got["slot_start_ms"], slotStart.UnixMilli())
	}
	if got["slot_end_ms"].(int64) != slotStart.Add(15*time.Minute).UnixMilli() {
		t.Fatalf("slot_end_ms = %v, want %v", got["slot_end_ms"], slotStart.Add(15*time.Minute).UnixMilli())
	}
	// DailyEnergy uses the current row's grid_w over (prev_ts, ts]:
	// +1200 W for 3 min = 60 Wh, then -600 W for 2 min = 20 Wh export.
	if math.Abs(got["import_wh"].(float64)-60) > 0.01 {
		t.Fatalf("import_wh = %v, want 60", got["import_wh"])
	}
	if math.Abs(got["export_wh"].(float64)-20) > 0.01 {
		t.Fatalf("export_wh = %v, want 20", got["export_wh"])
	}
	if math.Abs(got["net_wh"].(float64)-40) > 0.01 {
		t.Fatalf("net_wh = %v, want 40", got["net_wh"])
	}
}

// Closing the state store mid-flight turns LoadHistory into an error
// path. The old handler silently returned zeroed days (indistinguishable
// from a real 0 kWh day); the new handler returns 500 so operators see
// the failure.
func TestHandleEnergyDailyReturns500OnDBError(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	_ = st.Close() // force subsequent LoadHistory to fail
	srv := New(&Deps{State: st})

	req := httptest.NewRequest(http.MethodGet, "/api/energy/daily?days=3", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500 (body: %s)", rr.Code, rr.Body.String())
	}
}

// days= parsing: garbage/0/negative fall through to default 7; >90 caps.
// Mirrors the silent-default convention used by parseRange elsewhere.
func TestHandleEnergyDailyDaysClamping(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := New(&Deps{State: st})

	cases := []struct {
		q    string
		want int
	}{
		{"", 7},
		{"abc", 7},
		{"-5", 7},
		{"0", 7},
		{"14", 14},
		{"150", 90},
	}
	for _, tc := range cases {
		t.Run(tc.q, func(t *testing.T) {
			url := "/api/energy/daily"
			if tc.q != "" {
				url += "?days=" + tc.q
			}
			req := httptest.NewRequest(http.MethodGet, url, nil)
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("q=%q: got %d, want 200", tc.q, rr.Code)
			}
			var body struct {
				Days []map[string]any `json:"days"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatalf("q=%q: invalid json: %v", tc.q, err)
			}
			if len(body.Days) != tc.want {
				t.Fatalf("q=%q: got %d days, want %d", tc.q, len(body.Days), tc.want)
			}
		})
	}
}

// The API must accept passive_arbitrage and propagate the corresponding
// mpc.Mode to the planner service.
func TestHandleSetModeAcceptsPassiveArbitrage(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctrl := control.NewState(0, 50, "meter")
	srv := New(&Deps{
		Ctrl:   ctrl,
		CtrlMu: &sync.Mutex{},
		State:  st,
		CfgMu:  &sync.RWMutex{},
		Cfg:    &config.Config{},
	})

	req := httptest.NewRequest(http.MethodPost, "/api/mode",
		strings.NewReader(`{"mode":"planner_passive_arbitrage"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if ctrl.Mode != control.ModePlannerPassiveArbitrage {
		t.Errorf("ctrl.Mode = %q, want %q", ctrl.Mode, control.ModePlannerPassiveArbitrage)
	}
	if !ctrl.Mode.IsPlannerMode() {
		t.Errorf("passive_arbitrage must register as a planner mode for the dispatch energy-path")
	}
}

// Priority mode held every battery at its measured power, because nothing set
// its battery order: a battery discharging when the load dropped kept
// discharging into export. Weighted was an equal split under another name.
// Both were removed, so the API must refuse them rather than run them. The
// removed planner modes have a replacement, and the refusal names it. The API
// does not switch to it unasked: planner_self never charged from the grid.
func TestHandleSetModeRefusesRemovedModes(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for mode, instead := range map[string]string{
		"priority": "", "weighted": "",
		"planner_self":  string(control.ModePlannerPassiveArbitrage),
		"planner_cheap": string(control.ModePlannerPassiveArbitrage),
	} {
		t.Run(mode, func(t *testing.T) {
			ctrl := control.NewState(0, 50, "meter")
			srv := New(&Deps{
				Ctrl:   ctrl,
				CtrlMu: &sync.Mutex{},
				State:  st,
				CfgMu:  &sync.RWMutex{},
				Cfg:    &config.Config{},
			})

			req := httptest.NewRequest(http.MethodPost, "/api/mode",
				strings.NewReader(`{"mode":"`+mode+`"}`))
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body: %s", rr.Code, rr.Body.String())
			}
			if body := rr.Body.String(); !strings.Contains(body, mode) || !strings.Contains(body, instead) {
				t.Errorf("refusal %s does not name %q and %q", body, mode, instead)
			}
			if ctrl.Mode != control.ModeSelfConsumption {
				t.Errorf("ctrl.Mode = %q after a refused mode, want self_consumption", ctrl.Mode)
			}
			if stored, ok := st.LoadConfig("mode"); ok {
				t.Errorf("a refused mode was persisted as %q", stored)
			}
		})
	}
}

// 2026-05-24 evening regression: PI integrator state carried across an
// operator mode switch, so the new mode inherited a saturated integral
// from the previous mode's stuck-import accumulation and commanded
// wrong-direction battery moves for minutes after the switch (overnight
// the fleet drained to 7 %). Mode change is a discrete event; the PI
// integral has no meaning under the new control regime.
func TestHandleSetModeResetsPIIntegral(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctrl := control.NewState(0, 50, "meter")
	ctrl.Mode = control.ModeSelfConsumption
	// Wind PI integral to near saturation under a sustained positive
	// measurement (PI's internal err = setpoint - measurement = negative,
	// so integral drives negative).
	for i := 0; i < 200; i++ {
		ctrl.PI.Update(700)
	}
	if ctrl.PI.Integral() > -2900 {
		t.Fatalf("setup: expected integral pinned near -3000, got %f", ctrl.PI.Integral())
	}

	srv := New(&Deps{
		Ctrl:   ctrl,
		CtrlMu: &sync.Mutex{},
		State:  st,
		CfgMu:  &sync.RWMutex{},
		Cfg:    &config.Config{},
	})

	req := httptest.NewRequest(http.MethodPost, "/api/mode",
		strings.NewReader(`{"mode":"self_consumption"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if got := ctrl.PI.Integral(); got != 0 {
		t.Errorf("PI integral after mode change = %f, want 0 (mode change must clear PI state)", got)
	}
}
