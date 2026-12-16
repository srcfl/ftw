package drivers

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Minimal driver that emits meter + battery via host.emit and bumps the
// poll counter. Exercises the full host API.
const testDriverSrc = `
host.set_make("TestMaker")
host.set_sn("SN-42")
tick = 0
function driver_init(config)
    host.log("info", "init called")
    assert(config ~= nil, "config should be passed")
    assert(config.foo == "bar", "config.foo should be 'bar'")
end
function driver_poll()
    tick = tick + 1
    host.emit("meter", { w = tick * 100 })
    host.emit("battery", { w = -500, soc = 0.87 })
    return 1000
end
function driver_command(action, w, cmd)
    host.log("info", "cmd: " .. tostring(action) .. " w=" .. tostring(w))
    assert(cmd.action == action, "cmd.action matches")
end
`

func TestLuaDriverLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.lua")
	if err := os.WriteFile(path, []byte(testDriverSrc), 0644); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	env := NewHostEnv("test", tel)
	env.BatteryCapacityWh = 9600 // declared physical battery — emits flow through

	d, err := NewLuaDriver(path, env)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()

	// Init with config.
	if err := d.Init(context.Background(), map[string]any{"foo": "bar"}); err != nil {
		t.Fatalf("init: %v", err)
	}

	// SN + make captured.
	mk, sn := env.Identity()
	if mk != "TestMaker" || sn != "SN-42" {
		t.Errorf("identity: got (%q, %q)", mk, sn)
	}

	// Poll three times, check telemetry.
	for i := 0; i < 3; i++ {
		next, err := d.Poll(context.Background())
		if err != nil {
			t.Fatalf("poll: %v", err)
		}
		if next != 1000*time.Millisecond {
			t.Errorf("next poll: %v", next)
		}
	}
	meter := tel.Get("test", telemetry.DerMeter)
	if meter == nil || meter.RawW != 300 {
		t.Errorf("meter: %+v", meter)
	}
	bat := tel.Get("test", telemetry.DerBattery)
	if bat == nil || bat.SoC == nil || *bat.SoC != 0.87 {
		t.Errorf("battery: %+v (soc=%v)", bat, bat.SoC)
	}

	// Command.
	err = d.Command(context.Background(), []byte(`{"action":"set","w":-1500}`))
	if err != nil {
		t.Fatalf("command: %v", err)
	}
}

func TestLuaDriverMissingCommandIsError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nocommand.lua")
	src := `
function driver_init(config) end
function driver_poll() return 1000 end
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	d, err := NewLuaDriver(path, NewHostEnv("nocommand", telemetry.NewStore()))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()
	err = d.Command(context.Background(), []byte(`{"action":"battery","power_w":1000}`))
	if err == nil || !strings.Contains(err.Error(), "driver_command is not defined") {
		t.Fatalf("Command error = %v, want driver_command is not defined", err)
	}
}

func TestLuaDriverCommandAndDefaultModeReturnErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "failing.lua")
	src := `
function driver_command(action, w, cmd)
    return "write failed"
end
function driver_default_mode()
    return false
end
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	d, err := NewLuaDriver(path, NewHostEnv("failing", telemetry.NewStore()))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()

	err = d.Command(context.Background(), []byte(`{"action":"battery","power_w":1000}`))
	if err == nil || !strings.Contains(err.Error(), "write failed") {
		t.Fatalf("Command error = %v, want write failed", err)
	}
	err = d.DefaultMode()
	if err == nil || !strings.Contains(err.Error(), "returned false") {
		t.Fatalf("DefaultMode error = %v, want returned false", err)
	}
}

func TestLuaLegacyCommandHonorsContextAndDefaultCanRunAfterCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loop.lua")
	src := `
function driver_command(action, w, cmd)
    host.emit_metric("command_side_effect", 1)
    while true do end
end
function driver_default_mode()
    host.emit_metric("default_called", 1)
end
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	d, err := NewLuaDriver(path, NewHostEnv("loop", tel))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	err = d.Command(ctx, []byte(`{"action":"set_offset","value":2}`))
	cancel()
	if err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("cancellable legacy command error = %v, want context deadline exceeded", err)
	}
	if got, _, ok := tel.LatestMetric("loop", "command_side_effect"); !ok || got != 1 {
		t.Fatalf("command side effect metric = %v/%v, want 1", got, ok)
	}
	if err := d.DefaultModeContext(context.Background()); err != nil {
		t.Fatalf("default after cancelled command: %v", err)
	}
	if got, _, ok := tel.LatestMetric("loop", "default_called"); !ok || got != 1 {
		t.Fatalf("default metric = %v/%v, want 1", got, ok)
	}
}

func TestLuaLegacyPollHonorsContextAndDefaultCanRunAfterCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "poll-loop.lua")
	src := `
function driver_poll()
    host.emit_metric("poll_started", 1)
    while true do end
end
function driver_default_mode()
    host.emit_metric("default_called", 1)
end
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	d, err := NewLuaDriver(path, NewHostEnv("poll-loop", tel))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, err = d.Poll(ctx)
	cancel()
	if err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("cancellable legacy poll error = %v, want context deadline exceeded", err)
	}
	if got, _, ok := tel.LatestMetric("poll-loop", "poll_started"); !ok || got != 1 {
		t.Fatalf("poll started metric = %v/%v, want 1", got, ok)
	}
	if err := d.DefaultModeContext(context.Background()); err != nil {
		t.Fatalf("default after cancelled poll: %v", err)
	}
	if got, _, ok := tel.LatestMetric("poll-loop", "default_called"); !ok || got != 1 {
		t.Fatalf("default metric = %v/%v, want 1", got, ok)
	}
}

type luaKindTestModbus struct {
	called bool
}

type luaTestSerial struct {
	maxBytes int
	timeout  time.Duration
	closed   bool
}

func (s *luaTestSerial) Read(maxBytes int, timeout time.Duration) ([]byte, error) {
	s.maxBytes, s.timeout = maxBytes, timeout
	return []byte{0, 1, 2, 255}, nil
}

func (s *luaTestSerial) Close() error { s.closed = true; return nil }

func TestLuaSerialReadAndAESGCMDecrypt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial.lua")
	src := `
function driver_init(config) end
function driver_poll()
    local data, err = host.serial_read(4, 250)
    assert(err == nil and #data == 4 and string.byte(data, 4) == 255)
    local iv = string.rep(string.char(0), 12)
    local tag = string.char(88, 226, 252, 206, 250, 126, 48, 97, 54, 127, 29, 87, 164, 231, 69, 90)
    local plaintext = host.aes_gcm_decrypt("00000000000000000000000000000000", iv, "", "", tag)
    assert(plaintext == "")
    return 1000
end
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	serial := &luaTestSerial{}
	driver, err := NewLuaDriver(path, NewHostEnv("serial", telemetry.NewStore()).WithSerial(serial))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Cleanup()
	if err := driver.Init(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := driver.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if serial.maxBytes != 4 || serial.timeout != 250*time.Millisecond {
		t.Fatalf("serial read = %d bytes, %v", serial.maxBytes, serial.timeout)
	}
	aad := aesAADBytes(string([]byte{0x30}) + "000102030405060708090a0b0c0d0e0f")
	if len(aad) != 17 || aad[0] != 0x30 || aad[16] != 0x0f {
		t.Fatalf("hex authentication key was not decoded: %x", aad)
	}
}

func (m *luaKindTestModbus) Read(uint16, uint16, int32) ([]uint16, error) {
	m.called = true
	return []uint16{1}, nil
}

func (m *luaKindTestModbus) WriteSingle(uint16, uint16) error  { return nil }
func (m *luaKindTestModbus) WriteMulti(uint16, []uint16) error { return nil }
func (m *luaKindTestModbus) Close() error                      { return nil }

// Core reads registers only. A coil or discrete input kind would go out as
// an input register read and hand the driver 16-bit words as bits.
func TestLuaModbusReadRejectsUnknownKind(t *testing.T) {
	for _, kind := range []string{"inputs", "coil", "discrete"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad_kind.lua")
			src := `
function driver_command(action, w, cmd)
    local regs, err = host.modbus_read(1, 1, "` + kind + `")
    if err then return err end
    return "expected unknown kind error"
end
`
			if err := os.WriteFile(path, []byte(src), 0644); err != nil {
				t.Fatal(err)
			}
			modbus := &luaKindTestModbus{}
			d, err := NewLuaDriver(path, NewHostEnv("bad-kind", telemetry.NewStore()).WithModbus(modbus))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			defer d.Cleanup()

			err = d.Command(context.Background(), []byte(`{"action":"test"}`))
			if err == nil || !strings.Contains(err.Error(), "unknown modbus kind") {
				t.Fatalf("Command error = %v, want unknown modbus kind", err)
			}
			if modbus.called {
				t.Fatal("modbus Read was called for an unknown kind")
			}
		})
	}
}

// A Modbus address or word is 16 bits. A driver value that does not fit
// must fail, not wrap to another register or drop out of a list and move
// the values after it one register down.
func TestLuaModbusArgsMustFitSixteenBits(t *testing.T) {
	for _, body := range []string{
		`host.modbus_write_multi(100, {1, "10", 3})`,
		`host.modbus_write_multi(100, {1, nil, 3})`,
		`host.modbus_write_multi(100, {1, 70000})`,
		`host.modbus_write_multi(65536, {1})`,
		`host.modbus_write(65536 + 5, 1)`,
		`host.modbus_write(-1, 1)`,
		`host.modbus_write(5, 70000)`,
		`host.modbus_write(5, -32769)`,
		`host.modbus_write(5, 0/0)`,
		`host.modbus_read(65536, 1, "holding")`,
		`host.modbus_read(0, 65537, "holding")`,
	} {
		t.Run(body, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wide.lua")
			src := "function driver_command(action, w, cmd)\n" + body + "\nend\n"
			if err := os.WriteFile(path, []byte(src), 0644); err != nil {
				t.Fatal(err)
			}
			modbus := newRecordingModbus()
			d, err := NewLuaDriver(path, NewHostEnv("wide", telemetry.NewStore()).WithModbus(modbus))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			defer d.Cleanup()
			if err := d.Command(context.Background(), []byte(`{"action":"test"}`)); err == nil {
				t.Fatal("Command succeeded, want an argument error")
			}
			if len(modbus.writes) != 0 {
				t.Fatalf("device got writes %v", modbus.writes)
			}
		})
	}
}

// Signed registers take a negative word in two's complement, and a
// fraction is cut off, as before.
func TestLuaModbusWriteKeepsSignedAndFractionalWords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "signed.lua")
	src := `
function driver_command(action, w, cmd)
    local err = host.modbus_write(5, -1)
    if err then return err end
    return host.modbus_write_multi(6, {-32768, 65535, 12.7})
end
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	modbus := newRecordingModbus()
	d, err := NewLuaDriver(path, NewHostEnv("signed", telemetry.NewStore()).WithModbus(modbus))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()
	if err := d.Command(context.Background(), []byte(`{"action":"test"}`)); err != nil {
		t.Fatalf("Command: %v", err)
	}
	want := []modbusWrite{{5, 0xFFFF}, {6, 0x8000}, {7, 0xFFFF}, {8, 12}}
	if !slices.Equal(modbus.writes, want) {
		t.Fatalf("writes = %v, want %v", modbus.writes, want)
	}
}

func TestLuaHostMissingMQTTAndModbusCapabilitiesReturnErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "no_caps.lua")
	src := `
function driver_init(config) end
function driver_poll()
    local sub_err = host.mqtt_sub("devices/+/state")
    assert(sub_err == "no mqtt capability", "mqtt_sub should return a capability error")

    local pub_err = host.mqtt_pub("devices/cmd", "on")
    assert(pub_err == "no mqtt capability", "mqtt_pub should return a capability error")

    local msgs = host.mqtt_messages()
    assert(#msgs == 0, "mqtt_messages without capability should return an empty table")

    local regs, read_err = host.modbus_read(1, 1, "input")
    assert(regs == nil, "modbus_read without capability should not return registers")
    assert(read_err == "no modbus capability", "modbus_read should return a capability error")

    local write_err = host.modbus_write(1, 2)
    assert(write_err == "no modbus capability", "modbus_write should return a capability error")

    local multi_err = host.modbus_write_multi(1, {2, 3})
    assert(multi_err == "no modbus capability", "modbus_write_multi should return a capability error")

    host.emit("pv", { w = -1 })
    return 1000
end
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	d, err := NewLuaDriver(path, NewHostEnv("no-caps", tel))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()

	if err := d.Init(context.Background(), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := d.Poll(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if got := tel.Get("no-caps", telemetry.DerPV); got == nil || got.RawW != -1 {
		t.Fatalf("valid pv emit should still pass after capability errors, got %+v", got)
	}
}

// A hybrid inverter without a physical battery (operator-declared via
// battery_capacity_wh = 0) still polls battery registers and emits via
// host.emit("battery", …). The host must drop those emits so phantom
// SoC readings never reach the telemetry store, the /api/status drivers
// map, or the frontend's Combined view (which would otherwise mean-
// average a real battery's SoC with the phantom 0 %).
func TestEmitBatteryDroppedWhenCapacityZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.lua")
	src := `
function driver_init(config) end
function driver_poll()
    host.emit("meter", { w = 1000 })
    host.emit("battery", { w = 0, soc = 0.0 })
    host.emit("pv", { w = -500 })
    return 1000
end
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	env := NewHostEnv("hybrid-no-batt", tel)
	env.BatteryCapacityWh = 0

	d, err := NewLuaDriver(path, env)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()

	if err := d.Init(context.Background(), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := d.Poll(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}

	if got := tel.Get("hybrid-no-batt", telemetry.DerBattery); got != nil {
		t.Errorf("battery reading should be dropped for capacity-0 driver; got %+v", got)
	}
	if got := tel.Get("hybrid-no-batt", telemetry.DerMeter); got == nil || got.RawW != 1000 {
		t.Errorf("meter still expected; got %+v", got)
	}
	if got := tel.Get("hybrid-no-batt", telemetry.DerPV); got == nil || got.RawW != -500 {
		t.Errorf("pv still expected; got %+v", got)
	}
	// Driver is alive — health success must still be recorded so the
	// watchdog doesn't flip it offline.
	h := tel.DriverHealthMut("hybrid-no-batt")
	if h == nil || h.TickCount == 0 {
		t.Errorf("expected health tick recorded; got %+v", h)
	}
}

func TestEmitBatteryAllowedForTelemetryOnlyDriver(t *testing.T) {
	tel := telemetry.NewStore()
	env := NewHostEnv("read-only-gateway", tel)
	env.BatteryTelemetryOnly = true

	if err := env.emitTelemetry([]byte(`{"type":"battery","w":750,"soc":0.61}`)); err != nil {
		t.Fatalf("emitTelemetry: %v", err)
	}
	got := tel.Get("read-only-gateway", telemetry.DerBattery)
	if got == nil || got.RawW != 750 || got.SoC == nil || *got.SoC != 0.61 {
		t.Fatalf("telemetry-only battery reading = %+v, want w=750 soc=0.61", got)
	}
}

func TestEmitBatteryPassesWhenCapacitySet(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.lua")
	src := `
function driver_init(config) end
function driver_poll()
    host.emit("battery", { w = -500, soc = 0.42 })
    return 1000
end
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	env := NewHostEnv("real-batt", tel)
	env.BatteryCapacityWh = 9600

	d, err := NewLuaDriver(path, env)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()

	if err := d.Init(context.Background(), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := d.Poll(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}

	bat := tel.Get("real-batt", telemetry.DerBattery)
	if bat == nil || bat.SoC == nil || *bat.SoC != 0.42 {
		t.Errorf("battery reading should pass through; got %+v", bat)
	}
}

func TestHostEmitRejectsInvalidTelemetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.lua")
	src := `
function driver_init(config) end
function driver_poll()
    local pv_err = host.emit("pv", { w = 500 })
    assert(pv_err ~= nil, "positive pv should be rejected")
    local bat_err = host.emit("battery", { w = 0, soc = 42 })
    assert(bat_err ~= nil, "battery soc percent should be rejected")
    local missing_w_err = host.emit("meter", { l1_w = 10 })
    assert(missing_w_err ~= nil, "meter without w should be rejected")
	    local metric_err = host.emit_metric("bad_metric", 0/0)
	    assert(metric_err ~= nil, "non-finite metric should be rejected")
	    host.emit("vehicle", { soc = 55 })
	    host.emit("v2x_charger", { w = -2500, vehicle_soc = 0.44, connected = true, dc_w = -2600 })
	    host.emit("pv", { w = -500 })
	    return 1000
	end
`
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	env := NewHostEnv("boundary", tel)
	env.BatteryCapacityWh = 9600

	d, err := NewLuaDriver(path, env)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer d.Cleanup()

	if err := d.Init(context.Background(), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := d.Poll(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}

	if got := tel.Get("boundary", telemetry.DerBattery); got != nil {
		t.Fatalf("invalid battery reading should be dropped, got %+v", got)
	}
	if got := tel.Get("boundary", telemetry.DerMeter); got != nil {
		t.Fatalf("missing-w meter reading should be dropped, got %+v", got)
	}
	if got := tel.Get("boundary", telemetry.DerPV); got == nil || got.RawW != -500 {
		t.Fatalf("valid negative pv reading should pass, got %+v", got)
	}
	if got := tel.Get("boundary", telemetry.DerVehicle); got == nil || got.SoC == nil || *got.SoC != 0.55 {
		t.Fatalf("vehicle percent soc should convert to 0.55, got %+v", got)
	}
	if got := tel.Get("boundary", telemetry.DerV2X); got == nil || got.RawW != -2500 || got.SoC == nil || *got.SoC != 0.44 {
		t.Fatalf("v2x signed reading should pass and expose vehicle_soc, got %+v", got)
	}
	for _, sample := range tel.FlushSamples() {
		if sample.Metric == "bad_metric" {
			t.Fatalf("non-finite metric must not be buffered: %+v", sample)
		}
	}
}

func TestLuaDriverMissingFile(t *testing.T) {
	env := NewHostEnv("test", telemetry.NewStore())
	_, err := NewLuaDriver("/nonexistent/path.lua", env)
	if err == nil {
		t.Error("expected error for missing file")
	}
}

func TestLuaDriverSyntaxError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.lua")
	os.WriteFile(path, []byte("function (x"), 0644)
	env := NewHostEnv("bad", telemetry.NewStore())
	_, err := NewLuaDriver(path, env)
	if err == nil {
		t.Error("expected parse error")
	}
}
