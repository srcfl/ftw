package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverrepo"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
)

// fakeModbus is a no-op Modbus capability — the fingerprint orchestration
// only needs the factory to hand back something non-nil; the tri-state
// verdict logic itself is exercised in the drivers package against real
// register layouts. Reads return a single zero register.
type fakeModbus struct{}

func (fakeModbus) Read(uint16, uint16, int32) ([]uint16, error) { return []uint16{0}, nil }
func (fakeModbus) WriteSingle(uint16, uint16) error             { return nil }
func (fakeModbus) WriteMulti(uint16, []uint16) error            { return nil }
func (fakeModbus) Close() error                                 { return nil }

// writeFingerprintDriver drops a catalog-shaped .lua file with the given
// protocols and driver_fingerprint body into dir.
func writeFingerprintDriver(t *testing.T, dir, filename, name, protocols, fpBody string) {
	t.Helper()
	src := "DRIVER = {\n" +
		"  id = \"" + filename + "\",\n" +
		"  name = \"" + name + "\",\n" +
		"  protocols = { " + protocols + " },\n" +
		"}\n" +
		"function driver_fingerprint()\n" + fpBody + "\nend\n"
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(src), 0o644); err != nil {
		t.Fatalf("write %s: %v", filename, err)
	}
}

func TestFingerprintEndpointFormatsIPv6(t *testing.T) {
	if got := fingerprintEndpoint("modbus", "fd00::5", 502); got != "modbus://[fd00::5]:502" {
		t.Fatalf("Modbus endpoint = %q, want modbus://[fd00::5]:502", got)
	}
	if got := fingerprintEndpoint("http", "fd00::5", 80); got != "http://[fd00::5]:80" {
		t.Fatalf("HTTP endpoint = %q, want http://[fd00::5]:80", got)
	}
}

// A port scan finds a protocol, so only drivers that speak it are probed, and
// only the drivers that claim the device come back, the surest one first.
func TestEnrichScanProbesTheRightDriversAndRanksMatches(t *testing.T) {
	dir := t.TempDir()
	writeFingerprintDriver(t, dir, "a_unsure.lua", "Unsure", `"modbus"`,
		`return true, { confidence = 0.4 }`)
	// Below the confidence that ends the asking, so both answer.
	writeFingerprintDriver(t, dir, "b_sure.lua", "Sure", `"modbus"`,
		`return true, { confidence = 0.8 }`)
	writeFingerprintDriver(t, dir, "decline.lua", "Decliner", `"modbus"`,
		`return false`)
	writeFingerprintDriver(t, dir, "mqttonly.lua", "MqttOnly", `"mqtt"`,
		`return true`)

	srv := New(&Deps{
		DriverDir: dir,
		DriverModbusFactory: func(string, *config.ModbusConfig) (drivers.ModbusCap, error) {
			return fakeModbus{}, nil
		},
	})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{{IP: "10.0.0.7", Port: 502, Protocol: "modbus"}})
	if len(out) != 1 || len(out[0].Matches) != 2 ||
		out[0].Matches[0].Driver != "b_sure.lua" || out[0].Matches[1].Driver != "a_unsure.lua" {
		t.Fatalf("scan = %+v, want b_sure.lua then a_unsure.lua", out)
	}
}

// A host that answers the port scan but refuses the probe stays in the list
// without a match.
func TestEnrichScanKeepsDeviceWhenModbusDialFails(t *testing.T) {
	dir := t.TempDir()
	writeFingerprintDriver(t, dir, "match.lua", "Matcher", `"modbus"`, `return true`)

	srv := New(&Deps{
		DriverDir: dir,
		DriverModbusFactory: func(string, *config.ModbusConfig) (drivers.ModbusCap, error) {
			return nil, errors.New("dial tcp: connection refused")
		},
	})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{{IP: "10.0.0.7", Port: 502, Protocol: "modbus"}})
	if len(out) != 1 || out[0].IP != "10.0.0.7" || len(out[0].Matches) != 0 {
		t.Fatalf("scan = %+v, want the device with no match", out)
	}
}

// HTTP probes need no factory. Without a Modbus factory a Modbus device
// passes through with no match.
func TestEnrichScanWithoutModbusFactory(t *testing.T) {
	dir := t.TempDir()
	writeFingerprintDriver(t, dir, "httpdrv.lua", "HttpDrv", `"http"`,
		`return true, { make = "Webby" }`)
	writeFingerprintDriver(t, dir, "modbusdrv.lua", "ModbusDrv", `"modbus"`,
		`return true`)

	srv := New(&Deps{DriverDir: dir})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{
		{IP: "10.0.0.9", Port: 80, Protocol: "http"},
		{IP: "10.0.0.7", Port: 502, Protocol: "modbus"},
	})
	if len(out) != 2 {
		t.Fatalf("got %d devices, want 2", len(out))
	}
	if m := out[0].Matches; len(m) != 1 || m[0].Driver != "httpdrv.lua" || m[0].Make != "Webby" {
		t.Errorf("http matches = %+v, want one httpdrv.lua/Webby match", m)
	}
	if len(out[1].Matches) != 0 {
		t.Errorf("modbus matches = %+v, want none", out[1].Matches)
	}
}

// The /api/scan?fingerprint=1 enrichment attaches matches to Modbus hosts
// and leaves non-Modbus hosts (and the bare FoundDevice shape) untouched.
func TestEnrichScanWithFingerprints(t *testing.T) {
	dir := t.TempDir()
	writeFingerprintDriver(t, dir, "match.lua", "Matcher", `"modbus"`,
		`return true, { make = "FakeCo", confidence = 0.9 }`)

	srv := New(&Deps{
		DriverDir: dir,
		DriverModbusFactory: func(string, *config.ModbusConfig) (drivers.ModbusCap, error) {
			return fakeModbus{}, nil
		},
	})

	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{
		{IP: "10.0.0.7", Port: 502, Protocol: "modbus"},
		{IP: "10.0.0.8", Port: 1883, Protocol: "mqtt"},
	})
	if len(out) != 2 {
		t.Fatalf("got %d devices, want 2", len(out))
	}
	// Modbus host carries the match, with FoundDevice fields preserved.
	mb := out[0]
	if mb.IP != "10.0.0.7" || mb.Port != 502 {
		t.Errorf("modbus device fields lost: %+v", mb.FoundDevice)
	}
	if len(mb.Matches) != 1 || mb.Matches[0].Make != "FakeCo" {
		t.Fatalf("modbus matches = %+v, want one FakeCo match", mb.Matches)
	}
	// Non-Modbus host is passed through with no matches attached.
	if len(out[1].Matches) != 0 {
		t.Errorf("mqtt device got matches = %+v, want none", out[1].Matches)
	}
}

// A driver the signed channel has replaced is probed with the channel's
// file, as it runs. The bundled solis.lua of a release has no fingerprint;
// the channel's copy recognises the Solis. Probing the bundled copy left a
// Solis hybrid on port 502 as "something FTW does not know yet".
func TestEnrichScanProbesTheChannelsCopyOfADriver(t *testing.T) {
	root := t.TempDir()
	bundled := filepath.Join(root, "bundled")
	if err := os.MkdirAll(bundled, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFingerprintDriver(t, bundled, "solis.lua", "Solis hybrid inverter", `"modbus"`, `return nil`)
	repo := driverrepo.New(nil, root, nil)
	channel := repo.EffectiveDir()
	if err := os.MkdirAll(channel, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFingerprintDriver(t, channel, "solis.lua", "Solis hybrid inverter", `"modbus"`,
		`return true, { make = "Ginlong Solis", confidence = 0.9 }`)

	srv := New(&Deps{
		DriverDir:        bundled,
		DriverRepository: repo,
		DriverModbusFactory: func(string, *config.ModbusConfig) (drivers.ModbusCap, error) {
			return fakeModbus{}, nil
		},
	})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{{IP: "192.168.68.120", Port: 502, Protocol: "modbus"}})
	if len(out) != 1 || len(out[0].Matches) != 1 || out[0].Matches[0].Driver != "solis.lua" {
		t.Fatalf("scan = %+v, want the channel's solis.lua to recognise the inverter", out)
	}
}
