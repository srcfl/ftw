package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// chargerRegistry runs one charger driver, read_only or not, under name.
func chargerRegistry(t *testing.T, name string, readOnly, observeOnly bool) *drivers.Registry {
	t.Helper()
	reg := drivers.NewRegistry(telemetry.NewStore())
	t.Cleanup(reg.ShutdownAll)
	lua := filepath.Join(t.TempDir(), "charger.lua")
	flag := "false"
	if readOnly {
		flag = "true"
	}
	src := `DRIVER = { id = "charger", capabilities = { "ev" }, read_only = ` + flag + ` }
function driver_init(config) end
function driver_poll() return 1000 end
function driver_command(action, w, cmd) return true end
function driver_default_mode() end
`
	if err := os.WriteFile(lua, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(context.Background(), config.Driver{Name: name, Lua: lua, ObserveOnly: observeOnly}); err != nil {
		t.Fatal(err)
	}
	return reg
}

// A charger reads only when its running driver declares read_only or the
// owner set Observe only. A driver that is not running is not counted.
func TestChargerReadsOnlyAsksTheRunningDriver(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		readOnly, observeOnly bool
		ask                   string
		want                  bool
	}{
		{"controlled", false, false, "charger", false},
		{"read only", true, false, "charger", true},
		{"observe only", false, true, "charger", true},
		{"not running", true, false, "other", false},
		{"no name", true, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := chargerRegistry(t, "charger", tc.readOnly, tc.observeOnly)
			if got := chargerReadsOnly(reg)(tc.ask); got != tc.want {
				t.Fatalf("chargerReadsOnly(%q) = %v, want %v", tc.ask, got, tc.want)
			}
		})
	}
	if chargerReadsOnly(nil)("charger") {
		t.Fatal("no registry must not read as read-only")
	}
}

// A help file from 7 Dec 2026: a car plugged into a Tesla Wall Connector,
// which Core only reads, drew 0 W on a solar-only loadpoint. The reserve held
// its 3 450 W start floor back from the home battery, and the site exported it.
// Such a car now reserves only its own draw, which keeps that draw covered
// (dispatch protects a solar-only car only while the reserve is above 0)
// and leaves a charger Core controls its whole reserve.
func TestReadOnlyChargerReservesOnlyItsDraw(t *testing.T) {
	readsOnly := func(name string) bool { return name == "tesla_wall_connector" }
	stolpe := func(drawW float64) loadpoint.State {
		return loadpoint.State{ID: "stolpe", DriverName: "tesla_wall_connector", PluggedIn: true,
			SurplusOnly: true, MinChargeW: 3450, MaxChargeW: 11000, CurrentPowerW: drawW}
	}
	garage := loadpoint.State{ID: "garage", DriverName: "easee", PluggedIn: true, SurplusOnly: true,
		MinChargeW: 4140, MaxChargeW: 11040}

	for _, tc := range []struct {
		name                       string
		states                     []loadpoint.State
		wantReserve, wantCurtail   float64
		wantRemainingForControlled float64
	}{
		{"read-only car at 0 W", []loadpoint.State{stolpe(0)}, 0, 0, 0},
		{"read-only car drawing", []loadpoint.State{stolpe(3000)}, 3000, 0, 0},
		{"beside a charger Core controls", []loadpoint.State{stolpe(3000), garage}, 3000 + 4140, 11040, 4140},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reserve, curtail := evSurplusReservesW(tc.states, readsOnly, nil)
			if reserve != tc.wantReserve || curtail != tc.wantCurtail {
				t.Fatalf("reserve, curtail = %v, %v W, want %v, %v", reserve, curtail, tc.wantReserve, tc.wantCurtail)
			}
			// Dispatch holds back reserve minus the protected draw.
			if got := reserve - loadpoint.SurplusChargingW(tc.states); got != tc.wantRemainingForControlled {
				t.Fatalf("solar held back = %v W, want %v", got, tc.wantRemainingForControlled)
			}
		})
	}

	// Without the predicate every charger keeps the reserve it had.
	all := []loadpoint.State{stolpe(0), garage}
	reserve, curtail := evSurplusReservesW(all, nil, nil)
	if reserve != loadpoint.SurplusReserveW(all, nil) || curtail != loadpoint.SurplusPotentialW(all) {
		t.Fatalf("no predicate changed the reserves: %v, %v", reserve, curtail)
	}
}

func TestCommandableLoadpointsDropsReadOnlyChargers(t *testing.T) {
	states := []loadpoint.State{
		{ID: "stolpe", DriverName: "tesla_wall_connector"},
		{ID: "garage", DriverName: "easee"},
	}
	kept := commandableLoadpoints(states, func(name string) bool { return name == "tesla_wall_connector" })
	if len(kept) != 1 || kept[0].ID != "garage" {
		t.Fatalf("commandable loadpoints = %+v, want only garage", kept)
	}
	if got := commandableLoadpoints(states, nil); len(got) != 2 {
		t.Fatalf("no predicate dropped loadpoints: %+v", got)
	}
}

func TestLoadpointDispatchGate(t *testing.T) {
	yes := func(string) bool { return true }
	no := func(string) bool { return false }
	for _, tc := range []struct {
		name                     string
		ocpp, readsOnly, healthy func(string) bool
		want                     bool
	}{
		{"healthy driver", no, no, yes, true},
		{"offline driver", no, no, no, false},
		{"read-only driver, healthy", no, yes, yes, false},
		{"approved OCPP charger", yes, no, no, true},
		{"nothing wired", nil, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loadpointDispatchGate(tc.ocpp, tc.readsOnly, tc.healthy)("charger"); got != tc.want {
				t.Fatalf("gate = %v, want %v", got, tc.want)
			}
		})
	}
}

// With the gate wired as main wires it, the loadpoint controller sends a
// charger Core only reads nothing, while the car stays observed.
func TestReadOnlyChargerGetsNoCommand(t *testing.T) {
	for _, tc := range []struct {
		name     string
		readOnly bool
		wantSent bool
	}{
		{"controlled", false, true},
		{"read only", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := chargerRegistry(t, "charger", tc.readOnly, false)
			clock := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
			mgr := loadpoint.NewManager()
			mgr.Load([]loadpoint.Config{{ID: "stolpe", DriverName: "charger", MinChargeW: 3450, MaxChargeW: 11000}})
			mgr.SetNowFn(func() time.Time { return clock })
			mgr.SetTarget("stolpe", 1, clock.Add(8*time.Hour))
			plan := loadpoint.PlanFunc(func(now time.Time) (loadpoint.Directive, bool) {
				slot := now.Truncate(15 * time.Minute)
				return loadpoint.Directive{SlotStart: slot, SlotEnd: slot.Add(15 * time.Minute),
					LoadpointEnergyWh: map[string]float64{"stolpe": 2000}}, true
			})
			tel := loadpoint.TelemetryFunc(func(string) (loadpoint.EVSample, bool) {
				return loadpoint.EVSample{Connected: true, RequestActive: true}, true
			})
			sent := 0
			send := loadpoint.SenderFunc(func(context.Context, string, []byte) error {
				sent++
				return nil
			})
			ctrl := loadpoint.NewController(mgr, plan, tel, send)
			ctrl.SetDriverOnline(loadpointDispatchGate(nil, chargerReadsOnly(reg), func(string) bool { return true }))
			for i := 0; i < 6; i++ {
				ctrl.Tick(context.Background(), clock)
				clock = clock.Add(5 * time.Second)
			}
			if got := sent > 0; got != tc.wantSent {
				t.Fatalf("commands sent = %d, want sent %v", sent, tc.wantSent)
			}
			if st, _ := mgr.State("stolpe"); !st.PluggedIn {
				t.Fatal("the car is no longer observed as plugged in")
			}
		})
	}
}
