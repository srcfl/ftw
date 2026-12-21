package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
)

// knows is a fingerprint that takes a device whose holding register 30051
// reads 8001, and says how sure it is.
func knows(confidence string) string {
	return `function driver_fingerprint()
  local ok, r = pcall(host.modbus_read, 30051, 1, "holding")
  if not ok or r == nil then return nil end
  if r[1] ~= 8001 then return false end
  return true, { make = "SMA", confidence = ` + confidence + ` }
end`
}

func candidateUnits(s *Server, protocol string, port int) []string {
	var out []string
	for _, c := range s.fingerprintCandidates(protocol, port) {
		out = append(out, fmt.Sprintf("%s@%d", c.entry.Filename, c.unit))
	}
	return out
}

// A driver is asked on each Unit ID it names, and on the one it is set up
// with when it names none. Those on Unit ID 1 come first for every driver:
// it is where most devices are, and a device that says nothing to another
// Unit ID costs the look a wait.
func TestFingerprintCandidatesComeOnceForEachUnitID(t *testing.T) {
	dir := t.TempDir()
	writeDriverNaming(t, dir, "plain.lua", "modbus", "", claimsUnsure)
	writeDriverNaming(t, dir, "sma.lua", "modbus", "  unit_ids = { 1, 3 },\n  connection_defaults = { port = 502, unit_id = 3 },\n", claimsUnsure)
	writeDriverNaming(t, dir, "victron.lua", "modbus", "  connection_defaults = { port = 502, unit_id = 100 },\n", claimsUnsure)
	writeDriverNaming(t, dir, "web.lua", "http", "  unit_ids = { 1, 3 },\n", claimsUnsure)
	srv := New(&Deps{DriverDir: dir})

	want := []string{"plain.lua@1", "sma.lua@1", "sma.lua@3", "victron.lua@100"}
	if got := candidateUnits(srv, "modbus", 502); !slices.Equal(got, want) {
		t.Errorf("asked %v, want %v", got, want)
	}
	// Unit IDs are Modbus's: a driver over HTTP is asked once.
	if got := candidateUnits(srv, "http", 80); !slices.Equal(got, []string{"web.lua@1"}) {
		t.Errorf("over HTTP asked %v, want web.lua once", got)
	}
}

func lookAt(t *testing.T, dir string, device *askedDevice) []drivers.Fingerprint {
	t.Helper()
	srv := New(&Deps{DriverDir: dir, DriverModbusFactory: device.factory})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{{IP: "192.168.1.40", Port: 502, Protocol: "modbus"}})
	return out[0].Matches
}

// The match says which Unit ID the device answered on: where the factory
// put it, or where an installer did.
func TestALookFindsADeviceOnTheUnitIDItAnswers(t *testing.T) {
	dir := t.TempDir()
	writeDriverNaming(t, dir, "sma.lua", "modbus", "  unit_ids = { 1, 3 },\n  connection_defaults = { port = 502, unit_id = 3 },\n", knows("0.95"))
	for _, unit := range []int{1, 3} {
		device := &askedDevice{unit: unit, holding: map[uint16]uint16{30051: 8001}}
		got := lookAt(t, dir, device)
		if len(got) != 1 || got[0].Driver != "sma.lua" || got[0].UnitID != unit {
			t.Fatalf("a device on Unit ID %d: matches = %+v, want sma.lua on %d", unit, got, unit)
		}
		if unit == 1 {
			if n := device.times(3, "holding", 30051, 1); n != 0 {
				t.Errorf("a device found on Unit ID 1 was asked on 3 as well, %d times", n)
			}
		}
	}
}

// A driver that knows the device on one Unit ID is not asked on its next,
// sure or not: the same driver would be offered twice.
func TestADriverThatRecognisedTheDeviceIsNotAskedOnItsNextUnitID(t *testing.T) {
	dir := t.TempDir()
	writeDriverNaming(t, dir, "sma.lua", "modbus", "  unit_ids = { 1, 3 },\n", `function driver_fingerprint() return true, { confidence = 0.5 } end`)
	device := &askedDevice{holding: map[uint16]uint16{}}
	srv := New(&Deps{DriverDir: dir, DriverModbusFactory: device.factory})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{{IP: "192.168.1.40", Port: 502, Protocol: "modbus"}})
	if got := out[0].Matches; len(got) != 1 || got[0].UnitID != 1 {
		t.Fatalf("matches = %+v, want sma.lua once, on Unit ID 1", got)
	}
}

// A driver that names no Unit IDs is asked where it is set up, as before.
func TestALookAsksADriverThatNamesNoneOnItsOwnUnitID(t *testing.T) {
	dir := t.TempDir()
	writeDriverNaming(t, dir, "sma.lua", "modbus", "  connection_defaults = { port = 502, unit_id = 3 },\n", knows("0.95"))
	onThree := &askedDevice{unit: 3, holding: map[uint16]uint16{30051: 8001}}
	if got := lookAt(t, dir, onThree); len(got) != 1 || got[0].UnitID != 3 {
		t.Fatalf("matches = %+v, want sma.lua on Unit ID 3", got)
	}
	onOne := &askedDevice{unit: 1, holding: map[uint16]uint16{30051: 8001}}
	if got := lookAt(t, dir, onOne); len(got) != 0 {
		t.Fatalf("a device on Unit ID 1 matched %+v with a driver that is asked on 3 alone", got)
	}
	if n := onOne.times(1, "holding", 30051, 1); n != 0 {
		t.Errorf("the device was asked on Unit ID 1 %d times by a driver set up on 3", n)
	}
}

// The device is offered on the Unit ID it answered on, not on the one the
// catalog gives the driver, and a device already set up there is known.
func TestTheOfferedDeviceIsOnTheUnitIDItAnsweredOn(t *testing.T) {
	catalog := []drivers.CatalogEntry{{
		ID: "sma", Name: "SMA hybrid inverter", Filename: "sma.lua", Path: "drivers/sma.lua",
		Protocols: []string{"modbus"}, UnitIDs: []int{1, 3},
		ConnectionDefaults: map[string]any{"port": int64(502), "unit_id": int64(3)},
	}}
	found := func(unit int) scannedDevice {
		return scannedDevice{FoundDevice: scanner.FoundDevice{IP: "192.168.1.40", Port: 502, Protocol: "modbus"},
			Matches: []drivers.Fingerprint{{Driver: "sma.lua", Match: drivers.MatchYes, Confidence: 0.95, UnitID: unit}}}
	}
	for unit, want := range map[int]int{1: 1, 3: 3, 0: 3} {
		sug := suggestDevice(found(unit), catalog, nil, map[string]bool{})
		if sug == nil || sug.Driver.Capabilities.Modbus.UnitID != want {
			t.Errorf("a match on Unit ID %d is offered as %+v, want Unit ID %d", unit, sug, want)
		}
	}

	live := []config.Driver{{Name: "my-sma", Lua: "drivers/sma.lua"}}
	live[0].Capabilities.Modbus = &config.ModbusConfig{Host: "192.168.1.40", Port: 502, UnitID: 1}
	if sug := suggestDevice(found(1), catalog, live, map[string]bool{}); sug == nil || sug.Configured != "my-sma" {
		t.Errorf("the device set up on Unit ID 1 is not known as set up: %+v", sug)
	}
	if sug := suggestDevice(found(3), catalog, live, map[string]bool{}); sug == nil || sug.Configured != "" {
		t.Errorf("a device on Unit ID 3 is taken for the one set up on 1: %+v", sug)
	}
}
