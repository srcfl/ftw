package api

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
)

// writeDriverNaming drops a driver with the DRIVER lines in meta, for
// protocol, whose fingerprint claims every device without being sure.
func writeDriverNaming(t *testing.T, dir, filename, protocol, meta, hook string) {
	t.Helper()
	src := "DRIVER = {\n  id = \"" + filename + "\",\n  name = \"" + filename + "\",\n" +
		"  protocols = { \"" + protocol + "\" },\n" + meta + "}\n" + hook + "\n"
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

const claimsUnsure = "function driver_fingerprint() return true, { confidence = 0.5 } end"

// driversOnPorts is a catalog with a driver of each kind: one that says
// nothing of ports, one set up on a port of its own, two that name theirs,
// one that names a port and cannot recognise anything, and two over HTTP.
func driversOnPorts(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeDriverNaming(t, dir, "plain.lua", "modbus", "", claimsUnsure)
	writeDriverNaming(t, dir, "logger.lua", "modbus", "  connection_defaults = { port = 8899, unit_id = 1 },\n", claimsUnsure)
	writeDriverNaming(t, dir, "huawei.lua", "modbus", "  ports = { 502, 6607 },\n  connection_defaults = { port = 502, unit_id = 1 },\n", claimsUnsure)
	writeDriverNaming(t, dir, "solaredge.lua", "modbus", "  ports = { 502, 1502 },\n  connection_defaults = { port = 502, unit_id = 1 },\n", claimsUnsure)
	writeDriverNaming(t, dir, "blind.lua", "modbus", "  ports = { 6607 },\n", "-- recognises nothing")
	writeDriverNaming(t, dir, "web.lua", "http", "", claimsUnsure)
	writeDriverNaming(t, dir, "web8080.lua", "http", "  ports = { 8080 },\n", claimsUnsure)
	return dir
}

func candidateFiles(s *Server, protocol string, port int) []string {
	var files []string
	for _, c := range s.fingerprintCandidates(protocol, port) {
		files = append(files, c.entry.Filename)
	}
	slices.Sort(files)
	return files
}

// A driver is asked about a port it names. Before, every Modbus driver was
// asked about every open Modbus port: a Huawei dongle on 6607 was read by
// the SolarEdge, Solis, SMA and Victron drivers too, and port 1502 by Huawei's.
func TestFingerprintCandidatesAreTheDriversThatNameThePort(t *testing.T) {
	srv := New(&Deps{DriverDir: driversOnPorts(t)})
	for name, tc := range map[string]struct {
		protocol string
		port     int
		want     []string
	}{
		"6607 is the Huawei's":                                     {"modbus", 6607, []string{"huawei.lua"}},
		"1502 is the SolarEdge's":                                  {"modbus", 1502, []string{"solaredge.lua"}},
		"502 is every driver's that names it or none":              {"modbus", 502, []string{"huawei.lua", "plain.lua", "solaredge.lua"}},
		"a driver's own default port":                              {"modbus", 8899, []string{"logger.lua"}},
		"over HTTP a driver that names no port is asked about any": {"http", 80, []string{"web.lua"}},
		"over HTTP a named port adds its driver":                   {"http", 8080, []string{"web.lua", "web8080.lua"}},
	} {
		if got := candidateFiles(srv, tc.protocol, tc.port); !slices.Equal(got, tc.want) {
			t.Errorf("%s: asked %v, want %v", name, got, tc.want)
		}
	}
}

// A port no driver names is asked of them all, as before. A box can hold an
// older file of a driver, from before drivers named their ports, and the
// device on that port must still be found.
func TestAPortNoDriverNamesIsAskedOfEveryDriver(t *testing.T) {
	srv := New(&Deps{DriverDir: driversOnPorts(t)})
	want := []string{"huawei.lua", "logger.lua", "plain.lua", "solaredge.lua"}
	if got := candidateFiles(srv, "modbus", 10502); !slices.Equal(got, want) {
		t.Fatalf("asked %v, want every Modbus driver %v", got, want)
	}

	old := t.TempDir()
	writeDriverNaming(t, old, "huawei.lua", "modbus", "  connection_defaults = { port = 502, unit_id = 1 },\n", claimsUnsure)
	writeDriverNaming(t, old, "solis.lua", "modbus", "", claimsUnsure)
	if got := candidateFiles(New(&Deps{DriverDir: old}), "modbus", 6607); !slices.Equal(got, []string{"huawei.lua", "solis.lua"}) {
		t.Fatalf("with files from before ports were named, 6607 asked %v, want both drivers", got)
	}
}

// The look itself: what a device on 6607 and one on 1502 are matched with.
func TestALookAsksOnlyTheDriversOfThePort(t *testing.T) {
	srv := New(&Deps{DriverDir: driversOnPorts(t), DriverModbusFactory: func(string, *config.ModbusConfig) (drivers.ModbusCap, error) {
		return fakeModbus{}, nil
	}})
	out := srv.enrichScanWithFingerprints([]scanner.FoundDevice{
		{IP: "192.168.1.40", Port: 6607, Protocol: "modbus"},
		{IP: "192.168.1.41", Port: 1502, Protocol: "modbus"},
		{IP: "192.168.1.42", Port: 502, Protocol: "modbus"},
	})
	matched := func(i int) []string {
		var files []string
		for _, m := range out[i].Matches {
			files = append(files, m.Driver)
		}
		slices.Sort(files)
		return files
	}
	if got := matched(0); !slices.Equal(got, []string{"huawei.lua"}) {
		t.Errorf("port 6607 matched %v, want huawei.lua alone", got)
	}
	if got := matched(1); !slices.Equal(got, []string{"solaredge.lua"}) {
		t.Errorf("port 1502 matched %v, want solaredge.lua alone", got)
	}
	if got := matched(2); !slices.Equal(got, []string{"huawei.lua", "plain.lua", "solaredge.lua"}) {
		t.Errorf("port 502 matched %v, want the three drivers on 502", got)
	}
}
