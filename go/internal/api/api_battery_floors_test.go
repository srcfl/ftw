package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// /api/status says which minimum charge levels FTW works with and where each
// came from. The fixtures are arbitrary levels, none of them a number the
// code could have built in.

func fptr(v float64) *float64 { return &v }

func statusWithBattery(t *testing.T, reading string, soc float64, bat config.Battery, plannerMin *float64) map[string]any {
	t.Helper()
	tel := telemetry.NewStore()
	tel.Update("inv", telemetry.DerBattery, 0, &soc, json.RawMessage(reading))
	tel.DriverHealthMut("inv").RecordSuccess()
	cfg := &config.Config{Batteries: map[string]config.Battery{"inv": bat}, Planner: &config.Planner{SoCMin: plannerMin}}
	srv := New(&Deps{
		Tel: tel, Ctrl: &control.State{}, CtrlMu: &sync.Mutex{}, CapMu: &sync.RWMutex{}, CfgMu: &sync.RWMutex{}, Cfg: cfg,
		Capacities: map[string]float64{"inv": 12000},
	})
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

func floorOf(t *testing.T, resp map[string]any, which string) map[string]any {
	t.Helper()
	floors, _ := resp["battery_floors"].(map[string]any)
	bat, _ := floors["inv"].(map[string]any)
	f, _ := bat[which].(map[string]any)
	if f == nil {
		t.Fatalf("no battery_floors.inv.%s in %v", which, resp["battery_floors"])
	}
	return f
}

func TestStatusFloorsComeFromTheInverterWhenItReportsThem(t *testing.T) {
	for _, tc := range []struct{ on, off, cfgOn, cfgOff float64 }{
		{0.27, 0.06, 0.15, 0.10},
		{0.41, 0.12, 0.41, 0.12},
	} {
		t.Run(fmt.Sprintf("%v/%v", tc.on, tc.off), func(t *testing.T) {
			reading := fmt.Sprintf(`{"min_soc_on_grid_fract":%v,"min_soc_off_grid_fract":%v}`, tc.on, tc.off)
			resp := statusWithBattery(t, reading, 0.5, config.Battery{SoCMin: fptr(tc.cfgOn), SoCMinOffGrid: fptr(tc.cfgOff)}, nil)
			on, off := floorOf(t, resp, "on_grid"), floorOf(t, resp, "off_grid")
			if on["source"] != "inverter" || on["fract"] != tc.on || off["source"] != "inverter" || off["fract"] != tc.off {
				t.Fatalf("on %v off %v", on, off)
			}
			wantMismatch := tc.on != tc.cfgOn
			if on["mismatch"] != wantMismatch || on["config_fract"] != tc.cfgOn || off["config_fract"] != tc.cfgOff {
				t.Fatalf("mismatch/config: on %v off %v", on, off)
			}
			backup, _ := resp["backup"].(map[string]any)
			want := (0.5 - tc.off) * 12000
			if backup["complete"] != true || math.Abs(backup["usable_wh"].(float64)-want) > 1e-6 {
				t.Fatalf("backup = %v, want %v Wh complete", backup, want)
			}
		})
	}
}

func TestStatusFloorsFallBackToTheConfig(t *testing.T) {
	resp := statusWithBattery(t, `{}`, 0.5, config.Battery{SoCMin: fptr(0.18), SoCMinOffGrid: fptr(0.07)}, nil)
	on, off := floorOf(t, resp, "on_grid"), floorOf(t, resp, "off_grid")
	if on["source"] != "config" || on["fract"] != 0.18 || off["source"] != "config" || off["fract"] != 0.07 || on["mismatch"] != false {
		t.Fatalf("on %v off %v", on, off)
	}
	backup, _ := resp["backup"].(map[string]any)
	if backup["complete"] != true || math.Abs(backup["usable_wh"].(float64)-(0.5-0.07)*12000) > 1e-6 {
		t.Fatalf("backup = %v", backup)
	}
}

// With no value from either source nothing is assumed: the levels are
// unknown, there is no backup time, and the planner's own behaviour stays
// (in_use_fract is whatever dispatch worked with before).
func TestStatusFloorsAreUnknownWithoutAnySource(t *testing.T) {
	resp := statusWithBattery(t, `{}`, 0.5, config.Battery{}, nil)
	on, off := floorOf(t, resp, "on_grid"), floorOf(t, resp, "off_grid")
	if on["source"] != "unknown" || on["fract"] != nil || off["source"] != "unknown" || off["fract"] != nil {
		t.Fatalf("on %v off %v", on, off)
	}
	backup, _ := resp["backup"].(map[string]any)
	if backup["complete"] != false || backup["usable_wh"].(float64) != 0 {
		t.Fatalf("backup = %v; want incomplete with no energy counted", backup)
	}
}

func TestStatusOnGridFloorFallsBackToThePlannersConfig(t *testing.T) {
	resp := statusWithBattery(t, `{}`, 0.5, config.Battery{}, fptr(0.22))
	on := floorOf(t, resp, "on_grid")
	if on["source"] != "config" || on["fract"] != 0.22 {
		t.Fatalf("on %v", on)
	}
}

// A chosen 0 is a level, not a missing one.
func TestStatusShowsAChosenZeroFloor(t *testing.T) {
	on := floorOf(t, statusWithBattery(t, `{}`, 0.5, config.Battery{}, fptr(0)), "on_grid")
	if on["source"] != "config" || on["fract"] != 0.0 {
		t.Fatalf("on %v", on)
	}
}

// A stale SoC cannot give a backup figure.
func TestStatusBackupNeedsAFreshSoC(t *testing.T) {
	tel := telemetry.NewStore()
	tel.Update("inv", telemetry.DerBattery, 0, nil, json.RawMessage(`{"min_soc_off_grid_fract":0.09}`))
	tel.DriverHealthMut("inv").RecordSuccess()
	srv := New(&Deps{
		Tel: tel, Ctrl: &control.State{}, CtrlMu: &sync.Mutex{}, CapMu: &sync.RWMutex{}, CfgMu: &sync.RWMutex{},
		Cfg: &config.Config{}, Capacities: map[string]float64{"inv": 12000},
	})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	backup, _ := resp["backup"].(map[string]any)
	if backup["complete"] != false {
		t.Fatalf("backup = %v; want incomplete without a SoC", backup)
	}
}
