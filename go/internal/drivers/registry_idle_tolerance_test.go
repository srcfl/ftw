package drivers

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// idleDriver is a battery driver whose DRIVER table carries line.
func idleDriver(capability, line string) string {
	return `
DRIVER = {
    id = "idle_battery",
    capabilities = { "` + capability + `" },
    ` + line + `
}
function driver_init(config) host.set_poll_interval(1000) end
function driver_poll() return 1000 end
function driver_command(action, w, cmd) return true end
function driver_default_mode() return true end
`
}

// syncBuffer collects log lines from the registry and its driver goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	logs := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return logs
}

func idleTolerance(t *testing.T, tel *telemetry.Store, wantW float64, wantSource string, wantDriverW float64) {
	t.Helper()
	w, source, driverW := tel.BatteryIdleTolerance("bat")
	if w != wantW || source != wantSource || driverW != wantDriverW {
		t.Fatalf("idle tolerance %v W from %q (driver %v W), want %v W from %q (driver %v W)",
			w, source, driverW, wantW, wantSource, wantDriverW)
	}
}

// A battery driver may declare the idle tolerance its inverter needs. A value
// Core cannot use is ignored and logged, and the driver starts anyway.
func TestRegistryAppliesDriverIdleTolerance(t *testing.T) {
	for _, tc := range []struct {
		name, capability, line string
		want                   float64
		warns                  bool
	}{
		{"declared", "battery", "idle_tolerance_w = 150,", 150, false},
		{"lowest", "battery", "idle_tolerance_w = 100,", 100, false},
		{"highest", "battery", "idle_tolerance_w = 500,", 500, false},
		{"not declared", "battery", "", 0, false},
		{"nil", "battery", "idle_tolerance_w = nil,", 0, false},
		{"zero declares none", "battery", "idle_tolerance_w = 0,", 0, false},
		{"under the range", "battery", "idle_tolerance_w = 50,", 0, true},
		{"over the range", "battery", "idle_tolerance_w = 600,", 0, true},
		{"a string", "battery", `idle_tolerance_w = "150",`, 0, true},
		{"NaN", "battery", "idle_tolerance_w = 0/0,", 0, true},
		{"infinite", "battery", "idle_tolerance_w = 1/0,", 0, true},
		{"not a battery", "meter", "idle_tolerance_w = 150,", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			tel := telemetry.NewStore()
			r := NewRegistry(tel)
			if err := r.Add(context.Background(), config.Driver{Name: "bat", Lua: writeTestDriver(t, idleDriver(tc.capability, tc.line))}); err != nil {
				t.Fatalf("an idle tolerance stopped the driver: %v", err)
			}
			t.Cleanup(func() { r.Remove("bat") })
			if tc.want > 0 {
				idleTolerance(t, tel, tc.want, telemetry.IdleToleranceFromDriver, tc.want)
			} else {
				idleTolerance(t, tel, 100, telemetry.IdleToleranceFromDefault, 0)
			}
			warned := strings.Contains(logs.String(), "driver idle_tolerance_w ignored")
			if warned != tc.warns {
				t.Fatalf("warned %v, want %v; logs:\n%s", warned, tc.warns, logs)
			}
			if warned && (!strings.Contains(logs.String(), "name=bat") || !strings.Contains(logs.String(), "100–500 W")) {
				t.Fatalf("the warning does not name the driver and the range:\n%s", logs)
			}
		})
	}
}

// The default belongs to the running driver: a restart reads it again, a
// version without it leaves none, removal drops it, and the owner's setting
// wins throughout.
func TestRegistryDriverIdleToleranceFollowsTheDriver(t *testing.T) {
	tel := telemetry.NewStore()
	r := NewRegistry(tel)
	path := writeTestDriver(t, idleDriver("battery", "idle_tolerance_w = 150,"))
	rewrite := func(line string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(idleDriver("battery", line)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Add(context.Background(), config.Driver{Name: "bat", Lua: path}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Remove("bat") })
	idleTolerance(t, tel, 150, telemetry.IdleToleranceFromDriver, 150)

	tel.SetBatteryIdleTolerances(map[string]float64{"bat": 400})
	idleTolerance(t, tel, 400, telemetry.IdleToleranceFromConfig, 150)

	rewrite("idle_tolerance_w = 250,")
	if err := r.RestartByName(context.Background(), "bat"); err != nil {
		t.Fatal(err)
	}
	idleTolerance(t, tel, 400, telemetry.IdleToleranceFromConfig, 250)
	tel.SetBatteryIdleTolerances(nil)
	idleTolerance(t, tel, 250, telemetry.IdleToleranceFromDriver, 250)

	rewrite("")
	if err := r.Restart(context.Background(), config.Driver{Name: "bat", Lua: path}); err != nil {
		t.Fatal(err)
	}
	idleTolerance(t, tel, 100, telemetry.IdleToleranceFromDefault, 0)

	rewrite("idle_tolerance_w = 150,")
	if err := r.RestartByName(context.Background(), "bat"); err != nil {
		t.Fatal(err)
	}
	idleTolerance(t, tel, 150, telemetry.IdleToleranceFromDriver, 150)
	r.Remove("bat")
	idleTolerance(t, tel, 100, telemetry.IdleToleranceFromDefault, 0)
}
