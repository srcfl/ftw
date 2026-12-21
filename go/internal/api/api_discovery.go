package api

// Device discovery for the app (proposed, with Bluetooth setup). Right after
// an owner's phone pairs with a new box it asks the box to look for devices on
// the home's network, and adds the ones a driver recognises, one at a time.
//
// The phone reaches the box through FTW Cloud's tunnel, whose API passthrough
// answers within 15 s, and a look takes longer: POST /api/discovery starts one
// in the background and GET /api/discovery says how far it got. A Modbus
// device a driver recognises comes with the driver block the box would save
// for it, built as the box's setup page builds one (web/device-flow.js,
// newDriver and setAddress), so the phone needs to know nothing of drivers.
// The phone tries the block with POST /api/drivers/test and adds it with POST
// /api/devices/add, which saves through the same path as POST /api/config.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/scanner"
)

// discoveryPatience bounds one look: the port scan of each /24 and a
// fingerprint sweep of every Modbus host it found.
const discoveryPatience = 4 * time.Minute

// The states of a look.
const (
	discoveryIdle     = "idle"
	discoveryScanning = "scanning"
	discoveryDone     = "done"
	discoveryFailed   = "failed"
)

// discoveryJob is the last look the box made, kept until the next one.
type discoveryJob struct {
	mu       sync.Mutex
	state    string
	started  time.Time
	finished time.Time
	err      string
	found    []scannedDevice
}

// deviceSuggestion is a recognised device as the phone offers it.
type deviceSuggestion struct {
	// Name is the driver's own name for the device, Manufacturer its maker.
	Name         string `json:"name"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Model        string `json:"model,omitempty"`
	// Capabilities says what it reads: meter, pv, battery, ev...
	Capabilities []string `json:"capabilities,omitempty"`
	// Configured names the driver already set up for this address, when
	// one is.
	Configured string `json:"configured,omitempty"`
	// Driver is the block the phone tries and adds as it is.
	Driver config.Driver `json:"driver"`
}

// discoveredDevice is one device the look found.
type discoveredDevice struct {
	IP         string            `json:"ip"`
	Hostname   string            `json:"hostname,omitempty"`
	Port       int               `json:"port"`
	Protocol   string            `json:"protocol"`
	Suggestion *deviceSuggestion `json:"suggestion,omitempty"`
}

// discoveryReply is what GET /api/discovery answers.
type discoveryReply struct {
	State      string `json:"state"`
	StartedMs  int64  `json:"started_ms,omitempty"`
	FinishedMs int64  `json:"finished_ms,omitempty"`
	Error      string `json:"error,omitempty"`
	// SiteMeter is true once a configured device measures the whole home.
	SiteMeter bool               `json:"site_meter"`
	Devices   []discoveredDevice `json:"devices"`
}

// POST /api/discovery starts a look, unless one runs, and answers at once.
func (s *Server) handleDiscoveryStart(w http.ResponseWriter, r *http.Request) {
	job := &s.discovery
	job.mu.Lock()
	if job.state != discoveryScanning {
		job.state, job.started, job.finished, job.err, job.found = discoveryScanning, time.Now(), time.Time{}, "", nil
		go s.runDiscovery()
	}
	job.mu.Unlock()
	writeJSON(w, http.StatusAccepted, s.discoveryNow())
}

// GET /api/discovery says how the last look went. What a device is offered
// as is worked out at each read, so a device added since shows as set up.
func (s *Server) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.discoveryNow())
}

func (s *Server) runDiscovery() {
	ctx, cancel := context.WithTimeout(context.Background(), discoveryPatience)
	defer cancel()
	found, err := s.lookForDevices(ctx)
	job := &s.discovery
	job.mu.Lock()
	defer job.mu.Unlock()
	job.finished = time.Now()
	if err != nil {
		job.state, job.err = discoveryFailed, err.Error()
		slog.Warn("discovery: the look for devices failed", "err", err)
		return
	}
	job.state, job.found = discoveryDone, found
	slog.Info("discovery: looked for devices on the home's network", "found", len(found),
		"took", job.finished.Sub(job.started).Round(time.Second).String())
}

// lookForDevices is the port scan and the fingerprint sweep; a test sets
// its own.
func (s *Server) lookForDevices(ctx context.Context) ([]scannedDevice, error) {
	if s.discoveryLook != nil {
		return s.discoveryLook(ctx)
	}
	found, err := scanner.Scan(ctx)
	if err != nil {
		return nil, err
	}
	return s.enrichScanWithFingerprintsContext(ctx, found), nil
}

func (s *Server) discoveryNow() discoveryReply {
	job := &s.discovery
	job.mu.Lock()
	reply := discoveryReply{State: job.state, Error: job.err, Devices: []discoveredDevice{}}
	if reply.State == "" {
		reply.State = discoveryIdle
	}
	if !job.started.IsZero() {
		reply.StartedMs = job.started.UnixMilli()
	}
	if !job.finished.IsZero() {
		reply.FinishedMs = job.finished.UnixMilli()
	}
	found := append([]scannedDevice(nil), job.found...)
	job.mu.Unlock()

	live := s.liveDrivers()
	for _, d := range live {
		if d.IsSiteMeter {
			reply.SiteMeter = true
		}
	}
	catalog, _ := s.driverCatalogEntries()
	taken := map[string]bool{}
	for _, d := range live {
		taken[d.Name] = true
	}
	for _, d := range found {
		out := discoveredDevice{IP: d.IP, Hostname: d.Hostname, Port: d.Port, Protocol: d.Protocol}
		if d.Protocol == "modbus" {
			out.Suggestion = suggestDevice(d, catalog, live, taken)
		}
		reply.Devices = append(reply.Devices, out)
	}
	return reply
}

func (s *Server) liveDrivers() []config.Driver {
	if s.deps.Cfg == nil {
		return nil
	}
	s.deps.CfgMu.RLock()
	defer s.deps.CfgMu.RUnlock()
	return append([]config.Driver(nil), s.deps.Cfg.Drivers...)
}

func (s *Server) driverCatalogEntries() ([]drivers.CatalogEntry, error) {
	dir := s.deps.DriverDir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(s.deps.ConfigPath), "drivers")
	}
	return drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), dir)
}

// suggestDevice is the driver block for the best match on a Modbus device,
// or nil when no driver in the catalog recognised it. taken holds the names
// in use; a new block gets one of its own and takes it.
func suggestDevice(d scannedDevice, catalog []drivers.CatalogEntry, live []config.Driver, taken map[string]bool) *deviceSuggestion {
	for _, m := range d.Matches {
		entry, ok := catalogEntryByFilename(catalog, m.Driver)
		if !ok || !hasString(entry.Protocols, "modbus") {
			continue
		}
		driver := newModbusDriver(entry, d.IP, d.Port)
		if m.UnitID > 0 {
			// The Unit ID the device answered this driver on, which is not
			// the catalog's when the driver names several.
			driver.Capabilities.Modbus.UnitID = m.UnitID
		}
		sug := &deviceSuggestion{Name: entry.Name, Manufacturer: entry.Manufacturer, Model: m.Model,
			Capabilities: entry.Capabilities}
		if m.Make != "" && sug.Manufacturer == "" {
			sug.Manufacturer = m.Make
		}
		if name := configuredAt(live, d.IP, driver.Capabilities.Modbus.Port, driver.Capabilities.Modbus.UnitID); name != "" {
			sug.Configured = name
			driver.Name = name
		} else {
			driver.Name = freeName(driver.Name, taken)
			taken[driver.Name] = true
		}
		sug.Driver = driver
		return sug
	}
	return nil
}

func catalogEntryByFilename(catalog []drivers.CatalogEntry, filename string) (drivers.CatalogEntry, bool) {
	for _, e := range catalog {
		if e.Filename == filename || filepath.Base(e.Path) == filename {
			return e, true
		}
	}
	return drivers.CatalogEntry{}, false
}

func catalogEntryByPath(catalog []drivers.CatalogEntry, path string) (drivers.CatalogEntry, bool) {
	want := filepath.ToSlash(filepath.Clean(path))
	for _, e := range catalog {
		if filepath.ToSlash(filepath.Clean(e.Path)) == want {
			return e, true
		}
	}
	return drivers.CatalogEntry{}, false
}

func hasString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// newModbusDriver is web/device-flow.js's newDriver and setAddress for a
// Modbus device the look found: the catalog's port and Unit ID unless the
// device answered elsewhere, GoodWe's profile, and a battery a read-only
// driver reports admitted for its readings alone.
func newModbusDriver(entry drivers.CatalogEntry, host string, port int) config.Driver {
	unit := 1
	if v, ok := intDefault(entry.ConnectionDefaults["unit_id"]); ok {
		unit = v
	}
	if port == 0 {
		port = 502
		if v, ok := intDefault(entry.ConnectionDefaults["port"]); ok {
			port = v
		}
	}
	name := entry.ID
	if name == "" {
		name = strings.TrimSuffix(entry.Filename, filepath.Ext(entry.Filename))
	}
	if name == "" {
		name = "device"
	}
	d := config.Driver{Name: name, Lua: entry.Path}
	d.Capabilities.Modbus = &config.ModbusConfig{Host: host, Port: port, UnitID: unit}
	if hasString(entry.Protocols, "mqtt") {
		// A driver with both reads MQTT from the broker the device runs.
		d.Capabilities.MQTT = &config.MQTTConfig{Host: host, Port: 1883}
	}
	if entry.ID == "goodwe" && versionAtLeast(entry.Version, "1.0.2") {
		d.Config = map[string]any{"profile": "community-v1"}
	}
	if entry.ReadOnly && hasString(entry.Capabilities, "battery") {
		d.BatteryTelemetryOnly = true
	}
	return d
}

func intDefault(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), n == float64(int(n))
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	case string:
		i, err := strconv.Atoi(n)
		return i, err == nil
	}
	return 0, false
}

var versionDigits = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

// versionAtLeast compares the first three numbers of two versions.
func versionAtLeast(version, minimum string) bool {
	got, want := versionDigits.FindStringSubmatch(version), versionDigits.FindStringSubmatch(minimum)
	if got == nil || want == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		g, _ := strconv.Atoi(got[i])
		w, _ := strconv.Atoi(want[i])
		if g != w {
			return g > w
		}
	}
	return true
}

// configuredAt names the driver set up for a Modbus address, or "".
func configuredAt(live []config.Driver, host string, port, unit int) string {
	for _, d := range live {
		mb := d.EffectiveModbus()
		if mb == nil || !strings.EqualFold(mb.Host, host) {
			continue
		}
		p, u := mb.Port, mb.UnitID
		if p == 0 {
			p = 502
		}
		if u == 0 {
			u = 1
		}
		if p == port && u == unit {
			return d.Name
		}
	}
	return ""
}

// freeName is name, or name-2, name-3... when it is taken.
func freeName(name string, taken map[string]bool) string {
	if !taken[name] {
		return name
	}
	for i := 2; ; i++ {
		if candidate := fmt.Sprintf("%s-%d", name, i); !taken[candidate] {
			return candidate
		}
	}
}

// deviceAdd is what POST /api/devices/add takes.
type deviceAdd struct {
	Driver config.Driver `json:"driver"`
	// SiteMeter makes the device the one that measures the whole home.
	SiteMeter bool `json:"site_meter"`
}

var errDeviceAdd = errors.New("not a device this route adds")

// POST /api/devices/add adds one Modbus device a driver in the catalog
// reads, as the box's setup page does: it reads the settings as GET
// /api/config gives them, adds the driver, and saves them through the same
// path as POST /api/config, with the revision it read, so nothing another
// writer changed meanwhile is lost.
func (s *Server) handleDeviceAdd(w http.ResponseWriter, r *http.Request) {
	var req deviceAdd
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid device: " + err.Error()})
		return
	}
	catalog, _ := s.driverCatalogEntries()
	if err := checkDeviceAdd(req.Driver, catalog); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	mb := req.Driver.Capabilities.Modbus
	if name := configuredAt(s.liveDrivers(), mb.Host, mb.Port, mb.UnitID); name != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "already set up", "name": name})
		return
	}

	// The settings as the setup page reads them, secrets masked.
	read := httptest.NewRecorder()
	s.handleGetConfig(read, r)
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(read.Body.Bytes()))
	dec.UseNumber()
	if read.Code != http.StatusOK || dec.Decode(&doc) != nil {
		writeJSON(w, 500, map[string]string{"error": "could not read the box's settings"})
		return
	}
	existing, _ := doc["drivers"].([]any)
	taken := map[string]bool{}
	for _, d := range existing {
		if m, ok := d.(map[string]any); ok {
			name, _ := m["name"].(string)
			taken[name] = true
			if req.SiteMeter {
				delete(m, "is_site_meter")
			}
		}
	}
	driver := req.Driver
	driver.Name = freeName(strings.TrimSpace(driver.Name), taken)
	driver.IsSiteMeter = req.SiteMeter
	raw, err := json.Marshal(driver)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	var block map[string]any
	_ = json.Unmarshal(raw, &block)
	doc["drivers"] = append(existing, block)
	body, err := json.Marshal(doc)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}

	save := r.Clone(r.Context())
	save.Body = io.NopCloser(bytes.NewReader(body))
	save.ContentLength = int64(len(body))
	save.Header.Set("Content-Type", "application/json")
	save.Header.Set("If-Match", read.Header().Get("ETag"))
	s.handlePostConfigWith(w, save, false, s.deps.SaveConfig, func(saved *config.Config, reasons []string) {
		slog.Info("audit: a device was added from the app", "driver", driver.Name, "host", mb.Host, "site_meter", req.SiteMeter)
		writeJSON(w, 200, map[string]any{"status": "ok", "name": driver.Name, "restart_required": len(reasons) > 0})
	})
}

// checkDeviceAdd lets through a Modbus device on the home's network, read
// by a driver in the catalog, with nothing set that the route does not make.
func checkDeviceAdd(d config.Driver, catalog []drivers.CatalogEntry) error {
	entry, ok := catalogEntryByPath(catalog, d.Lua)
	if !ok {
		return fmt.Errorf("%w: no driver %q in the catalog", errDeviceAdd, d.Lua)
	}
	if !hasString(entry.Protocols, "modbus") {
		return fmt.Errorf("%w: %s does not speak Modbus", errDeviceAdd, entry.Name)
	}
	mb := d.Capabilities.Modbus
	if mb == nil {
		return fmt.Errorf("%w: no Modbus address", errDeviceAdd)
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(mb.Host))
	if err != nil || !(addr.IsPrivate() || addr.IsLinkLocalUnicast()) {
		return fmt.Errorf("%w: %q is not an address on the home's network", errDeviceAdd, mb.Host)
	}
	if mb.Port < 1 || mb.Port > 65535 || mb.UnitID < 0 || mb.UnitID > 247 {
		return fmt.Errorf("%w: port %d, Unit ID %d", errDeviceAdd, mb.Port, mb.UnitID)
	}
	if d.MQTT != nil || d.Modbus != nil || d.Capabilities.HTTP != nil || d.Capabilities.Serial != nil ||
		d.Capabilities.WebSocket != nil || d.Capabilities.TCP != nil {
		return fmt.Errorf("%w: more than a Modbus device", errDeviceAdd)
	}
	if q := d.Capabilities.MQTT; q != nil && (q.Host != mb.Host || q.Username != "" || q.Password != "") {
		return fmt.Errorf("%w: an MQTT broker apart from the device", errDeviceAdd)
	}
	for key := range d.Config {
		if key != "profile" {
			return fmt.Errorf("%w: a setting %q the setup page asks for", errDeviceAdd, key)
		}
	}
	if strings.TrimSpace(d.Name) == "" {
		return fmt.Errorf("%w: no name", errDeviceAdd)
	}
	return nil
}
