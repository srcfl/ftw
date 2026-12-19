package drivers

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

func newTestHeishamonDriver(t *testing.T) (*LuaDriver, *fakeMQTT, *telemetry.Store) {
	t.Helper()
	tel := telemetry.NewStore()
	mqtt := &fakeMQTT{}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(wd, "..", "..", "..", "drivers", "heishamon.lua")
	d, err := NewLuaDriver(path, NewHostEnv("heishamon", tel).WithMQTT(mqtt))
	if err != nil {
		t.Fatalf("load heishamon.lua: %v", err)
	}
	if err := d.Init(context.Background(), nil); err != nil {
		d.Cleanup()
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(d.Cleanup)
	return d, mqtt, tel
}

func TestHeishamonEmitsMetricsWithoutFakeBattery(t *testing.T) {
	d, mqtt, tel := newTestHeishamonDriver(t)
	if len(mqtt.subs) != 1 || mqtt.subs[0] != "panasonic_heat_pump/#" {
		t.Fatalf("subscriptions = %v, want panasonic_heat_pump/#", mqtt.subs)
	}

	mqtt.Push("panasonic_heat_pump/main/Outside_Temp", "-4.5")
	mqtt.Push("panasonic_heat_pump/main/Heat_Power_Consumption", "1250")
	mqtt.Push("panasonic_heat_pump/main/Main_Inlet_Temp", "31.2")
	mqtt.Push("panasonic_heat_pump/main/Main_Outlet_Temp", "35.7")
	mqtt.Push("panasonic_heat_pump/main/Main_Target_Temp", "36")
	mqtt.Push("panasonic_heat_pump/main/Z1_Heat_Request_Temp", "2")
	if _, err := d.Poll(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}

	wants := map[string]float64{
		"hp_outdoor_temp_c": -4.5,
		"hp_power_w":        1250,
		"hp_inlet_temp_c":   31.2,
		"hp_outlet_temp_c":  35.7,
		"hp_target_temp_c":  36,
		"hp_z1_heat_offset": 2,
	}
	for name, want := range wants {
		got, _, ok := tel.LatestMetric("heishamon", name)
		if !ok || got != want {
			t.Errorf("%s = %v (ok=%v), want %v", name, got, ok, want)
		}
	}
	if got := tel.Get("heishamon", telemetry.DerBattery); got != nil {
		t.Fatalf("metric-only heat-pump driver emitted fake battery telemetry: %+v", got)
	}
	if health := tel.DriverHealth("heishamon"); health == nil || !health.IsOnline() {
		t.Fatalf("metric emission must keep driver online, health=%+v", health)
	}
}

// FTW controls energy, not comfort: the heat curve is the owner's, so the
// driver refuses to move it and publishes nothing (docs/adr/0012).
func TestHeishamonRefusesToMoveTheHeatCurve(t *testing.T) {
	d, mqtt, _ := newTestHeishamonDriver(t)
	if err := d.Command(context.Background(), []byte(`{"action":"set_heat_curve_offset","offset":1}`)); err == nil {
		t.Error("the heat curve offset was accepted, want it refused")
	}
	if err := d.DefaultMode(); err != nil {
		t.Fatalf("default mode: %v", err)
	}
	if pubs := mqtt.Published(); len(pubs) != 0 {
		t.Errorf("published = %v, want nothing", pubs)
	}
}

// Core runs default mode at every start and on watchdog trips. Neither it nor
// cleanup may touch the pump: the owner may have set the offset from Home
// Assistant (srcfl/device-drivers#233).
func TestHeishamonLeavesTheOwnersOffset(t *testing.T) {
	var mqtt *fakeMQTT
	// Registered first, so it runs after the driver's own cleanup.
	t.Cleanup(func() {
		if pubs := mqtt.Published(); len(pubs) != 0 {
			t.Errorf("published = %v, want nothing", pubs)
		}
	})
	var d *LuaDriver
	d, mqtt, _ = newTestHeishamonDriver(t)
	if err := d.DefaultMode(); err != nil {
		t.Fatalf("default mode: %v", err)
	}
}
