package drivers

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// LiftsPVLimit must say what the bundled Ferroamp driver does: a release that
// succeeds lifts the limit only when the driver sends one.
func TestLiftsPVLimitMatchesTheFerroampDriver(t *testing.T) {
	for _, tc := range []struct {
		name  string
		watts any
		want  bool
	}{
		{"not set", nil, false},
		{"zero", 0, false},
		{"under one watt", 0.5, false},
		{"not a number", "max", false},
		{"watts", 15000, true},
		{"watts as text", " 15000 ", true},
		{"large float", 1500000.0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := map[string]any{}
			if tc.watts != nil {
				settings["pplim_release_w"] = tc.watts
			}
			mqtt := &fakeMQTT{}
			driver := newFerroampDriverWithConfig(t, telemetry.NewStore(), mqtt, settings)
			before := len(mqtt.Published())
			if err := driver.Command(context.Background(), []byte(`{"action":"curtail_disable"}`)); err != nil {
				t.Fatalf("release: %v", err)
			}
			if sent := len(mqtt.Published()) > before; sent != tc.want {
				t.Fatalf("driver sent a release = %v, want %v", sent, tc.want)
			}

			reg := NewRegistry(telemetry.NewStore())
			reg.MQTTFactory = func(string, *config.MQTTConfig) (MQTTCap, error) { return &fakeMQTT{}, nil }
			t.Cleanup(reg.ShutdownAll)
			if err := reg.Add(context.Background(), config.Driver{
				Name: "pv", Lua: filepath.Join("..", "..", "..", "drivers", "ferroamp.lua"), Config: settings,
				Capabilities: config.Capabilities{MQTT: &config.MQTTConfig{Host: "127.0.0.1"}},
			}); err != nil {
				t.Fatal(err)
			}
			if got := reg.LiftsPVLimit("pv"); got != tc.want {
				t.Fatalf("LiftsPVLimit = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLiftsPVLimitForOtherDrivers(t *testing.T) {
	lua := filepath.Join(t.TempDir(), "inverter.lua")
	src := `DRIVER = { id = "sungrow" }
function driver_init(config) end
function driver_poll() return 1000 end
function driver_command(action, w, cmd) return true end
function driver_default_mode() end
`
	if err := os.WriteFile(lua, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(telemetry.NewStore())
	t.Cleanup(reg.ShutdownAll)
	if err := reg.Add(context.Background(), config.Driver{Name: "pv", Lua: lua}); err != nil {
		t.Fatal(err)
	}
	if !reg.LiftsPVLimit("pv") {
		t.Fatal("a driver that acknowledged the release still counts as limited")
	}
	if reg.LiftsPVLimit("gone") {
		t.Fatal("a driver that does not run cannot have lifted its limit")
	}
}
