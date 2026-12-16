package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
)

const planReadOnlyLua = `DRIVER = {
  host_api_min = 1,
  host_api_max = 1,
  id           = "onlyread",
  name         = "Only read",
  manufacturer = "Readers",
  version      = "1.0.0",
  protocols    = { "modbus" },
  capabilities = { "meter", "battery" },
  read_only    = true,
}
`

// planServer is a home as the phone's first setup leaves it: measuring only,
// with a hybrid inverter that also measures the home, and no fuse, price or
// battery size. ready answers for the meter; restarts counts them.
func planServer(t *testing.T, ready func(*config.Config) error) (*Server, *atomic.Int32) {
	t.Helper()
	s := discoveryServer(t, nil)
	if err := os.WriteFile(filepath.Join(s.deps.DriverDir, "onlyread.lua"), []byte(planReadOnlyLua), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := *s.deps.Cfg
	cfg.Setup = &config.Setup{MeasurementOnly: true}
	cfg.Fuse = config.Fuse{MaxAmps: 0, Phases: 3, Voltage: 230}
	catalog, _ := s.driverCatalogEntries()
	entry, ok := catalogEntryByFilename(catalog, "sunwise.lua")
	if !ok {
		t.Fatal("no driver")
	}
	inverter := newModbusDriver(entry, "192.168.1.65", 502)
	inverter.IsSiteMeter = true
	cfg.Drivers = []config.Driver{inverter}
	if err := s.deps.SaveConfig(s.deps.ConfigPath, &cfg); err != nil {
		t.Fatal(err)
	}
	*s.deps.Cfg = cfg
	restarts := &atomic.Int32{}
	s.deps.Restart = func(context.Context) error { restarts.Add(1); return nil }
	s.deps.SetupRuntimeMeasurementOnly = func() bool { return true }
	s.deps.SetupMeterIdentity = func(name string) (string, bool) { return "serial-1", name == inverter.Name }
	s.deps.SetupControlReady = ready
	s.planSetupPatience = 400 * time.Millisecond
	return s, restarts
}

// planCfg is the live settings, read as the box reads them.
func planCfg(s *Server) *config.Config {
	s.deps.CfgMu.RLock()
	defer s.deps.CfgMu.RUnlock()
	c := *s.deps.Cfg
	return &c
}

func planAnswers() map[string]any {
	return map[string]any{"price_zone": "SE3", "fuse_a": 20, "phases": 3, "batteries": map[string]any{"sunwise": 9600}, "confirmed": true}
}

func planState(t *testing.T, s *Server, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w, got := setupCall(t, s, http.MethodGet, "/api/setup/plan", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if got["state"] == want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %v, want %s: %s", got["state"], want, w.Body.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAHomeFromThePhoneIsOfferedItsBatteryToPlan(t *testing.T) {
	s, _ := planServer(t, nil)
	got := planState(t, s, planSetupOff)
	devices, _ := got["devices"].([]any)
	if len(devices) != 1 || got["site_meter"] != true || got["fuse_a"] != float64(0) || got["price_zone"] != "" {
		t.Fatalf("%+v", got)
	}
	if d := devices[0].(map[string]any); d["driver"] != "sunwise" || d["name"] != "Sunwise hybrid" || d["capacity_wh"] != float64(0) {
		t.Fatalf("%+v", d)
	}
}

func TestABatteryThatIsOnlyReadIsNothingToPlan(t *testing.T) {
	s, _ := planServer(t, nil)
	catalog, _ := s.driverCatalogEntries()
	for name, change := range map[string]func(*config.Driver){
		"a driver that only reads": func(d *config.Driver) {
			entry, _ := catalogEntryByFilename(catalog, "onlyread.lua")
			d.Lua = entry.Path
		},
		"a meter": func(d *config.Driver) {
			entry, _ := catalogEntryByFilename(catalog, "gridmeter.lua")
			d.Lua = entry.Path
		},
		"one kept for its readings": func(d *config.Driver) { d.BatteryTelemetryOnly = true },
		"one only observed":         func(d *config.Driver) { d.ObserveOnly = true },
		"one turned off":            func(d *config.Driver) { d.Disabled = true },
	} {
		before := s.deps.Cfg.Drivers[0]
		change(&s.deps.Cfg.Drivers[0])
		w, got := setupCall(t, s, http.MethodGet, "/api/setup/plan", nil)
		if devices, _ := got["devices"].([]any); len(devices) != 0 {
			t.Fatalf("%s: %s", name, w.Body.String())
		}
		s.deps.Cfg.Drivers[0] = before
	}
}

func TestTheOwnerTurnsOnThePlan(t *testing.T) {
	var tries atomic.Int32
	s, restarts := planServer(t, nil)
	s.deps.SetupControlReady = func(c *config.Config) error {
		// The first tries: the driver is starting again with the battery's size.
		if tries.Add(1) < 3 {
			return errors.New("save and measure the selected site meter before enabling control")
		}
		if c.Drivers[0].BatteryCapacityWh != 9600 || planCfg(s).Drivers[0].BatteryCapacityWh != 9600 {
			t.Errorf("control turned on before the battery's size was saved and measured with: %+v", c.Drivers[0])
		}
		return nil
	}
	w, got := setupCall(t, s, http.MethodPost, "/api/setup/plan", planAnswers())
	if w.Code != http.StatusAccepted || got["state"] != planSetupWorking {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if !planCfg(s).MeasurementOnly() {
		t.Fatal("control was on before the meter answered")
	}
	deadline := time.Now().Add(5 * time.Second)
	for restarts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if restarts.Load() != 1 {
		t.Fatalf("%d restarts", restarts.Load())
	}
	c := planCfg(s)
	if c.MeasurementOnly() || !c.Setup.ConnectionConfirmed || !c.Setup.EquipmentReviewed || c.Setup.MeterIdentity != "serial-1" || c.Setup.ConnectionDigest != c.SetupConnectionDigest() {
		t.Fatalf("setup %+v", c.Setup)
	}
	if c.Fuse.MaxAmps != 20 || c.Fuse.Phases != 3 || c.Fuse.Voltage != 230 {
		t.Fatalf("fuse %+v", c.Fuse)
	}
	if c.Price == nil || c.Price.Provider != "sourceful" || c.Price.Zone != "SE3" || c.Price.Currency != "SEK" {
		t.Fatalf("price %+v", c.Price)
	}
	if c.Planner == nil || !c.Planner.Enabled || c.Planner.BatteryExport != "not_allowed" {
		t.Fatalf("planner %+v", c.Planner)
	}
	if mode, _ := s.deps.State.LoadConfig("mode"); mode != "planner_passive_arbitrage" {
		t.Fatalf("mode %q", mode)
	}
	// Until the new process runs, the box still only measures, and says so.
	planState(t, s, planSetupWorking)
	s.deps.SetupRuntimeMeasurementOnly = func() bool { return false }
	planState(t, s, planSetupOn)
	if w, _ := setupCall(t, s, http.MethodPost, "/api/setup/plan", planAnswers()); w.Code != http.StatusConflict {
		t.Fatalf("a second time: %d", w.Code)
	}
}

func TestAMeterThatDoesNotAnswerLeavesTheBoxMeasuring(t *testing.T) {
	s, restarts := planServer(t, func(*config.Config) error { return errors.New("the meter is quiet") })
	setupCall(t, s, http.MethodPost, "/api/setup/plan", planAnswers())
	got := planState(t, s, planSetupFailed)
	if got["code"] != planSetupErrMeter || got["error"] != "the meter is quiet" {
		t.Fatalf("%+v", got)
	}
	// The answers are kept for the next try; nothing else happened.
	if !planCfg(s).MeasurementOnly() || restarts.Load() != 0 || got["fuse_a"] != float64(20) || got["price_zone"] != "SE3" {
		t.Fatalf("%+v, %d restarts", got, restarts.Load())
	}
	if mode, stored := s.deps.State.LoadConfig("mode"); stored {
		t.Fatalf("mode %q", mode)
	}
	s.deps.SetupControlReady = func(*config.Config) error { return nil }
	if w, _ := setupCall(t, s, http.MethodPost, "/api/setup/plan", planAnswers()); w.Code != http.StatusAccepted {
		t.Fatalf("again: %d", w.Code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for planCfg(s).MeasurementOnly() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if planCfg(s).MeasurementOnly() {
		t.Fatal("the second try did not turn control on")
	}
}

// A driver that has just started answers for its address until it has read the
// serial number. The yes must not be bound to that.
func TestThePlanWaitsForTheMetersOwnIdentity(t *testing.T) {
	for name, c := range map[string]struct {
		ids  []string // one per look; the last one stays
		want string
	}{
		"the same device again":      {[]string{"serial-1", "ep:502", "ep:502", "serial-1"}, "serial-1"},
		"a name that only now is on": {[]string{"ep:502", "", "ep:503", "serial-1"}, "serial-1"},
	} {
		t.Run(name, func(t *testing.T) {
			s, restarts := planServer(t, func(*config.Config) error { return nil })
			var looks atomic.Int32
			s.deps.SetupMeterIdentity = func(string) (string, bool) {
				id := c.ids[min(int(looks.Add(1))-1, len(c.ids)-1)]
				return id, id != ""
			}
			setupCall(t, s, http.MethodPost, "/api/setup/plan", planAnswers())
			deadline := time.Now().Add(5 * time.Second)
			for restarts.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := planCfg(s).Setup.MeterIdentity; got != c.want {
				t.Fatalf("bound to %q, want %q", got, c.want)
			}
		})
	}
}

func TestAnswersAHomeCannotHaveAreRefused(t *testing.T) {
	s, restarts := planServer(t, func(*config.Config) error { return nil })
	revision := s.deps.Cfg.Revision
	for name, change := range map[string]func(map[string]any){
		"no yes":              func(m map[string]any) { m["confirmed"] = false },
		"no fuse":             func(m map[string]any) { m["fuse_a"] = 0 },
		"a fuse too large":    func(m map[string]any) { m["fuse_a"] = 101 },
		"two phases":          func(m map[string]any) { m["phases"] = 2 },
		"no battery size":     func(m map[string]any) { m["batteries"] = map[string]any{} },
		"watt-hours as kWh":   func(m map[string]any) { m["batteries"] = map[string]any{"sunwise": 9.6} },
		"an unknown battery":  func(m map[string]any) { m["batteries"] = map[string]any{"sunwise": 9600, "other": 9600} },
		"an unknown area":     func(m map[string]any) { m["price_zone"] = "SE9" },
		"a field of no route": func(m map[string]any) { m["mode"] = "idle" },
	} {
		body := planAnswers()
		change(body)
		if w, _ := setupCall(t, s, http.MethodPost, "/api/setup/plan", body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if s.deps.Cfg.Revision != revision || restarts.Load() != 0 {
		t.Fatal("a refused answer changed the box")
	}
}

func TestAHomeOutsideTheAreasPlansWithoutPrices(t *testing.T) {
	s, _ := planServer(t, func(*config.Config) error { return nil })
	body := planAnswers()
	body["price_zone"] = ""
	if w, _ := setupCall(t, s, http.MethodPost, "/api/setup/plan", body); w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if s.deps.Cfg.Price != nil {
		t.Fatalf("a price area nobody chose: %+v", s.deps.Cfg.Price)
	}
}

func TestThePlanNeedsAMeterAndABattery(t *testing.T) {
	s, _ := planServer(t, func(*config.Config) error { return nil })
	s.deps.Cfg.Drivers[0].BatteryTelemetryOnly = true
	if w, _ := setupCall(t, s, http.MethodPost, "/api/setup/plan", planAnswers()); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no battery: %d", w.Code)
	}
	s.deps.Cfg.Drivers[0].BatteryTelemetryOnly = false
	s.deps.Cfg.Drivers[0].IsSiteMeter = false
	if w, _ := setupCall(t, s, http.MethodPost, "/api/setup/plan", planAnswers()); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no meter: %d", w.Code)
	}
}

func TestOnlyTurningThePlanOnAsksForAFreshFaceID(t *testing.T) {
	s, _ := planServer(t, nil)
	for route, noStepUp := range map[string]bool{"GET /api/setup/plan": true, "POST /api/setup/plan": false} {
		if mark, ok := s.marks[route]; !ok || mark.tier != Configure || mark.noStepUp != noStepUp {
			t.Fatalf("%s: %+v", route, mark)
		}
	}
}

// Every bundled driver the app can add and a plan could control, so a new
// one is a choice and not a surprise.
func TestTheBundledBatteriesAPlanCanControl(t *testing.T) {
	catalog, err := drivers.LoadCatalogMulti("../../../drivers")
	if err != nil || len(catalog) == 0 {
		t.Skipf("no bundled drivers here: %v", err)
	}
	got := map[string]bool{}
	for _, e := range catalog {
		if hasString(e.Protocols, "modbus") && hasString(e.Capabilities, "battery") && !e.ReadOnly {
			got[e.ID] = true
		}
	}
	for _, id := range []string{"sungrow", "deye", "solis", "foxess_h3_smart", "pixii"} {
		if !got[id] {
			t.Errorf("%s is not one a plan can control", id)
		}
	}
}
