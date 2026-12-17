package drivers

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// lifecycleHookDriver records which hand-back hooks ran, as metrics.
const lifecycleHookDriver = `
function driver_init(config)
    host.set_poll_interval(1000)
end
function driver_poll() return 1000 end
function driver_command(action, w, cmd) return true end
function driver_default_mode()
    host.emit_metric("default_called", 1)
end
function driver_cleanup()
    host.emit_metric("cleanup_called", 1)
end
`

// emittedHooks drains every metric sample the drivers emitted, keyed
// "driver:metric". Registry.Remove drops a driver's latest metric snapshots
// with the rest of its live state, but samples still waiting for the history
// writer survive it, so a hook that ran during teardown stays visible.
func emittedHooks(tel *telemetry.Store) map[string]bool {
	out := map[string]bool{}
	for _, s := range tel.FlushSamples() {
		out[s.Driver+":"+s.Metric] = true
	}
	return out
}

func TestObserveOnlyStopNeverWritesDefaultOrCleanup(t *testing.T) {
	path := writeTestDriver(t, lifecycleHookDriver)
	for _, tc := range []struct {
		name string
		stop func(*Registry, config.Driver) error
	}{
		{"remove", func(r *Registry, cfg config.Driver) error { r.Remove(cfg.Name); return nil }},
		{"shutdown", func(r *Registry, cfg config.Driver) error { r.ShutdownAll(); return nil }},
		{"restart", func(r *Registry, cfg config.Driver) error { return r.Restart(context.Background(), cfg) }},
		{"restart by name", func(r *Registry, cfg config.Driver) error {
			return r.RestartByName(context.Background(), cfg.Name)
		}},
		{"reload", func(r *Registry, cfg config.Driver) error {
			cfg.Config = map[string]any{"changed": true}
			r.Reload(context.Background(), []config.Driver{cfg}, false)
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tel := telemetry.NewStore()
			r := NewRegistry(tel)
			cfg := config.Driver{Name: "vpp", Lua: path, ObserveOnly: true}
			if err := r.Add(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(r.ShutdownAll)
			if err := tc.stop(r, cfg); err != nil {
				t.Fatal(err)
			}
			emitted := emittedHooks(tel)
			for _, metric := range []string{"default_called", "cleanup_called"} {
				if emitted["vpp:"+metric] {
					t.Fatalf("stopping an observe_only driver ran %s", metric)
				}
			}
		})
	}
}

func TestSendDefaultRefusesObserveOnly(t *testing.T) {
	tel := telemetry.NewStore()
	r := NewRegistry(tel)
	cfg := config.Driver{Name: "vpp", Lua: writeTestDriver(t, lifecycleHookDriver), ObserveOnly: true}
	if err := r.Add(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.ShutdownAll)
	if err := r.SendDefault(context.Background(), "vpp"); !errors.Is(err, ErrObserveOnly) {
		t.Fatalf("SendDefault = %v, want ErrObserveOnly", err)
	}
	if _, _, ok := tel.LatestMetric("vpp", "default_called"); ok {
		t.Fatal("SendDefault ran driver_default_mode on an observe_only driver")
	}
}

func TestRemoveRunsDriverCleanupAfterShutdownDefault(t *testing.T) {
	tel := telemetry.NewStore()
	r := NewRegistry(tel)
	if err := r.Add(context.Background(), config.Driver{Name: "d1", Lua: writeTestDriver(t, lifecycleHookDriver)}); err != nil {
		t.Fatal(err)
	}
	r.Remove("d1")
	if !emittedHooks(tel)["d1:cleanup_called"] {
		t.Fatal("driver_cleanup did not run on Remove; its hand-back (e.g. releasing a PV curtailment) was lost")
	}
}

func TestProbeTeardownSkipsDriverCleanup(t *testing.T) {
	path := writeTestDriver(t, lifecycleHookDriver)
	failingInit := writeTestDriver(t, `
function driver_init(config) error("device unreachable") end
function driver_poll() return 1000 end
function driver_cleanup()
    host.emit_metric("cleanup_called", 1)
end
`)
	tel := telemetry.NewStore()
	r := NewRegistry(tel)
	if err := r.AddProbe(context.Background(), config.Driver{Name: "probe", Lua: path}); err != nil {
		t.Fatal(err)
	}
	r.RemoveProbe("probe")
	if err := r.AddProbe(context.Background(), config.Driver{Name: "failed-probe", Lua: failingInit}); err == nil {
		t.Fatal("probe with failing driver_init was accepted")
	}
	emitted := emittedHooks(tel)
	for _, name := range []string{"probe", "failed-probe"} {
		if emitted[name+":cleanup_called"] {
			t.Fatalf("%s teardown ran driver_cleanup, which may write the device", name)
		}
	}
}

func TestFailedAddClosesCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, src string
	}{
		{"driver_init error", `
function driver_init(config) error("device unreachable") end
function driver_poll() return 1000 end
`},
		{"load error", `function driver_init(config`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mq, mb := &mockMQTT{}, &mockModbus{}
			r := newTestRegistry(t, mq, mb)
			cfg := config.Driver{
				Name: "d1",
				Lua:  writeTestDriver(t, tc.src),
				Capabilities: config.Capabilities{
					MQTT:   &config.MQTTConfig{Host: "localhost", Port: 1883},
					Modbus: &config.ModbusConfig{Host: "localhost", Port: 502, UnitID: 1},
				},
			}
			if err := r.Add(context.Background(), cfg); err == nil {
				t.Fatal("failing driver was accepted")
			}
			if got := mq.closeN.Load(); got != 1 {
				t.Errorf("MQTT Close called %d times after failed Add, want 1", got)
			}
			if got := mb.closeN.Load(); got != 1 {
				t.Errorf("Modbus Close called %d times after failed Add, want 1", got)
			}
		})
	}
}

func TestFailedCapabilityDialClosesEarlierCapabilities(t *testing.T) {
	mq := &mockMQTT{}
	r := newTestRegistry(t, mq, nil)
	r.ModbusFactory = func(string, *config.ModbusConfig) (ModbusCap, error) {
		return nil, errors.New("connection refused")
	}
	cfg := config.Driver{
		Name: "d1",
		Lua:  writeTestDriver(t, registryRestartTestDriver),
		Capabilities: config.Capabilities{
			MQTT:   &config.MQTTConfig{Host: "localhost", Port: 1883},
			Modbus: &config.ModbusConfig{Host: "localhost", Port: 502, UnitID: 1},
		},
	}
	if err := r.Add(context.Background(), cfg); err == nil {
		t.Fatal("Add succeeded without its Modbus capability")
	}
	if got := mq.closeN.Load(); got != 1 {
		t.Fatalf("MQTT Close called %d times after Modbus dial failed, want 1", got)
	}
}

func TestReplacementSurvivesCanceledCaller(t *testing.T) {
	path := writeTestDriver(t, lifecycleHookDriver)
	for _, tc := range []struct {
		name    string
		replace func(context.Context, *Registry, config.Driver) error
	}{
		{"restart", func(ctx context.Context, r *Registry, cfg config.Driver) error { return r.Restart(ctx, cfg) }},
		{"restart by name", func(ctx context.Context, r *Registry, cfg config.Driver) error {
			return r.RestartByName(ctx, cfg.Name)
		}},
		{"reload", func(ctx context.Context, r *Registry, cfg config.Driver) error {
			cfg.Config = map[string]any{"changed": true}
			r.Reload(ctx, []config.Driver{cfg}, false)
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRegistry(telemetry.NewStore())
			cfg := config.Driver{Name: "meter", Lua: path}
			if err := r.Add(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(r.ShutdownAll)
			// The HTTP client disconnected after the old generation stopped.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := tc.replace(ctx, r, cfg); err != nil {
				t.Fatalf("replacement with canceled caller = %v", err)
			}
			status, ok := r.ControlStatus("meter")
			if !ok {
				t.Fatal("driver stayed stopped after the caller disconnected")
			}
			if status.Blocked || !status.DefaultConfirmed {
				t.Fatalf("replacement status = %+v, want confirmed startup default", status)
			}
		})
	}
}

// slowStopDriver answers its startup default at once and takes a second over
// the default it gets on stop, like a device that answers slowly.
const slowStopDriver = `
local calls = 0
function driver_init(config)
    host.set_poll_interval(1000)
end
function driver_poll() return 1000 end
function driver_command(action, w, cmd) return true end
function driver_default_mode()
    calls = calls + 1
    if calls > 1 then host.sleep(1000) end
end
function driver_cleanup() end
`

func TestShutdownAllStopsDriversTogether(t *testing.T) {
	path := writeTestDriver(t, slowStopDriver)
	r := NewRegistry(telemetry.NewStore())
	const n = 4
	for i := 0; i < n; i++ {
		if err := r.Add(context.Background(), config.Driver{Name: fmt.Sprintf("d%d", i), Lua: path}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	r.ShutdownAll()
	// One after another, the stops would take n seconds. A slow device must
	// not keep the others from their default before the process is killed.
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Fatalf("ShutdownAll took %v for %d drivers that each take 1 s to stop", took, n)
	}
}

// writingModbus counts the writes that reach a device.
type writingModbus struct {
	mockModbus
	writes atomic.Int32
}

func (m *writingModbus) WriteSingle(uint16, uint16) error  { m.writes.Add(1); return nil }
func (m *writingModbus) WriteMulti(uint16, []uint16) error { m.writes.Add(1); return nil }

// A driver that writes as it starts, as sungrow does, reaches the device
// only as a device FTW may control: not in a connection test, and not when
// the owner set it to observe_only.
func TestADriverThatOnlyWatchesNeverWritesItsDevice(t *testing.T) {
	path := writeTestDriver(t, `
DRIVER = { id = "writer", protocols = { "modbus" }, read_only = true }
PROTOCOL = "modbus"
function driver_init(config)
    host.modbus_write(13049, 0)
    host.modbus_write_multi(13050, { 0xCC, 0 })
end
function driver_poll() host.modbus_write(13049, 0) return 1000 end
`)
	device := config.Driver{Name: "d", Lua: path, Capabilities: config.Capabilities{
		Modbus: &config.ModbusConfig{Host: "192.0.2.1", Port: 502, UnitID: 1}}}
	watched := device
	watched.ObserveOnly = true
	for name, tc := range map[string]struct {
		start  func(*Registry) error
		writes bool
	}{
		"a connection test":     {func(r *Registry) error { return r.AddProbe(context.Background(), device) }, false},
		"an observed device":    {func(r *Registry) error { return r.Add(context.Background(), watched) }, false},
		"a device FTW controls": {func(r *Registry) error { return r.Add(context.Background(), device) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			link := &writingModbus{}
			r := NewRegistry(telemetry.NewStore())
			r.ModbusFactory = func(string, *config.ModbusConfig) (ModbusCap, error) { return link, nil }
			if err := tc.start(r); err != nil {
				t.Fatal(err)
			}
			defer r.RemoveProbe("d")
			time.Sleep(50 * time.Millisecond) // the first poll
			if got := link.writes.Load() > 0; got != tc.writes {
				t.Errorf("%d writes reached the device", link.writes.Load())
			}
		})
	}
}
