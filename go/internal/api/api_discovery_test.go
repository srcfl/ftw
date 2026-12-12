package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
)

const discoveryInverterLua = `DRIVER = {
  host_api_min = 1,
  host_api_max = 1,
  id           = "sunwise",
  name         = "Sunwise hybrid",
  manufacturer = "Sunwise",
  version      = "1.0.0",
  protocols    = { "modbus" },
  capabilities = { "meter", "pv", "battery" },
  connection_defaults = { port = 502, unit_id = 3 },
}
`

const discoveryMeterLua = `DRIVER = {
  host_api_min = 1,
  host_api_max = 1,
  id           = "gridmeter",
  name         = "Grid meter",
  manufacturer = "Meters AB",
  version      = "1.0.0",
  protocols    = { "modbus" },
  capabilities = { "meter" },
  read_only    = true,
}
`

// discoveryServer is a box with stored settings, a catalog of two Modbus
// drivers, and a look that finds what the test says.
func discoveryServer(t *testing.T, found []scannedDevice) *Server {
	t.Helper()
	s, _ := setupTestServer(t)
	dir := t.TempDir()
	for name, body := range map[string]string{"sunwise.lua": discoveryInverterLua, "gridmeter.lua": discoveryMeterLua} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.deps.DriverDir = dir
	s.discoveryLook = func(context.Context) ([]scannedDevice, error) { return found, nil }
	return s
}

func found(ip string, port int, protocol string, drivers ...string) scannedDevice {
	d := scannedDevice{FoundDevice: scanner.FoundDevice{IP: ip, Port: port, Protocol: protocol}}
	for _, name := range drivers {
		d.Matches = append(d.Matches, matchOf(name))
	}
	return d
}

func matchOf(filename string) drivers.Fingerprint {
	return drivers.Fingerprint{Driver: filename, Match: drivers.MatchYes, Model: "Model 10", Confidence: 1}
}

// discovered starts a look and reads it until it is done.
func discovered(t *testing.T, s *Server) discoveryReply {
	t.Helper()
	w, _ := setupCall(t, s, http.MethodPost, "/api/discovery", nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		w, _ = setupCall(t, s, http.MethodGet, "/api/discovery", nil)
		var reply discoveryReply
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.State != discoveryScanning {
			return reply
		}
		if time.Now().After(deadline) {
			t.Fatal("the look did not end")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestALookOffersEachRecognisedModbusDeviceAsTheSetupPageWouldAddIt(t *testing.T) {
	s := discoveryServer(t, []scannedDevice{
		found("192.168.1.20", 502, "modbus", "sunwise.lua"),
		found("192.168.1.21", 1502, "modbus", "gridmeter.lua"),
		found("192.168.1.30", 502, "modbus"), // a Modbus port nobody recognised
		found("192.168.1.40", 80, "http", "sunwise.lua"),
	})
	w, _ := setupCall(t, s, http.MethodGet, "/api/discovery", nil)
	var idle discoveryReply
	_ = json.Unmarshal(w.Body.Bytes(), &idle)
	if idle.State != discoveryIdle || len(idle.Devices) != 0 {
		t.Fatalf("before a look: %+v", idle)
	}

	reply := discovered(t, s)
	if reply.State != discoveryDone || len(reply.Devices) != 4 || reply.SiteMeter {
		t.Fatalf("%+v", reply)
	}
	inverter := reply.Devices[0].Suggestion
	if inverter == nil || inverter.Name != "Sunwise hybrid" || inverter.Model != "Model 10" || inverter.Configured != "" {
		t.Fatalf("inverter %+v", inverter)
	}
	d := inverter.Driver
	if d.Name != "sunwise" || filepath.Base(d.Lua) != "sunwise.lua" || d.Capabilities.Modbus == nil ||
		*d.Capabilities.Modbus != (config.ModbusConfig{Host: "192.168.1.20", Port: 502, UnitID: 3}) || d.BatteryTelemetryOnly {
		t.Fatalf("inverter driver %+v %+v", d, d.Capabilities.Modbus)
	}
	meter := reply.Devices[1].Suggestion
	if meter == nil || meter.Driver.Capabilities.Modbus.Port != 1502 || meter.Driver.Capabilities.Modbus.UnitID != 1 {
		t.Fatalf("meter %+v", meter)
	}
	// Nothing recognised, or not Modbus: listed, nothing offered.
	if reply.Devices[2].Suggestion != nil || reply.Devices[3].Suggestion != nil {
		t.Fatalf("offered %+v %+v", reply.Devices[2].Suggestion, reply.Devices[3].Suggestion)
	}
}

func TestAnOwnerAddsTheDevicesOneAtATime(t *testing.T) {
	s := discoveryServer(t, []scannedDevice{
		found("192.168.1.20", 502, "modbus", "sunwise.lua"),
		found("192.168.1.21", 502, "modbus", "gridmeter.lua"),
	})
	reply := discovered(t, s)

	w, added := setupCall(t, s, http.MethodPost, "/api/devices/add",
		map[string]any{"driver": reply.Devices[1].Suggestion.Driver, "site_meter": true})
	if w.Code != http.StatusOK || added["name"] != "gridmeter" {
		t.Fatalf("add the meter: %d %s", w.Code, w.Body.String())
	}
	w, added = setupCall(t, s, http.MethodPost, "/api/devices/add",
		map[string]any{"driver": reply.Devices[0].Suggestion.Driver})
	if w.Code != http.StatusOK || added["name"] != "sunwise" {
		t.Fatalf("add the inverter: %d %s", w.Code, w.Body.String())
	}

	// Saved, live, and on disk, with the meter measuring the whole home.
	saved, err := config.Load(s.deps.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []*config.Config{s.deps.Cfg, saved} {
		if len(cfg.Drivers) != 2 {
			t.Fatalf("drivers %+v", cfg.Drivers)
		}
		byName := map[string]config.Driver{}
		for _, d := range cfg.Drivers {
			byName[d.Name] = d
		}
		if !byName["gridmeter"].IsSiteMeter || byName["sunwise"].IsSiteMeter {
			t.Fatalf("site meter %+v", byName)
		}
	}
	if s.deps.Cfg.Site.Name != "Before" || s.deps.Cfg.EVCharger == nil {
		t.Fatal("adding a device changed other settings")
	}
	if pw, _ := s.deps.State.LoadConfig("ev_charger_password"); pw != "before-secret" {
		t.Fatal("adding a device lost a saved credential")
	}

	// The next read offers them as set up, and the home has its meter.
	reply = discovered(t, s)
	if !reply.SiteMeter || reply.Devices[0].Suggestion.Configured != "sunwise" || reply.Devices[1].Suggestion.Configured != "gridmeter" {
		t.Fatalf("after: %+v", reply)
	}
	// The same device again is refused, by its name.
	w, again := setupCall(t, s, http.MethodPost, "/api/devices/add", map[string]any{"driver": reply.Devices[0].Suggestion.Driver})
	if w.Code != http.StatusConflict || again["name"] != "sunwise" {
		t.Fatalf("again: %d %s", w.Code, w.Body.String())
	}
}

func TestADeviceTheRouteDoesNotAddIsRefused(t *testing.T) {
	s := discoveryServer(t, []scannedDevice{found("192.168.1.20", 502, "modbus", "sunwise.lua")})
	good := discovered(t, s).Devices[0].Suggestion.Driver
	for name, change := range map[string]func(d *config.Driver){
		"a driver not in the catalog": func(d *config.Driver) { d.Lua = "elsewhere.lua" },
		"an address on the internet":  func(d *config.Driver) { d.Capabilities.Modbus.Host = "8.8.8.8" },
		"a host name":                 func(d *config.Driver) { d.Capabilities.Modbus.Host = "inverter.example.com" },
		"a Unit ID Modbus lacks":      func(d *config.Driver) { d.Capabilities.Modbus.UnitID = 300 },
		"HTTP as well":                func(d *config.Driver) { d.Capabilities.HTTP = &config.HTTPCapability{} },
		"a setting of its own":        func(d *config.Driver) { d.Config = map[string]any{"password": "x"} },
		"no name":                     func(d *config.Driver) { d.Name = " " },
	} {
		d := good
		mb := *good.Capabilities.Modbus
		d.Capabilities.Modbus = &mb
		change(&d)
		w, _ := setupCall(t, s, http.MethodPost, "/api/devices/add", map[string]any{"driver": d})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if len(s.deps.Cfg.Drivers) != 0 {
		t.Fatalf("added %+v", s.deps.Cfg.Drivers)
	}
}

func TestALookThatFailsSaysWhy(t *testing.T) {
	s := discoveryServer(t, nil)
	s.discoveryLook = func(context.Context) ([]scannedDevice, error) { return nil, os.ErrPermission }
	reply := discovered(t, s)
	if reply.State != discoveryFailed || reply.Error == "" {
		t.Fatalf("%+v", reply)
	}
}

func TestTheDiscoveryRoutesAreTheOwners(t *testing.T) {
	s := discoveryServer(t, nil)
	// Looking is the owner's alone and changes nothing: no fresh Face ID.
	// Adding a device asks for one.
	for route, noStepUp := range map[string]bool{"POST /api/discovery": true, "GET /api/discovery": true, "POST /api/devices/add": false} {
		if mark, ok := s.marks[route]; !ok || mark.tier != Configure || mark.replacesAll || mark.noStepUp != noStepUp {
			t.Fatalf("%s: %+v", route, mark)
		}
	}
}

func TestAVersionIsComparedByItsNumbers(t *testing.T) {
	for _, c := range []struct {
		v, min string
		want   bool
	}{{"1.0.2", "1.0.2", true}, {"1.0.10", "1.0.2", true}, {"1.0.1", "1.0.2", false}, {"2.0.0-beta", "1.9.9", true}, {"x", "1.0.0", false}} {
		if got := versionAtLeast(c.v, c.min); got != c.want {
			t.Fatalf("%s >= %s: %v", c.v, c.min, got)
		}
	}
}
