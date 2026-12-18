package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// An older driver, as heishamon was before 0.9.0: it declares a control and
// the heat roles Core once read (asset, strategy, sensors), and its command
// hook would act on them. Core no longer reads any of it.
const declaredControlsProbeLua = `DRIVER = {
  id      = "probe_controls",
  name    = "Probe controls",
  version = "1.0.0",
  controls = {
    {
      id = "set_heat_curve_offset", label = "Heat curve offset", evidence = "write_ack",
      asset = "space_heating", strategy = "setpoint_offset",
      input = { type = "number", min = -3, max = 3, step = 1, unit = "°C" },
    },
  },
  sensors = {
    { metric = "tank_temp_c", asset = "dhw" },
  },
}

local applied = 0
local defaults = 0

function driver_init(config)
    host.set_make("Probe controls")
    host.set_poll_interval(100)
end

function driver_poll()
    host.emit_metric("applied", applied, "n")
    host.emit_metric("defaults", defaults, "n")
    return 100
end

function driver_command(action, power_w, cmd)
    if action == "set_heat_curve_offset" then
        applied = 1
        return true
    end
    return false
end

function driver_default_mode()
    defaults = defaults + 1
    applied = 0
end
`

func declaredControlsServer(t *testing.T) (*Server, *telemetry.Store) {
	t.Helper()
	dir := t.TempDir()
	lua := filepath.Join(dir, "probe.lua")
	if err := os.WriteFile(lua, []byte(declaredControlsProbeLua), 0o600); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	cfg := config.Driver{Name: "heat", Lua: lua}
	if err := reg.Add(context.Background(), cfg); err != nil {
		t.Fatalf("a driver that declares controls did not load: %v", err)
	}
	t.Cleanup(reg.ShutdownAll)
	srv := New(&Deps{
		Tel:        tel,
		Registry:   reg,
		Cfg:        &config.Config{Drivers: []config.Driver{cfg}},
		CfgMu:      &sync.RWMutex{},
		DriverDir:  dir,
		ConfigPath: filepath.Join(dir, "config.yaml"),
	})
	return srv, tel
}

// waitMetric polls for a metric to reach want, so the test follows the
// driver's own poll loop rather than a sleep chosen by guess.
func waitMetric(t *testing.T, tel *telemetry.Store, driver, metric string, want float64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last float64
	for time.Now().Before(deadline) {
		if got, _, ok := tel.LatestMetric(driver, metric); ok {
			last = got
			if got == want {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s/%s = %v, want %v", driver, metric, last, want)
}

// A driver that still declares controls loads and reports, and nothing on
// the box commands them: no route, no target for a session, no controls in
// its detail.
func TestDeclaredDriverControlsAreIgnored(t *testing.T) {
	srv, tel := declaredControlsServer(t)
	waitMetric(t, tel, "heat", "applied", 0)

	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/drivers/heat/control",
			strings.NewReader(`{"control":"set_heat_curve_offset","value":2,"duration_s":600}`))
		req.Header.Set("Content-Type", "application/json")
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Errorf("%s /api/drivers/heat/control = 200: %s", method, rec.Body.String())
		}
	}
	if targets := srv.Targets(""); len(targets) != 0 {
		t.Errorf("targets %+v, want none", targets)
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/drivers/heat", nil))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	for _, key := range []string{"controls", "hold", "sensors"} {
		if _, present := raw[key]; present {
			t.Errorf("%s key present: %s", key, rec.Body.String())
		}
	}
	if _, present := raw["control_state"]; !present {
		t.Errorf("control_state missing: %s", rec.Body.String())
	}

	time.Sleep(300 * time.Millisecond)
	if v, _, ok := tel.LatestMetric("heat", "applied"); !ok || v != 0 {
		t.Fatalf("applied = %v (%v): something commanded the driver", v, ok)
	}
}

// The watchdogs' path still hands a driver back to its own default.
func TestSendDriverDefaultReachesTheDriver(t *testing.T) {
	srv, tel := declaredControlsServer(t)
	waitMetric(t, tel, "heat", "applied", 0)
	before, _, _ := tel.LatestMetric("heat", "defaults")
	if err := srv.SendDriverDefault(context.Background(), "heat"); err != nil {
		t.Fatal(err)
	}
	waitMetric(t, tel, "heat", "defaults", before+1)
	if err := srv.SendDriverDefault(context.Background(), "nobody"); err == nil {
		t.Error("a default for a driver that is not running succeeded")
	}
}
