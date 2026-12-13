package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// fakeForces stands in for drivers.Registry's forced-charge set.
type fakeForces struct {
	mu     sync.Mutex
	held   *atomic.Bool
	forced map[string]bool
	asked  int
}

func (f *fakeForces) ForceOffGrid(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if !f.held.Load() {
		return errors.New("not off grid")
	}
	f.forced[name] = true
	return nil
}

func (f *fakeForces) EndOffGridForce(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.forced, name)
}

func (f *fakeForces) OffGridForced(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held.Load() && f.forced[name]
}

func (f *fakeForces) OffGridForcedDrivers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for name := range f.forced {
		out = append(out, name)
	}
	return out
}

type offGridEVSite struct {
	srv    *Server
	held   *atomic.Bool
	gate   *atomic.Value
	forces *fakeForces
	ctrl   *loadpoint.Controller
	mu     sync.Mutex
	sent   []string
}

func newOffGridEVSite(t *testing.T) *offGridEVSite {
	t.Helper()
	tel := telemetry.NewStore()
	tel.Update("easee", telemetry.DerEV, 0, nil, nil)
	mgr := loadpoint.NewManager()
	mgr.Load([]loadpoint.Config{{ID: "garage", DriverName: "easee", MinChargeW: 1380, MaxChargeW: 11000}})
	site := &offGridEVSite{held: &atomic.Bool{}, gate: &atomic.Value{}}
	site.held.Store(true)
	site.gate.Store("off_grid")
	site.forces = &fakeForces{held: site.held, forced: map[string]bool{}}
	site.ctrl = loadpoint.NewController(mgr, nil, nil, nil)
	site.srv = New(&Deps{
		Tel:           tel,
		Loadpoints:    mgr,
		LoadpointCtrl: site.ctrl,
		OffGridHeld:   site.held.Load,
		OffGridForce:  site.forces,
		SiteDispatchBlocked: func() string {
			if !site.held.Load() {
				return ""
			}
			return site.gate.Load().(string)
		},
		EVSend: func(_ context.Context, _ string, payload []byte) error {
			site.mu.Lock()
			site.sent = append(site.sent, string(payload))
			site.mu.Unlock()
			return nil
		},
	})
	return site
}

func (s *offGridEVSite) post(t *testing.T, body string) (int, map[string]string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/ev/command", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.srv.Handler().ServeHTTP(rr, req)
	var out map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func (s *offGridEVSite) sentCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

// Off grid a manual start is refused unless the operator forces it. The
// force covers that one charger, installs the ordinary Start hold and says
// why it charges. Pause ends it, flag or not.
func TestEVCommandOffGridNeedsTheForceFlag(t *testing.T) {
	site := newOffGridEVSite(t)
	code, body := site.post(t, `{"action":"ev_start","driver":"easee"}`)
	if code != http.StatusConflict || body["reason"] != "off_grid" || site.sentCount() != 0 || len(site.forces.forced) != 0 {
		t.Fatalf("start without flag = %d %v, sent %d", code, body, site.sentCount())
	}
	code, body = site.post(t, `{"action":"ev_set_current","driver":"easee","force_off_grid":true}`)
	if code != http.StatusConflict || body["reason"] != "off_grid" {
		t.Fatalf("forced set_current = %d %v", code, body)
	}
	code, body = site.post(t, `{"action":"ev_start","driver":"easee","force_off_grid":true}`)
	if code != http.StatusOK || body["reason"] != "off_grid_forced" {
		t.Fatalf("forced start = %d %v", code, body)
	}
	if !site.forces.OffGridForced("easee") || site.sentCount() != 1 {
		t.Fatalf("force not recorded or not sent: %v, sent %d", site.forces.forced, site.sentCount())
	}
	if h, held := site.ctrl.GetManualHold("garage", time.Now()); !held || h.PowerW != 11000 {
		t.Fatalf("forced start installed no hold: %+v %v", h, held)
	}
	code, _ = site.post(t, `{"action":"ev_pause","driver":"easee"}`)
	if code != http.StatusOK || site.forces.OffGridForced("easee") {
		t.Fatalf("pause of a forced charger = %d, forced %v", code, site.forces.forced)
	}
}

// A stale meter during the island keeps its own reason: the fuse clamps a
// forced charge needs are blind without it.
func TestEVForceOffGridWaitsForAFreshMeter(t *testing.T) {
	site := newOffGridEVSite(t)
	site.gate.Store("site_meter_stale")
	code, body := site.post(t, `{"action":"ev_start","driver":"easee","force_off_grid":true}`)
	if code != http.StatusConflict || body["reason"] != "site_meter_stale" || len(site.forces.forced) != 0 {
		t.Fatalf("forced start with a stale meter = %d %v", code, body)
	}
}

// On grid the flag changes nothing: no force, the ordinary start.
func TestEVForceOffGridIsIgnoredOnGrid(t *testing.T) {
	site := newOffGridEVSite(t)
	site.held.Store(false)
	code, body := site.post(t, `{"action":"ev_start","driver":"easee","force_off_grid":true}`)
	if code != http.StatusOK || body["reason"] != "" || site.forces.asked != 0 || site.sentCount() != 1 {
		t.Fatalf("on grid = %d %v, force asked %d", code, body, site.forces.asked)
	}
}

func TestStatusListsForcedChargersOffGrid(t *testing.T) {
	held := &atomic.Bool{}
	held.Store(true)
	forces := &fakeForces{held: held, forced: map[string]bool{"easee": true}}
	tel := telemetry.NewStore()
	srv := New(&Deps{Tel: tel, Ctrl: &control.State{}, CtrlMu: &sync.Mutex{}, CapMu: &sync.RWMutex{}, CfgMu: &sync.RWMutex{}, Cfg: &config.Config{},
		OffGridHeld: held.Load, OffGridForce: forces})
	status := func() map[string]any {
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d %s", rr.Code, rr.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}
	resp := status()
	forced, _ := resp["off_grid_forced"].([]any)
	if len(forced) != 1 || forced[0] != "easee" {
		t.Fatalf("off_grid_forced = %v", resp["off_grid_forced"])
	}
	// A forced charge does not mask the island.
	if resp["control_authority"] != "inverter" || resp["control_suspended_reason"] != "off_grid" {
		t.Fatalf("authority %v, reason %v", resp["control_authority"], resp["control_suspended_reason"])
	}
	held.Store(false)
	if resp := status(); resp["off_grid_forced"] != nil || resp["control_authority"] != "ftw" {
		t.Fatalf("on grid: forced %v authority %v", resp["off_grid_forced"], resp["control_authority"])
	}
}

// The manual V2X command off grid: refused without the flag, a forced charge
// with it, never a forced discharge. The stop of a forced driver needs no
// flag and ends the force. The registry enforces the same rule.
func TestV2XCommandOffGridNeedsTheForceFlag(t *testing.T) {
	held := &atomic.Bool{}
	held.Store(true)
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	reg.ActuationHeld = held.Load
	luaPath := filepath.Join(t.TempDir(), "fake_v2x.lua")
	if err := os.WriteFile(luaPath, []byte(`
function driver_init(config) end
function driver_poll() return 1000 end
function driver_command(action, w, cmd)
  host.emit_metric("last_command_power_w", w)
end
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Driver{Name: "dc2", Lua: luaPath}
	if err := reg.Add(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	defer reg.ShutdownAll()
	tel.Update("dc2", telemetry.DerV2X, 0, nil, nil)
	tel.RecordDriverSuccess("dc2")
	srv := New(&Deps{
		Tel: tel, Registry: reg, Cfg: &config.Config{Drivers: []config.Driver{cfg}}, CfgMu: &sync.RWMutex{},
		OffGridHeld: held.Load, OffGridForce: reg,
		SiteDispatchBlocked: func() string {
			if held.Load() {
				return "off_grid"
			}
			return ""
		},
	})
	send := func(body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v2x/command", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr.Code, rr.Body.String()
	}
	last := func() (float64, bool) {
		v, _, ok := tel.LatestMetric("dc2", "last_command_power_w")
		return v, ok
	}

	logs := captureLogs(t)
	if code, body := send(`{"action":"v2x_set_power","driver":"dc2","power_w":3000}`); code != http.StatusConflict || !strings.Contains(body, `"off_grid"`) || strings.Contains(body, "warning") {
		t.Fatalf("without flag = %d %s", code, body)
	}
	if code, body := send(`{"action":"v2x_set_power","driver":"dc2","power_w":-3000,"force_off_grid":true}`); code != http.StatusConflict || strings.Contains(body, "warning") {
		t.Fatalf("forced discharge = %d %s", code, body)
	}
	if strings.Contains(logs.String(), "forced a V2X charge") {
		t.Fatalf("a refused command logged the warning: %s", logs.String())
	}
	if _, ok := last(); ok {
		t.Fatal("a refused command reached the driver")
	}
	code, raw := send(`{"action":"v2x_set_power","driver":"dc2","power_w":3000,"force_off_grid":true}`)
	var forcedResp map[string]any
	_ = json.Unmarshal([]byte(raw), &forcedResp)
	if code != http.StatusOK || forcedResp["reason"] != "off_grid_forced" || forcedResp["warning"] != offGridForceWarning {
		t.Fatalf("forced charge = %d %s", code, raw)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "forced a V2X charge") || !strings.Contains(logs.String(), "take the risk") {
		t.Fatalf("forced charge logged no warning: %s", logs.String())
	}
	logs.Reset()
	if v, ok := last(); !ok || v != 3000 || !reg.OffGridForced("dc2") {
		t.Fatalf("forced charge reached driver as %v (ok=%v), forced %v", v, ok, reg.OffGridForced("dc2"))
	}
	if code, body := send(`{"action":"v2x_stop","driver":"dc2"}`); code != http.StatusOK || strings.Contains(body, "warning") {
		t.Fatalf("stop of a forced driver = %d %s", code, body)
	}
	if v, _ := last(); v != 0 || reg.OffGridForced("dc2") {
		t.Fatalf("stop: driver at %v, forced %v", v, reg.OffGridForced("dc2"))
	}

	// On grid the flag is ignored: the ordinary setpoint, no force.
	held.Store(false)
	if code, body := send(`{"action":"v2x_set_power","driver":"dc2","power_w":2000,"force_off_grid":true}`); code != http.StatusOK || strings.Contains(body, "off_grid_forced") || strings.Contains(body, "warning") {
		t.Fatalf("on grid = %d %s", code, body)
	}
	if strings.Contains(logs.String(), "forced a V2X charge") {
		t.Fatalf("stop or on-grid command logged the warning: %s", logs.String())
	}
	held.Store(true)
	if reg.OffGridForced("dc2") {
		t.Fatal("an on-grid command left a force")
	}
}

// A forced charger follows FTW; every other device off grid is not
// controlled. Both carry their own reason to the owner.
func TestControlStatusOffGridReasons(t *testing.T) {
	for reason, want := range map[string]string{"off_grid": "not_controlled", "off_grid_forced": "following"} {
		tier := 1
		f := &ControlFeedback{Reason: reason, VerificationTier: &tier}
		setControlStatus(f)
		if f.Status != want || f.Severity != "info" {
			t.Errorf("%s: status %q severity %q, want %q info", reason, f.Status, f.Severity, want)
		}
	}
}

// captureLogs swaps the default logger for one that writes to a buffer.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

// The risk warning goes out only with a forced charge: in the response's
// warning field and in a warning log line. A refused command, a pause, a
// stale meter or the flag on grid carries no warning.
func TestEVForceOffGridWarnsOnlyWhenForced(t *testing.T) {
	logs := captureLogs(t)
	site := newOffGridEVSite(t)
	noWarning := func(what string, body map[string]string) {
		t.Helper()
		if _, ok := body["warning"]; ok {
			t.Fatalf("%s carries a warning: %v", what, body)
		}
		if strings.Contains(logs.String(), "forced a charge") {
			t.Fatalf("%s logged a forced-charge warning: %s", what, logs.String())
		}
	}
	_, body := site.post(t, `{"action":"ev_start","driver":"easee"}`)
	noWarning("start without flag", body)
	site.gate.Store("site_meter_stale")
	_, body = site.post(t, `{"action":"ev_start","driver":"easee","force_off_grid":true}`)
	noWarning("forced start with a stale meter", body)
	site.gate.Store("off_grid")
	site.held.Store(false)
	_, body = site.post(t, `{"action":"ev_start","driver":"easee","force_off_grid":true}`)
	noWarning("flag on grid", body)
	site.held.Store(true)

	code, body := site.post(t, `{"action":"ev_start","driver":"easee","force_off_grid":true}`)
	if code != http.StatusOK || body["warning"] != offGridForceWarning {
		t.Fatalf("forced start = %d %v", code, body)
	}
	for _, want := range []string{"level=WARN", "forced a charge", "maximum output", "take the risk"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log lacks %q: %s", want, logs.String())
		}
	}
	logs.Reset()
	_, body = site.post(t, `{"action":"ev_pause","driver":"easee"}`)
	noWarning("pause of a forced charger", body)
}

func TestOffGridForceWarningNamesTheRisk(t *testing.T) {
	for _, want := range []string{"maximum output", "off the grid", "take the risk", "overload the inverter", "battery"} {
		if !strings.Contains(offGridForceWarning, want) {
			t.Errorf("warning lacks %q: %s", want, offGridForceWarning)
		}
	}
}
