// Driver-debug surface: per-driver detail (health + last reading + live
// metric snapshots), recent log lines from the in-memory ring, and a
// gzipped support bundle for sending to the developers.
//
// Wired in main.go via Deps.LogRing. Without a LogRing the log + dump
// endpoints return 503; the detail endpoint still works (no logs).
package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivercontrol"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// driverDetailResp bundles everything an operator wants to see for one
// driver in a single response so the UI doesn't fan-out four parallel
// fetches.
type driverDetailResp struct {
	Name     string                     `json:"name"`
	Health   *telemetry.DriverHealth    `json:"health,omitempty"`
	Readings []readingDTO               `json:"readings"`
	Metrics  []telemetry.MetricSnapshot `json:"metrics"`
	Identity driverIdentityDTO          `json:"identity"`
	// Inverter is the driver's inverter stream, apart from Readings
	// because no site sum includes it. Absent until the driver sends one.
	Inverter *inverterDTO `json:"inverter,omitempty"`
	// Controls are what this driver says an operator may command. Absent
	// for every driver that only reports.
	Controls []drivers.CatalogControl `json:"controls,omitempty"`
	// Sensors are the metrics this driver says are a heat store's
	// temperature. Absent for every driver that declares none.
	Sensors []drivers.CatalogSensor `json:"sensors,omitempty"`
	// Hold is the operator setting in force, if any, and when it ends.
	Hold *drivercontrol.Hold `json:"hold,omitempty"`
	// ControlState says whether Core has confirmed autonomous default mode.
	// It must not call a failed default safe or settled.
	ControlState driverControlStateResp `json:"control_state"`
}

type driverControlStateResp struct {
	State            string `json:"state"`
	Blocked          bool   `json:"blocked"`
	DefaultConfirmed bool   `json:"default_confirmed"`
	RecoveryPending  bool   `json:"recovery_pending"`
}

type readingDTO struct {
	Type      string   `json:"type"`
	RawW      float64  `json:"raw_w"`
	SmoothedW float64  `json:"smoothed_w"`
	SoC       *float64 `json:"soc,omitempty"`
	UpdatedAt int64    `json:"updated_at_ms"`
	Stale     bool     `json:"stale"`
}

// inverterDTO is a battery or hybrid driver's AC stage: its power, how much
// more it takes from or gives to the grid now, and the emit as sent.
type inverterDTO struct {
	W                *float64        `json:"w,omitempty"`
	AvailableImportW *float64        `json:"available_import_w,omitempty"`
	AvailableExportW *float64        `json:"available_export_w,omitempty"`
	Data             json.RawMessage `json:"data,omitempty"`
	UpdatedAt        int64           `json:"updated_at_ms"`
	Stale            bool            `json:"stale"`
}

type driverIdentityDTO struct {
	Make     string `json:"make,omitempty"`
	SN       string `json:"sn,omitempty"`
	MAC      string `json:"mac,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
}

type driverProbeResp struct {
	Name      string                     `json:"name"`
	OK        bool                       `json:"ok"`
	Error     string                     `json:"error,omitempty"`
	ElapsedMs int64                      `json:"elapsed_ms"`
	Health    *telemetry.DriverHealth    `json:"health,omitempty"`
	Readings  []readingDTO               `json:"readings"`
	Metrics   []telemetry.MetricSnapshot `json:"metrics"`
	Identity  driverIdentityDTO          `json:"identity"`
}

// GET /api/drivers/{name} — composite view: health, last readings,
// live metric snapshots, hardware identity. Cheap; pure RAM read.
func (s *Server) handleDriverDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeJSON(w, 400, map[string]string{"error": "missing driver name"})
		return
	}
	resp := driverDetailResp{Name: name}
	if h := s.deps.Tel.DriverHealth(name); h != nil {
		resp.Health = h
	}
	staleAfter := 60 * time.Second
	if s.deps.Cfg != nil && s.deps.Cfg.Site.WatchdogTimeoutS > 0 {
		staleAfter = time.Duration(s.deps.Cfg.Site.WatchdogTimeoutS) * time.Second
	}
	for _, der := range telemetry.AllDerTypes() {
		rd := s.deps.Tel.Get(name, der)
		if rd == nil {
			continue
		}
		resp.Readings = append(resp.Readings, readingDTO{
			Type:      der.String(),
			RawW:      rd.RawW,
			SmoothedW: rd.SmoothedW,
			SoC:       rd.SoC,
			UpdatedAt: rd.UpdatedAt.UnixMilli(),
			Stale:     time.Since(rd.UpdatedAt) > staleAfter,
		})
	}
	if inv, ok := s.deps.Tel.Inverter(name); ok {
		resp.Inverter = &inverterDTO{W: inv.W, AvailableImportW: inv.AvailableImportW, AvailableExportW: inv.AvailableExportW,
			Data: inv.Data, UpdatedAt: inv.UpdatedAt.UnixMilli(), Stale: time.Since(inv.UpdatedAt) > staleAfter}
	}
	resp.Metrics = s.deps.Tel.LatestMetricsByDriver(name)
	sort.Slice(resp.Metrics, func(i, j int) bool { return resp.Metrics[i].Name < resp.Metrics[j].Name })
	if s.deps.Registry != nil {
		if env := s.deps.Registry.Env(name); env != nil {
			make, sn, mac, ep := env.FullIdentity()
			resp.Identity = driverIdentityDTO{Make: make, SN: sn, MAC: mac, Endpoint: ep}
		}
	}
	if entry := s.driverCatalogEntry(name); entry != nil {
		resp.Controls = entry.Controls
		resp.Sensors = entry.Sensors
	}
	resp.Hold = s.controlHolds.Active(name)
	resp.ControlState = s.driverControlState(name, resp.Hold)
	writeJSON(w, 200, resp)
}

func (s *Server) driverControlState(name string, hold *drivercontrol.Hold) driverControlStateResp {
	if s.deps == nil || s.deps.Registry == nil {
		return driverControlStateResp{State: "unknown"}
	}
	status, ok := s.deps.Registry.ControlStatus(name)
	if !ok {
		return driverControlStateResp{State: "unknown"}
	}
	state := "unknown"
	switch {
	case status.Blocked:
		state = "default_recovery"
	case hold != nil:
		state = "held"
	case status.DefaultConfirmed:
		state = "default_confirmed"
	}
	return driverControlStateResp{
		State:            state,
		Blocked:          status.Blocked,
		DefaultConfirmed: status.DefaultConfirmed,
		RecoveryPending:  status.RecoveryPending,
	}
}

// driverControls returns the controls the configured driver `name` declares.
//
// The lookup goes name → configured lua path → catalog entry. A driver that
// is configured but whose file no longer parses returns nothing, which is the
// same answer as a driver that declares nothing. That is deliberate: a parse
// failure belongs in the catalog endpoint, where an operator is looking at
// driver files, not here.
func (s *Server) driverControls(name string) []drivers.CatalogControl {
	if entry := s.driverCatalogEntry(name); entry != nil {
		return entry.Controls
	}
	return nil
}

// driverCatalogEntry is the catalog entry for the configured driver `name`,
// or nil. See driverControls for why a parse failure is nil too.
func (s *Server) driverCatalogEntry(name string) *drivers.CatalogEntry {
	cfg, ok := s.configuredDriver(name)
	if !ok || cfg.Lua == "" {
		return nil
	}
	lua := cfg.Lua
	// Config.ResolveDriverPaths normally makes lua absolute. Read that exact
	// file first when it is available: a local overlay may contain the same
	// filename as a deliberately selected managed or bundled driver.
	if info, err := os.Stat(lua); err == nil && !info.IsDir() {
		entry, err := drivers.ParseCatalogFile(lua)
		if err != nil {
			return nil
		}
		return &entry
	}

	dir := s.deps.DriverDir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(s.deps.ConfigPath), "drivers")
	}
	entries, err := drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), dir)
	if err != nil {
		return nil
	}
	return drivers.EntryForDriver(entries, lua)
}

func (s *Server) configuredDriver(name string) (config.Driver, bool) {
	if s.deps == nil || s.deps.Cfg == nil {
		return config.Driver{}, false
	}
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		defer s.deps.CfgMu.RUnlock()
	}
	for _, d := range s.deps.Cfg.Drivers {
		if d.Name == name {
			d.ObserveOnly = d.ObserveOnly || s.deps.Cfg.ModbusProxyOwnsWrites(d)
			return d, true
		}
	}
	return config.Driver{}, false
}

// POST /api/drivers/test — start one short-lived driver instance from the
// posted config, wait briefly for telemetry, and return whatever live values
// it emitted. This lets Settings validate an unsaved driver without writing it
// into config.yaml or disturbing the running registry.
func (s *Server) handleDriverTest(w http.ResponseWriter, r *http.Request) {
	var cfg config.Driver
	if err := readJSON(r, &cfg); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid driver config: " + err.Error()})
		return
	}
	if strings.TrimSpace(cfg.Lua) == "" {
		writeJSON(w, 400, map[string]string{"error": "missing driver lua path"})
		return
	}

	// Match /api/config save semantics: masked/empty secrets in the form are
	// restored from the live config before the probe runs.
	if s.deps.CfgMu != nil && s.deps.Cfg != nil {
		s.deps.CfgMu.RLock()
		existing := *s.deps.Cfg
		s.deps.CfgMu.RUnlock()
		wrapped := config.Config{Drivers: []config.Driver{cfg}}
		wrapped.PreserveMaskedSecrets(&existing)
		restoreDriverConfigSecrets(&wrapped, &existing, s.driverSecretKeys())
		cfg = wrapped.Drivers[0]
	}

	s.runDriverTest(w, r, cfg, nil)
}

func driverProbeTelemetryWait(luaPath string) time.Duration {
	entry, _ := drivers.ParseCatalogFile(luaPath) // The probe reports any load error.
	switch entry.ID {
	case "home_assistant_charger":
		// The Home Assistant automation publishes every 10 s and the Lua driver polls every 5 s.
		return 20 * time.Second
	case "home_assistant_vehicle":
		// The example automation publishes every 30 s, not retained, and the Lua driver polls every 5 s.
		return 40 * time.Second
	case "myenergi_zappi":
		// The driver polls every 15 s after its first read and needs the device's report time to advance.
		return 30 * time.Second
	default:
		return 8 * time.Second
	}
}

// runDriverTest also serves setup drafts. A setup caller supplies credentials
// from its exact draft and a private rotation sink; it never borrows or writes
// the live Settings document.
func (s *Server) runDriverTest(w http.ResponseWriter, r *http.Request, cfg config.Driver, prepareProbe func(*drivers.Registry, string)) {
	if strings.TrimSpace(cfg.Lua) == "" {
		writeJSON(w, 400, map[string]string{"error": "missing driver lua path"})
		return
	}
	// Resolve UI-relative Lua paths the same way config.Load does.
	baseDir := "."
	if s.deps.ConfigPath != "" {
		baseDir = filepath.Dir(s.deps.ConfigPath)
	}
	resolved := config.Config{Drivers: []config.Driver{cfg}}
	resolved.ResolveDriverPaths(baseDir)
	cfg = resolved.Drivers[0]

	if err := rejectUnsafeProbeTargets(cfg, s.configuredProbeLoopbackHost(cfg)); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if mq := cfg.EffectiveMQTT(); mq != nil {
		if mq.Port == 0 {
			mq.Port = 1883
		}
		if s.deps.DriverMQTTFactory == nil {
			writeJSON(w, 503, map[string]string{"error": "mqtt probe unavailable"})
			return
		}
	}
	if mb := cfg.EffectiveModbus(); mb != nil {
		if mb.Port == 0 {
			mb.Port = 502
		}
		if mb.UnitID == 0 {
			mb.UnitID = 1
		}
		if s.deps.DriverModbusFactory == nil {
			writeJSON(w, 503, map[string]string{"error": "modbus probe unavailable"})
			return
		}
	}

	displayName := strings.TrimSpace(cfg.Name)
	if displayName == "" {
		displayName = filepath.Base(cfg.Lua)
	}
	probe := cfg
	testName := "__test_" + safeProbeName(displayName) + "_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	cfg.Name = testName
	// Settings posts credential_owner. The probe's registry must key secrets
	// by testName, or wireDriverProbeSecrets cannot recognise its calls.
	cfg.CredentialOwner = ""
	if cfg.BatteryCapacityWh <= 0 {
		// Probe-only: let battery-capable drivers emit enough to prove the
		// connection even before the operator has entered nameplate capacity.
		cfg.BatteryCapacityWh = 1
	}

	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	reg.MQTTFactory = s.deps.DriverMQTTFactory
	reg.ModbusFactory = s.deps.DriverModbusFactory
	reg.ARPLookup = s.deps.DriverARPLookup
	probeChangedSharedSecret := func() string { return "" }
	if prepareProbe != nil {
		prepareProbe(reg, testName)
	} else {
		probeChangedSharedSecret = s.wireDriverProbeSecrets(reg, testName, probe)
	}

	telemetryWait := driverProbeTelemetryWait(cfg.Lua)
	ctx, cancel := context.WithTimeout(r.Context(), telemetryWait+4*time.Second)
	defer cancel()
	started := time.Now()
	probeAdded := false
	defer func() {
		if probeAdded {
			reg.RemoveProbe(cfg.Name)
		}
		restartName := probeChangedSharedSecret()
		if restartName == "" || s.deps.Registry == nil {
			return
		}
		if err := s.deps.Registry.RestartByName(context.Background(), restartName); err != nil {
			slog.Warn("driver probe secret changed but restart failed", "driver", restartName, "err", err)
		}
	}()
	if err := reg.AddProbe(ctx, cfg); err != nil {
		writeJSON(w, 200, driverProbeResp{
			Name:      displayName,
			OK:        false,
			Error:     err.Error(),
			ElapsedMs: time.Since(started).Milliseconds(),
		})
		return
	}
	probeAdded = true

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(telemetryWait)
	defer deadline.Stop()

	for {
		resp := collectDriverProbe(displayName, cfg.Name, tel, reg, started)
		if len(resp.Readings) > 0 || len(resp.Metrics) > 0 {
			resp.OK = true
			writeJSON(w, 200, resp)
			return
		}
		select {
		case <-ctx.Done():
			resp.Error = ctx.Err().Error()
			writeJSON(w, 200, resp)
			return
		case <-deadline.C:
			resp.Error = fmt.Sprintf("no telemetry received within %s", telemetryWait)
			writeJSON(w, 200, resp)
			return
		case <-ticker.C:
		}
	}
}

func driverSecretStateKey(driverName, key string) string {
	return "driver_secret:" + driverName + ":" + key
}

func (s *Server) sameConfiguredProbeDriver(probe config.Driver) (config.Driver, bool) {
	if strings.TrimSpace(probe.Name) == "" || strings.TrimSpace(probe.Lua) == "" {
		return config.Driver{}, false
	}
	current, ok := s.configuredDriver(probe.Name)
	if !ok || current.Lua == "" ||
		filepath.Clean(current.Lua) != filepath.Clean(probe.Lua) {
		return config.Driver{}, false
	}
	return current, true
}

func probeConfigSecret(cfg config.Driver, key string) (string, bool) {
	if cfg.Config == nil {
		return "", false
	}
	raw, ok := cfg.Config[key].(string)
	if !ok {
		return "", false
	}
	value := strings.TrimSpace(raw)
	if value == "" || value == maskedPlaceholder {
		return "", false
	}
	return value, true
}

func probePostedDifferentSecret(probe, live config.Driver, key string) bool {
	posted, ok := probeConfigSecret(probe, key)
	if !ok {
		return false
	}
	saved, _ := probeConfigSecret(live, key)
	return posted != saved
}

func (s *Server) wireDriverProbeSecrets(reg *drivers.Registry, probeName string, probe config.Driver) func() string {
	var mu sync.Mutex
	changed := false
	restartName := ""
	changedSharedSecret := func() string {
		mu.Lock()
		defer mu.Unlock()
		if changed {
			return restartName
		}
		return ""
	}
	if s.deps.State == nil {
		return changedSharedSecret
	}
	live, ok := s.sameConfiguredProbeDriver(probe)
	if !ok {
		return changedSharedSecret
	}
	restartName = live.Name
	secretOwner := live.SecretOwner()
	ownerFor := func(driverName string) string {
		if driverName == probeName {
			return secretOwner
		}
		return driverName
	}
	reg.SecretOverride = func(driverName, key string) (string, bool) {
		if driverName == probeName && probePostedDifferentSecret(probe, live, key) {
			return "", false
		}
		return s.deps.State.LoadConfig(driverSecretStateKey(ownerFor(driverName), key))
	}
	reg.SecretPersister = func(driverName, key, value string) error {
		if driverName == probeName && probePostedDifferentSecret(probe, live, key) {
			return nil
		}
		owner := ownerFor(driverName)
		stateKey := driverSecretStateKey(owner, key)
		if old, ok := s.deps.State.LoadConfig(stateKey); ok && old == value {
			return nil
		}
		if err := s.deps.State.SaveDriverSecret(owner, key, value); err != nil {
			return err
		}
		if driverName == probeName && owner == secretOwner {
			mu.Lock()
			changed = true
			mu.Unlock()
		}
		return nil
	}
	return changedSharedSecret
}

// rejectUnsafeProbeTargets checks every host a driver test might dial:
// MQTT, Modbus, config.host / config.url, and HTTP/WS/TCP allowlists.
func rejectUnsafeProbeTargets(cfg config.Driver, allowedLoopbackHost string) error {
	if mq := cfg.EffectiveMQTT(); mq != nil {
		if err := rejectUnsafeProbeHost(mq.Host); err != nil {
			return fmt.Errorf("mqtt host: %w", err)
		}
	}
	if mb := cfg.EffectiveModbus(); mb != nil {
		if err := rejectUnsafeProbeHost(mb.Host); err != nil {
			return fmt.Errorf("modbus host: %w", err)
		}
	}
	if cfg.Config != nil {
		if h, ok := cfg.Config["host"].(string); ok && strings.TrimSpace(h) != "" {
			if err := rejectUnsafeProbeHost(h); err != nil {
				return fmt.Errorf("config.host: %w", err)
			}
		}
		if u, ok := cfg.Config["url"].(string); ok && strings.TrimSpace(u) != "" {
			if host := hostFromProbeURL(u); host != "" {
				if err := rejectUnsafeProbeHostOrConfiguredLoopback(host, allowedLoopbackHost); err != nil {
					return fmt.Errorf("config.url: %w", err)
				}
			}
		}
	}
	if httpCap := cfg.Capabilities.HTTP; httpCap != nil {
		for _, h := range httpCap.AllowedHosts {
			if strings.TrimSpace(h) == "" {
				continue
			}
			if err := rejectUnsafeProbeHostOrConfiguredLoopback(hostFromAllowlistEntry(h), allowedLoopbackHost); err != nil {
				return fmt.Errorf("http allowlist: %w", err)
			}
		}
	}
	if ws := cfg.Capabilities.WebSocket; ws != nil {
		for _, h := range ws.AllowedHosts {
			if strings.TrimSpace(h) == "" {
				continue
			}
			if err := rejectUnsafeProbeHost(hostFromAllowlistEntry(h)); err != nil {
				return fmt.Errorf("websocket allowlist: %w", err)
			}
		}
	}
	if tcp := cfg.Capabilities.TCP; tcp != nil {
		for _, h := range tcp.AllowedHosts {
			if strings.TrimSpace(h) == "" {
				continue
			}
			if err := rejectUnsafeProbeHost(hostFromAllowlistEntry(h)); err != nil {
				return fmt.Errorf("tcp allowlist: %w", err)
			}
		}
	}
	return nil
}

// configuredProbeLoopbackHost permits a test to reach a loopback URL only
// when that exact URL is already saved for the same enabled driver and Lua
// file. A probe cannot introduce a new loopback destination in its request.
func (s *Server) configuredProbeLoopbackHost(probe config.Driver) string {
	if probe.Name == "" || probe.Lua == "" || probe.Config == nil {
		return ""
	}
	current, ok := s.configuredDriver(probe.Name)
	if !ok || current.Disabled || current.Lua == "" ||
		filepath.Clean(current.Lua) != filepath.Clean(probe.Lua) ||
		!sameProbeHTTPAllowlist(current.Capabilities.HTTP, probe.Capabilities.HTTP) {
		return ""
	}
	savedURL, ok := current.Config["url"].(string)
	if !ok || savedURL == "" || probe.Config["url"] != savedURL {
		return ""
	}
	u, err := url.Parse(savedURL)
	if err != nil || u.Host == "" ||
		(!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		return ""
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return ""
	}
	return ip.String()
}

func sameProbeHTTPAllowlist(saved, probe *config.HTTPCapability) bool {
	if (saved == nil) != (probe == nil) {
		return false
	}
	if saved == nil {
		return true
	}
	if len(saved.AllowedHosts) != len(probe.AllowedHosts) {
		return false
	}
	for i := range saved.AllowedHosts {
		if saved.AllowedHosts[i] != probe.AllowedHosts[i] {
			return false
		}
	}
	return true
}

func rejectUnsafeProbeHostOrConfiguredLoopback(host, allowedLoopbackHost string) error {
	host = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() &&
		allowedLoopbackHost != "" && ip.String() == allowedLoopbackHost {
		return nil
	}
	return rejectUnsafeProbeHost(host)
}

func hostFromProbeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.TrimSpace(raw)
	}
	return u.Hostname()
}

func hostFromAllowlistEntry(entry string) string {
	entry = strings.TrimSpace(entry)
	if host, _, err := net.SplitHostPort(entry); err == nil {
		return host
	}
	return entry
}

// rejectUnsafeProbeHost stops a driver test or fingerprint from dialing
// the box itself or link-local/metadata addresses. Hostnames such as
// zap.local still probe unless they resolve to a forbidden address.
func rejectUnsafeProbeHost(host string) error {
	host = strings.TrimSpace(host)
	if i := strings.Index(host, "%"); i >= 0 {
		host = host[:i]
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return fmt.Errorf("missing host")
	}
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("loopback, link-local and unspecified addresses are not permitted")
	}
	if ip := net.ParseIP(host); ip != nil {
		return rejectUnsafeProbeIP(ip)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if err := rejectUnsafeProbeIP(a.IP); err != nil {
			return err
		}
	}
	return nil
}

func rejectUnsafeProbeIP(ip net.IP) error {
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return fmt.Errorf("loopback, link-local and unspecified addresses are not permitted")
	}
	return nil
}

func collectDriverProbe(displayName, runtimeName string, tel *telemetry.Store, reg *drivers.Registry, started time.Time) driverProbeResp {
	resp := driverProbeResp{Name: displayName, ElapsedMs: time.Since(started).Milliseconds()}
	if h := tel.DriverHealth(runtimeName); h != nil {
		resp.Health = h
		if h.LastError != "" {
			resp.Error = h.LastError
		}
	}
	for _, der := range telemetry.AllDerTypes() {
		rd := tel.Get(runtimeName, der)
		if rd == nil {
			continue
		}
		resp.Readings = append(resp.Readings, readingDTO{
			Type:      der.String(),
			RawW:      rd.RawW,
			SmoothedW: rd.SmoothedW,
			SoC:       rd.SoC,
			UpdatedAt: rd.UpdatedAt.UnixMilli(),
			Stale:     false,
		})
	}
	resp.Metrics = tel.LatestMetricsByDriver(runtimeName)
	sort.Slice(resp.Metrics, func(i, j int) bool { return resp.Metrics[i].Name < resp.Metrics[j].Name })
	if env := reg.Env(runtimeName); env != nil {
		make, sn, mac, ep := env.FullIdentity()
		resp.Identity = driverIdentityDTO{Make: make, SN: sn, MAC: mac, Endpoint: ep}
	}
	return resp
}

func safeProbeName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		return "driver"
	}
	if len(s) > 48 {
		return s[:48]
	}
	return s
}

// GET /api/drivers/{name}/logs?limit=N — recent log lines for one
// driver, oldest first. Pulled from the in-memory ring buffer; nothing
// hits disk.
func (s *Server) handleDriverLogs(w http.ResponseWriter, r *http.Request) {
	if s.deps.LogRing == nil {
		writeJSON(w, 503, map[string]string{"error": "log ring not configured"})
		return
	}
	name := r.PathValue("name")
	if name == "" {
		writeJSON(w, 400, map[string]string{"error": "missing driver name"})
		return
	}
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 2000 {
			limit = n
		}
	}
	entries := s.deps.LogRing.RecentByDriver(name, limit)
	writeJSON(w, 200, map[string]any{
		"driver":  name,
		"limit":   limit,
		"entries": entries,
	})
}

// GET /api/logs?limit=N — global log ring (control loop, MPC, HA,
// etc., plus all driver lines). Same shape as the per-driver endpoint.
func (s *Server) handleGlobalLogs(w http.ResponseWriter, r *http.Request) {
	if s.deps.LogRing == nil {
		writeJSON(w, 503, map[string]string{"error": "log ring not configured"})
		return
	}
	limit := 500
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 5000 {
			limit = n
		}
	}
	entries := s.deps.LogRing.RecentGlobal(limit)
	writeJSON(w, 200, map[string]any{
		"limit":   limit,
		"entries": entries,
	})
}

// GET /api/support/dump — zip archive with everything a developer needs
// to triage a support incident: the help report, redacted config, driver
// health, the log ring (secrets and IPv4 addresses stripped), the last hour
// of samples at stored resolution, and seven days from the box's own
// storage in week/: every series in five-minute buckets, the control
// journal, plan snapshots, notifications, start and stop events and the
// hourly warning counts. SQLite is NOT included. A seeded week with five
// drivers, 113 series, 6,000 journal spans and 1,050 plans gave a 2.8 MB
// archive, small enough to mail; week/series/ is three quarters of it.
//
// Zip rather than tar.gz because this file's whole purpose is to be
// handed to somebody else. Windows and every chat client open a zip
// without a second tool; a .tar.gz asks the person you need help from to
// go find one first.
func (s *Server) handleSupportDump(w http.ResponseWriter, r *http.Request) {
	if s.deps.LogRing == nil {
		writeJSON(w, 503, map[string]string{"error": "log ring not configured"})
		return
	}
	now := time.Now().UTC()
	stamp := now.Format("20060102-150405")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="ftw-support-`+stamp+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")

	zw := zip.NewWriter(w)
	defer zw.Close()

	topic := s.ntfyTopic()
	addFile := func(name string, body []byte) {
		body = hideNtfyTopic(body, topic)
		hdr := &zip.FileHeader{
			Name:     "ftw-support-" + stamp + "/" + name,
			Method:   zip.Deflate,
			Modified: now,
		}
		hdr.SetMode(0o644)
		f, err := zw.CreateHeader(hdr)
		if err != nil {
			return
		}
		_, _ = f.Write(body)
	}

	// The help report goes in first and is named to sort first, because it
	// is the only file in here most recipients need to read. Everything
	// below it is what you reach for when the report does not settle the
	// question. Shipping them together means the person asking for help
	// sends one file and never has to pick the right one.
	report, week, liveAt := s.buildSupportReport(r.Context(), func() time.Time { return time.Now().UTC() }, true)
	addFile("00-help-report.md", []byte(redactDumpLog(report)))

	manifest := map[string]any{
		"generated_at": now.Format(time.RFC3339),
		"version":      s.deps.Version,
		"go_version":   runtime.Version(),
		"goos":         runtime.GOOS,
		"goarch":       runtime.GOARCH,
		"hostname":     hostnameOrEmpty(),
		"read_first":   "00-help-report.md",
		"contents": []string{
			"00-help-report.md",
			"config.redacted.yaml",
			"drivers.json",
			"planner.json",
			"loadpoints.json",
			"logs/global.log",
			"logs/<driver>.log",
			"logs/warnings-week.log",
			"telemetry/<driver>__<metric>.csv",
			"week/summary.json",
			"week/series/<driver>__<metric>.csv",
			"week/control-journal.json",
			"week/plans.json",
			"week/notifications.json",
			"week/events.json",
		},
		"covers": map[string]string{
			"logs/*.log except warnings-week.log": "the in-memory log ring: the latest lines, often under an hour",
			"logs/warnings-week.log":              "seven days of warnings and errors, one line per message pattern and hour",
			"telemetry/":                          "the last hour of samples at stored resolution",
			"week/":                               "seven days from the box's storage; series in five-minute buckets with min, max and sample count",
		},
	}
	manifestBody, _ := json.MarshalIndent(manifest, "", "  ")
	addFile("manifest.json", manifestBody)

	// Redacted config — strip MQTT/HTTP passwords, EV charger creds, Nova
	// signing key paths, etc. Keeps the structure visible without leaking
	// secrets.
	if cfgBytes := s.redactedConfig(); cfgBytes != nil {
		addFile("config.redacted.yaml", cfgBytes)
	}

	// All driver health in one file — easier to scan than one-per-driver.
	addFile("drivers.json", supportJSON(s.deps.Tel.AllHealth()))
	// Building the report took time too; read the clock again so a reading
	// that arrived meanwhile is not newer than these files' clock.
	liveAt = time.Now().UTC()
	addFile("planner.json", supportJSON(s.supportPlanner(liveAt)))
	addFile("loadpoints.json", supportJSON(s.loadpointsPayload(liveAt)))

	// Logs. Lua host.log and HTTP error bodies often carry OAuth JSON;
	// redact before the zip leaves the house.
	globalLog := formatLogs(s.deps.LogRing.RecentGlobal(0))
	addFile("logs/global.log", []byte(globalLog))
	for _, d := range s.deps.LogRing.Drivers() {
		entries := s.deps.LogRing.RecentByDriver(d, 0)
		if len(entries) == 0 {
			continue
		}
		addFile("logs/"+sanitizeName(d)+".log", []byte(formatLogs(entries)))
	}

	addWeekFiles(addFile, week)

	// Last 1 h of TS samples per (driver, metric) at stored resolution,
	// next to week/'s five-minute buckets. Only metrics the operator
	// actually emitted in this window appear.
	if s.deps.State != nil {
		untilMs := liveAt.UnixMilli()
		sinceMs := untilMs - 3600*1000
		drivers, _ := s.deps.State.DriverNames()
		metrics, _ := s.deps.State.MetricNames()
		for _, d := range drivers {
			for _, m := range metrics {
				series, err := s.deps.State.LoadSeries(d, m, sinceMs, untilMs, 4096)
				if err != nil || len(series) == 0 {
					continue
				}
				var b strings.Builder
				b.WriteString("ts_ms,value\n")
				for _, p := range series {
					fmt.Fprintf(&b, "%d,%g\n", p.TsMs, p.Value)
				}
				addFile("telemetry/"+sanitizeName(d)+"__"+sanitizeName(m)+".csv", []byte(b.String()))
			}
		}
	}
}

// ---- helpers ----

func hostnameOrEmpty() string {
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return ""
}

// sanitizeName replaces filesystem-unfriendly chars in a driver/metric
// name. Driver names today are simple identifiers, but Lua authors are
// free with naming and we'd rather not produce a tarball that won't
// extract on Windows.
func sanitizeName(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			out = append(out, c)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}

func formatLogs(entries []telemetry.LogEntry) string {
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "%s %s ", e.TS.UTC().Format(time.RFC3339Nano), e.Level)
		if e.Driver != "" {
			fmt.Fprintf(&b, "[%s] ", e.Driver)
		}
		b.WriteString(redactDumpLog(e.Msg))
		if e.Attrs != "" {
			b.WriteByte(' ')
			b.WriteString(redactDumpLog(e.Attrs))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// redactedConfig returns the in-memory config marshalled to JSON with
// sensitive values, and each driver's declared config_secrets, replaced by
// "***". YAML is harder to edit in-flight; JSON is good-enough for triage
// and unambiguous about which fields were redacted.
func (s *Server) redactedConfig() []byte {
	if s.deps.Cfg == nil {
		return nil
	}
	s.deps.CfgMu.RLock()
	cfgBytes, err := json.Marshal(s.deps.Cfg)
	s.deps.CfgMu.RUnlock()
	if err != nil {
		return nil
	}
	var asMap any
	if err := json.Unmarshal(cfgBytes, &asMap); err != nil {
		return cfgBytes
	}
	top, _ := asMap.(map[string]any)
	declared := s.driverSecretKeys()
	driverList, _ := top["drivers"].([]any)
	for _, d := range driverList {
		driver, _ := d.(map[string]any)
		lua, _ := driver["lua"].(string)
		conf, _ := driver["config"].(map[string]any)
		for k := range conf {
			if isDriverSecretKey(k, declared[lua]) {
				conf[k] = "***"
			}
		}
	}
	redactSensitive(asMap)
	notifications, _ := top["notifications"].(map[string]any)
	if ntfy, ok := notifications["ntfy"].(map[string]any); ok && ntfy["topic"] != nil {
		ntfy["topic"] = "***"
	}
	pretty, err := json.MarshalIndent(asMap, "", "  ")
	if err != nil {
		return cfgBytes
	}
	return pretty
}

// redactSensitive walks an unmarshalled JSON tree and replaces any value
// at a key whose lowercased name matches a sensitive substring, and any
// e-mail address wherever it sits. Recursive, in-place.
func redactSensitive(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			lk := strings.ToLower(k)
			if isSensitiveKey(lk) {
				x[k] = "***"
				continue
			}
			if isCoordinateKey(lk) {
				x[k] = roundCoordinate(val)
				continue
			}
			if str, ok := val.(string); ok {
				x[k] = redactDumpString(str)
				continue
			}
			redactSensitive(val)
		}
	case []any:
		for i, e := range x {
			if str, ok := e.(string); ok {
				x[i] = redactDumpString(str)
				continue
			}
			redactSensitive(e)
		}
	}
}

// redactDumpString hides the user and password in a URL and any e-mail
// address.
func redactDumpString(s string) string {
	s = dumpURLUserRe.ReplaceAllString(s, "://***@")
	return dumpEmailRe.ReplaceAllString(s, "[email omitted]")
}

func isSensitiveKey(k string) bool {
	k = strings.ToLower(strings.TrimSpace(k))
	if k == "" {
		return false
	}
	for _, s := range []string{
		"password", "passwd", "secret", "token", "api_key", "apikey",
		"private_key", "client_secret", "authorization", "credential",
		// Who the owner is, not how they sign in: a cloud account's
		// username is often their e-mail address.
		"email", "e-mail", "username", "user_name",
	} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return hasAuthSegment(k)
}

// coordinateWords name a value that says where something is. The support
// file keeps whole degrees, about 100 km: enough to show a missing location
// or a wrong sign, not enough to find the house.
var coordinateWords = []string{"lat", "lon", "lng", "latitude", "longitude"}

func isCoordinateKey(k string) bool {
	words := strings.FieldsFunc(strings.ToLower(k), func(r rune) bool { return r == '_' || r == '-' || r == '.' })
	for _, w := range words {
		if slices.Contains(coordinateWords, w) {
			return true
		}
	}
	return false
}

// roundCoordinate rounds a coordinate to whole degrees and keeps its type.
// Anything that is not a number goes.
func roundCoordinate(v any) any {
	switch x := v.(type) {
	case nil, bool:
		return v
	case float64:
		return math.Round(x)
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return json.Number(strconv.FormatFloat(math.Round(f), 'f', -1, 64))
		}
	case string:
		if strings.TrimSpace(x) == "" {
			return x
		}
		return roundCoordinateText(x)
	}
	return "***"
}

func roundCoordinateText(s string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return "***"
	}
	return strconv.FormatFloat(math.Round(f), 'f', -1, 64)
}

// ntfyTopic is the configured ntfy topic, or "".
func (s *Server) ntfyTopic() string {
	if s.deps.Cfg == nil || s.deps.CfgMu == nil {
		return ""
	}
	s.deps.CfgMu.RLock()
	defer s.deps.CfgMu.RUnlock()
	if n := s.deps.Cfg.Notifications; n != nil && n.Ntfy != nil {
		return strings.TrimSpace(n.Ntfy.Topic)
	}
	return ""
}

// hideNtfyTopic removes the ntfy topic from text. On the public server the
// topic is the key that reads the owner's alerts, and a failed publish
// quotes it in the URL. A topic under three characters stays: replacing it
// would scrub ordinary words, and the config hides it anyway.
func hideNtfyTopic(body []byte, topic string) []byte {
	if len(topic) < 3 || !bytes.Contains(body, []byte(topic)) {
		return body
	}
	return bytes.ReplaceAll(body, []byte(topic), []byte("[ntfy topic omitted]"))
}

// hasAuthSegment is true for a bare "auth" path segment so auth,
// auth_header and x-auth redact, while oauth and oauth_client_id do not.
func hasAuthSegment(k string) bool {
	start := 0
	for i := 0; i <= len(k); i++ {
		if i < len(k) && ((k[i] >= 'a' && k[i] <= 'z') || (k[i] >= '0' && k[i] <= '9')) {
			continue
		}
		if i-start == 4 && k[start:i] == "auth" {
			return true
		}
		start = i + 1
	}
	return false
}

var (
	dumpIPv4Re       = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	dumpBearerRe     = regexp.MustCompile(`(?i)bearer\s+\S+`)
	dumpJSONSecretRe = regexp.MustCompile(`(?i)("([^"\\]+)"\s*:\s*)("(?:\\.|[^"\\])*")`)
	dumpFormSecretRe = regexp.MustCompile(`(?i)\b([A-Za-z][A-Za-z0-9_-]*)=([^\s&"]+)`)
	dumpBasicAuthRe  = regexp.MustCompile(`(?i)basic\s+[A-Za-z0-9+/=_-]+`)
	dumpEmailRe      = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	// dumpURLUserRe runs to the last @, because a password typed into a URL
	// may hold any character. It may take too much, never too little.
	dumpURLUserRe = regexp.MustCompile(`(?s)://.*@`)
	// dumpLogURLUserRe finds a URL in running text. The first line matches a
	// plain host and port, so that the host stays when an @ comes later in
	// the text. The rest match a user and password with the @ after them: one
	// already hidden, the last @ inside the quotes around a URL, or the last
	// @ before a space. "http://user:80/rest@host" reads as a plain host, so
	// a password that starts like a port stays.
	dumpLogURLUserRe = regexp.MustCompile(`(?:"[A-Za-z][\w+.-]*)?://(?:(?:\[[^\]"]*\]|[\w.-]+)(?::\d{1,5})?(?:/|[:;,.)]*(?:\s|$))` +
		`|\*\*\*@)` +
		`|"[A-Za-z][\w+.-]*://(?:\\.|[^"\\\n])*@` +
		`|://[^\s"]*@`)
	// Go ends a URL at a # before it reads it, so its error quotes
	// "http://user:pass" with no @, and then the part it could not read.
	dumpURLErrorRe     = regexp.MustCompile(`("[A-Za-z][\w+.-]*://)[^"/?#@\[:]*:\d*(?:\\.|[^\d"/?#@\\])(?:\\.|[^"\\@\n])*(": )`)
	dumpURLErrorPartRe = regexp.MustCompile(`(invalid (?:port|URL escape) )"(?:\\.|[^"\\\n])*"`)
	// dumpJSONCoordRe finds a JSON number under a coordinate key, such as a
	// car's position in an HTTP body a driver logs.
	dumpJSONCoordRe = regexp.MustCompile(`(?i)("(?:[a-z0-9]+[_.-])*(?:lat|lon|lng|latitude|longitude)(?:[_.-][a-z0-9]+)*"\s*:\s*)(-?\d+(?:\.\d+)?(?:e[-+]?\d+)?)`)
)

// redactDumpLog removes what redactDumpSecrets removes, and IPv4 addresses.
// Redact before cutting text: a cut secret no longer matches.
func redactDumpLog(s string) string {
	return dumpIPv4Re.ReplaceAllString(redactDumpSecrets(s), "[ip omitted]")
}

// redactDumpSecrets removes e-mail addresses and credentials, including the
// user and password in a URL and JSON and form fields whose keys
// isSensitiveKey would catch, and rounds coordinates to whole degrees.
// Stricter on OAuth bodies that Lua logs as `HTTP %d: %s`.
func redactDumpSecrets(s string) string {
	if s == "" {
		return s
	}
	s = dumpLogURLUserRe.ReplaceAllStringFunc(s, func(m string) string {
		if !strings.HasSuffix(m, "@") {
			return m
		}
		scheme, _, _ := strings.Cut(m, "://")
		return scheme + "://***@"
	})
	s = dumpURLErrorRe.ReplaceAllString(s, "$1***$2")
	s = dumpURLErrorPartRe.ReplaceAllString(s, `$1"***"`)
	s = dumpEmailRe.ReplaceAllString(s, "[email omitted]")
	s = dumpBearerRe.ReplaceAllString(s, "Bearer [omitted]")
	s = dumpBasicAuthRe.ReplaceAllString(s, "Basic [omitted]")
	s = dumpJSONSecretRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := dumpJSONSecretRe.FindStringSubmatch(m)
		if len(parts) != 4 {
			return m
		}
		if isCoordinateKey(parts[2]) {
			if v, err := strconv.Unquote(parts[3]); err == nil {
				return parts[1] + strconv.Quote(roundCoordinateText(v))
			}
			return parts[1] + `"***"`
		}
		if !isSensitiveKey(parts[2]) {
			return m
		}
		return parts[1] + `"***"`
	})
	s = dumpJSONCoordRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := dumpJSONCoordRe.FindStringSubmatch(m)
		if len(parts) != 3 {
			return m
		}
		return parts[1] + roundCoordinateText(parts[2])
	})
	s = dumpFormSecretRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := dumpFormSecretRe.FindStringSubmatch(m)
		if len(parts) != 3 {
			return m
		}
		if isCoordinateKey(parts[1]) {
			return parts[1] + "=" + roundCoordinateText(parts[2])
		}
		if !isSensitiveKey(parts[1]) {
			return m
		}
		return parts[1] + "=***"
	})
	return s
}
