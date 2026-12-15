package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivercontrol"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/heatrun"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// sharedHoldsServer is controlServer with the holds handed in, the way main
// hands the same holds to the API and to the heat control.
func sharedHoldsServer(t *testing.T) (*Server, *drivercontrol.Holds, *telemetry.Store) {
	t.Helper()
	dir := t.TempDir()
	lua := filepath.Join(dir, "probe.lua")
	if err := os.WriteFile(lua, []byte(controlProbeLua), 0o600); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	cfg := config.Driver{Name: "heat", Lua: lua}
	if err := reg.Add(context.Background(), cfg); err != nil {
		t.Fatalf("add driver: %v", err)
	}
	t.Cleanup(reg.ShutdownAll)
	holds := drivercontrol.New(func() drivercontrol.Registry { return reg })
	srv := New(&Deps{
		Tel:          tel,
		Registry:     reg,
		Cfg:          &config.Config{Drivers: []config.Driver{cfg}},
		CfgMu:        &sync.RWMutex{},
		DriverDir:    dir,
		ConfigPath:   filepath.Join(dir, "config.yaml"),
		ControlHolds: holds,
	})
	return srv, holds, tel
}

// With one set of holds, an operator's hold is the heat control's to see and
// leave alone, and a planned value is the operator's to see and release. Two
// sets would each think the driver free and expire into a default that
// undoes the other.
func TestTheAPIAndTheHeatControlShareOneHold(t *testing.T) {
	srv, holds, tel := sharedHoldsServer(t)
	if srv.controlHolds != holds {
		t.Fatal("the API built its own holds instead of using the ones it was given")
	}
	heat := heatrun.HoldsWriter{Holds: holds}

	if rec := post(t, srv, "/api/drivers/heat/control",
		`{"control":"set_offset","value":2,"duration_s":600}`); rec.Code != http.StatusOK {
		t.Fatalf("operator POST = %d, body %s", rec.Code, rec.Body.String())
	}
	if _, ok := heat.Active("heat", "set_offset"); !ok {
		t.Fatal("heat control does not see the operator's set_offset")
	}
	if rec := del(t, srv, "/api/drivers/heat/control"); rec.Code != http.StatusOK {
		t.Fatalf("operator DELETE = %d", rec.Code)
	}
	waitMetric(t, tel, "heat", "defaulted", 1)
	if _, ok := heat.Active("heat", "set_offset"); ok {
		t.Fatal("the operator released, the heat control still sees a hold")
	}

	if _, err := heat.Hold(context.Background(), "heat", "set_offset", 1, 10*time.Minute); err != nil {
		t.Fatalf("planned hold: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/drivers/heat", nil))
	var detail driverDetailResp
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Hold == nil || detail.Hold.Control != "set_offset" {
		t.Fatalf("the API shows hold %+v, want the planned set_offset", detail.Hold)
	}
	if rec := del(t, srv, "/api/drivers/heat/control"); rec.Code != http.StatusOK {
		t.Fatalf("operator DELETE of a planned hold = %d", rec.Code)
	}
	waitMetric(t, tel, "heat", "defaulted", 2)
	if _, ok := heat.Active("heat", "set_offset"); ok {
		t.Fatal("the operator released a planned hold, it is still armed")
	}
}

func del(t *testing.T, srv *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, path, nil))
	return rec
}

const threeControlsLua = `DRIVER = {
  id = "pump", name = "Pump", version = "1.0.0",
  controls = {
    { id = "set_pause", release_alone = true, input = { type = "boolean" } },
    { id = "set_curve", release_alone = true, input = { type = "number", min = -3, max = 3, step = 1 } },
    { id = "set_water", release_alone = true, input = { type = "number", min = 0, max = 2, step = 1 } },
  },
}
local now = { set_pause = 0, set_curve = 0, set_water = 1 }
local defaulted = 0
function driver_init(config) host.set_poll_interval(50) end
function driver_poll()
  for k, v in pairs(now) do host.emit_metric(k, v, "n") end
  host.emit_metric("defaulted", defaulted, "n")
  return 50
end
function driver_command(action, power_w, cmd)
  if now[action] == nil then return false end
  if cmd.release == true then now[action] = action == "set_water" and 1 or 0; return true end
  local v = cmd.value
  if v == true then v = 1 elseif v == false then v = 0 end
  now[action] = v
  return true
end
function driver_default_mode()
  now = { set_pause = 0, set_curve = 0, set_water = 1 }
  defaulted = defaulted + 1
  return true
end
`

// A heat pump's pause, curve and hot water held together through a real
// driver: ending one leaves the two others on the device, and the last one
// ending sends the driver's default.
func TestThreeControlsHeldTogether(t *testing.T) {
	srv, tel := controlServerWithLua(t, threeControlsLua)
	for _, body := range []string{
		`{"control":"set_pause","value":true,"duration_s":600}`,
		`{"control":"set_curve","value":-2,"duration_s":600}`,
		`{"control":"set_water","value":0,"duration_s":600}`,
	} {
		if rec := post(t, srv, "/api/drivers/heat/control", body); rec.Code != http.StatusOK {
			t.Fatalf("POST %s = %d %s", body, rec.Code, rec.Body)
		}
	}
	waitMetric(t, tel, "heat", "set_pause", 1)
	waitMetric(t, tel, "heat", "set_curve", -2)
	waitMetric(t, tel, "heat", "set_water", 0)
	before, _, _ := tel.LatestMetric("heat", "defaulted")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/drivers/heat", nil))
	var detail driverDetailResp
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Holds) != 3 || detail.Hold == nil || detail.Hold.Control != "set_water" {
		t.Fatalf("holds %+v, latest %+v", detail.Holds, detail.Hold)
	}

	if rec := del(t, srv, "/api/drivers/heat/control?control=set_pause"); rec.Code != http.StatusOK {
		t.Fatalf("DELETE one = %d %s", rec.Code, rec.Body)
	}
	waitMetric(t, tel, "heat", "set_pause", 0)
	waitMetric(t, tel, "heat", "set_curve", -2)
	waitMetric(t, tel, "heat", "set_water", 0)
	if got, _, _ := tel.LatestMetric("heat", "defaulted"); got != before {
		t.Fatalf("releasing one control sent the default %v times", got-before)
	}
	if n := len(srv.controlHolds.All("heat")); n != 2 {
		t.Fatalf("%d holds left, want 2", n)
	}
	if rec := del(t, srv, "/api/drivers/heat/control"); rec.Code != http.StatusOK {
		t.Fatalf("DELETE all = %d", rec.Code)
	}
	waitMetric(t, tel, "heat", "defaulted", before+1)
	waitMetric(t, tel, "heat", "set_curve", 0)
	waitMetric(t, tel, "heat", "set_water", 1)
}
