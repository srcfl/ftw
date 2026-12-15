// Command ftw-homey is FTW's control core for the Homey Pro: the Lua driver
// host, the telemetry store, the control loop and its safety gates, and
// nothing else. It builds to js/wasm and runs inside the Homey app under
// homey/app, which lends it Node sockets (main_js.go, hostnet_js.go).
//
// The same code builds natively (main_other.go), so the core can be run and
// tested against the device simulators without Node. See homey/NOTES.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/drivers"
	modbuscli "github.com/srcfl/ftw/go/internal/modbus"
	mqttcli "github.com/srcfl/ftw/go/internal/mqtt"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Version is set at build time with -ldflags.
var Version = "dev"

// Reasons the dispatch gate is closed. The first two match cmd/ftw's.
const (
	gateOpen              = ""
	gateMeterStale        = "site_meter_stale"
	gatePhaseCurrentStale = "site_phase_currents_stale"
	// gateNoSiteMeter: cmd/ftw lets a site without a meter dispatch; this
	// core refuses, since every mode it offers steers on the meter.
	gateNoSiteMeter = "no_site_meter"
	gateStopped     = "stopped"
)

// Modes this core offers. Planner modes need the planner, which v0 leaves
// out (NOTES.md, "Planner").
var offeredModes = map[control.Mode]bool{
	control.ModeIdle:            true,
	control.ModeSelfConsumption: true,
	control.ModePeakShaving:     true,
	control.ModeCharge:          true,
}

// ErrModeUnavailable names a mode this core does not run.
var ErrModeUnavailable = errors.New("mode not available on this core")

// Options start a core.
type Options struct {
	// Config is an ordinary FTW configuration, YAML or JSON. Only the site,
	// fuse, batteries and drivers sections are used.
	Config string `json:"config"`
	// BaseDir resolves relative driver Lua paths.
	BaseDir string `json:"base_dir"`
	// Mode is the control mode to start in; empty keeps self_consumption.
	Mode string `json:"mode"`
}

// Core is one running FTW control core.
type Core struct {
	cfg         *config.Config
	tel         *telemetry.Store
	reg         *drivers.Registry
	caps        map[string]float64 // controllable batteries → capacity Wh
	observeOnly map[string]bool
	interval    time.Duration
	watchdog    time.Duration

	mu       sync.Mutex // guards everything below
	ctrl     *control.State
	gate     string
	defaults map[string]bool // drivers defaulted while the gate is closed
	targets  []control.DispatchTarget
	sendErrs map[string]string
	tickAt   time.Time
	ticks    uint64
	stopped  bool

	cancel context.CancelFunc
	done   chan struct{}
}

// NewCore parses the configuration and builds the core without starting
// any driver.
func NewCore(opts Options) (*Core, error) {
	cfg, err := config.Parse([]byte(opts.Config), opts.BaseDir)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	for _, w := range cfg.LoadWarnings {
		slog.Warn("config", "warning", w)
	}
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	reg.MQTTFactory = func(name string, c *config.MQTTConfig) (drivers.MQTTCap, error) {
		return mqttcli.DialWithOptions(c.Host, c.Port, c.Username, c.Password, "ftw-"+name, c.AllowUnverifiedLocal)
	}
	modbus := modbuscli.NewEngine()
	reg.ModbusFactory = func(name string, c *config.ModbusConfig) (drivers.ModbusCap, error) {
		return modbus.OpenWithTimeout(c.Host, c.Port, c.UnitID, c.AllowUnverifiedLocal, time.Duration(c.TimeoutS)*time.Second)
	}
	// No SerialFactory: a Homey has no serial port to lend, so a driver
	// that asks for one fails to start with "capability not granted".

	c := &Core{
		cfg:         cfg,
		tel:         tel,
		reg:         reg,
		caps:        batteryCapacities(cfg),
		observeOnly: map[string]bool{},
		interval:    time.Duration(cfg.Site.ControlIntervalS) * time.Second,
		watchdog:    time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second,
		ctrl:        newControlState(cfg),
		sendErrs:    map[string]string{},
	}
	if c.interval <= 0 {
		c.interval = 2 * time.Second
	}
	if c.watchdog <= 0 {
		c.watchdog = 60 * time.Second
	}
	for _, d := range cfg.ModbusControlDrivers() {
		if d.ObserveOnly {
			c.observeOnly[d.Name] = true
		}
	}
	if opts.Mode != "" {
		if err := c.SetMode(opts.Mode); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// newControlState is the part of cmd/ftw's newControlStateFromConfig that
// this core uses: no planner, no loadpoints, no solar feed.
func newControlState(cfg *config.Config) *control.State {
	ctrl := control.NewState(cfg.Site.GridTargetW, cfg.Site.GridToleranceW, cfg.SiteMeterDriver())
	if cfg.Site.Gain != 0 {
		ctrl.PI.Kp = cfg.Site.Gain
	}
	ctrl.SlewRateW = cfg.Site.SlewRateW
	if cfg.Site.SlewEnabled != nil {
		ctrl.SlewEnabled = *cfg.Site.SlewEnabled
	}
	ctrl.MinDispatchIntervalS = cfg.Site.MinDispatchIntervalS
	ctrl.ControlIntervalS = cfg.Site.ControlIntervalS
	ctrl.InverterGroups = map[string]string{}
	ctrl.SupportsPVCurtail = map[string]bool{}
	ctrl.DriverLimits = map[string]control.PowerLimits{}
	for _, d := range cfg.ModbusControlDrivers() {
		if d.InverterGroup != "" {
			ctrl.InverterGroups[d.Name] = d.InverterGroup
		}
		if d.ObserveOnly {
			continue
		}
		ctrl.DriverLimits[d.Name] = driverLimits(d, cfg.Batteries[d.Name])
	}
	ctrl.SiteFuseAmps = cfg.Fuse.MaxAmps
	ctrl.SiteFuseVoltage = cfg.Fuse.Voltage
	ctrl.SiteFusePhases = cfg.Fuse.Phases
	ctrl.SiteFuseSafetyA = cfg.Fuse.EffectiveSafetyMarginA()
	ctrl.MaxExportW = cfg.Site.MaxExportW
	return ctrl
}

// driverLimits follows cmd/ftw's batteryPowerLimits and driverLimitsFrom
// with the planner off: the driver's or battery's power limits, and the
// battery's own SoC window.
func driverLimits(d config.Driver, b config.Battery) control.PowerLimits {
	l := control.PowerLimits{
		MaxChargeW: control.MaxCommandW, MaxDischargeW: control.MaxCommandW,
		MaxChargeWSet: true, MaxDischargeWSet: true,
		SoCMax: 1,
	}
	if d.MaxChargeW > 0 {
		l.MaxChargeW = d.MaxChargeW
	}
	if d.MaxDischargeW > 0 {
		l.MaxDischargeW = d.MaxDischargeW
	}
	bothZero := b.MaxChargeW != nil && *b.MaxChargeW == 0 && b.MaxDischargeW != nil && *b.MaxDischargeW == 0
	if !bothZero {
		if b.MaxChargeW != nil && *b.MaxChargeW >= 0 {
			l.MaxChargeW = *b.MaxChargeW
		}
		if b.MaxDischargeW != nil && *b.MaxDischargeW >= 0 {
			l.MaxDischargeW = *b.MaxDischargeW
		}
	}
	if b.SoCMax != nil {
		l.SoCMax, l.SoCMaxSet = *b.SoCMax, true
	}
	if b.SoCMin != nil {
		l.SoCMin, l.SoCMinSet = *b.SoCMin, true
	}
	return l
}

// batteryCapacities lists the batteries dispatch may command, as cmd/ftw's
// driverCapacitiesFrom does with controllableOnly: observe-only, telemetry-
// only, read-only and EV drivers are left out.
func batteryCapacities(cfg *config.Config) map[string]float64 {
	evs := map[string]bool{}
	for _, lp := range cfg.Loadpoints {
		evs[lp.DriverName] = true
	}
	var catalog []drivers.CatalogEntry
	for _, d := range cfg.Drivers {
		if e, err := drivers.ParseCatalogFile(d.Lua); err == nil {
			catalog = append(catalog, e)
		}
	}
	out := map[string]float64{}
	for _, d := range cfg.ModbusControlDrivers() {
		switch {
		case d.Disabled, d.BatteryCapacityWh <= 0, d.ObserveOnly, d.BatteryTelemetryOnly, evs[d.Name]:
			continue
		case drivers.IsReadOnlyDriver(catalog, d.Lua), drivers.IsEVOrVehicleDriver(catalog, d.Lua):
			continue
		}
		out[d.Name] = d.BatteryCapacityWh
	}
	return out
}

// Start spawns the configured drivers and the control loop.
func (c *Core) Start(ctx context.Context) {
	ctx, c.cancel = context.WithCancel(ctx)
	c.done = make(chan struct{})
	for _, d := range config.WithBatterySoCBounds(c.cfg.ModbusControlDrivers(), c.cfg.Batteries) {
		if d.Disabled {
			continue
		}
		if err := c.reg.Add(ctx, d); err != nil {
			slog.Warn("failed to start driver", "name", d.Name, "err", err)
		}
	}
	go c.loop(ctx)
}

func (c *Core) loop(ctx context.Context) {
	defer close(c.done)
	t := time.NewTicker(c.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			c.Tick(ctx, now)
		}
	}
}

// Stop ends the control loop and stops the drivers, each handing its device
// back to its autonomous default.
func (c *Core) Stop() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	c.gate = gateStopped
	c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
		<-c.done
	}
	// Removing a driver runs its default mode (drivers.stopDevice).
	c.reg.ShutdownAll()
}

// Tick runs one control cycle: the watchdog, the dispatch gate, dispatch.
func (c *Core) Tick(ctx context.Context, now time.Time) {
	defaulted := map[string]bool{}
	for _, tr := range c.tel.WatchdogScan(c.watchdog) {
		if tr.Online {
			slog.Info("driver telemetry recovered", "name", tr.Name)
			continue
		}
		slog.Warn("driver telemetry stale; reverting it to autonomous", "name", tr.Name, "timeout", c.watchdog)
		c.sendDefaults(ctx, []string{tr.Name}, "watchdog")
		defaulted[tr.Name] = true
	}

	c.mu.Lock()
	c.ticks++
	c.tickAt = now
	c.ctrl.ObserveSiteImport(c.tel)
	gate := c.siteGateLocked(now)
	var pending []string
	if gate != gateOpen {
		if c.gate == gateOpen || c.defaults == nil {
			slog.Warn("site dispatch inhibited; reverting drivers to autonomous", "reason", gate)
			c.defaults = map[string]bool{}
		}
		for _, name := range c.reg.Names() {
			if !c.defaults[name] {
				c.defaults[name] = true
				if !defaulted[name] {
					pending = append(pending, name)
				}
			}
		}
		c.ctrl.ClearBatteryManualHold()
		c.targets = nil
	} else if c.gate != gateOpen {
		slog.Info("site dispatch freshness recovered")
		c.defaults = nil
	}
	c.gate = gate
	var targets []control.DispatchTarget
	if gate == gateOpen {
		fuseMaxW := c.ctrl.SiteFuseAmps * c.ctrl.SiteFuseVoltage * float64(c.ctrl.SiteFusePhases)
		targets = control.ComputeDispatch(c.tel, c.ctrl, c.caps, fuseMaxW)
		c.targets = targets
	}
	c.mu.Unlock()

	if len(pending) > 0 {
		c.sendDefaults(ctx, pending, gate)
	}
	// Commands go out with no lock held: a send waits on the driver, and in
	// js/wasm on the host's socket.
	for _, t := range targets {
		if c.observeOnly[t.Driver] {
			continue
		}
		payload, _ := json.Marshal(map[string]any{"action": "battery", "power_w": t.TargetW})
		cmdCtx, cancel := context.WithTimeout(ctx, c.commandTimeout())
		err := c.reg.Send(cmdCtx, t.Driver, payload)
		cancel()
		c.noteSend(t.Driver, err)
	}
}

// siteGateLocked is cmd/ftw's pre-dispatch freshness gate
// (site_dispatch_safety.go): a stale or frozen site meter, or stale phase
// currents once the meter reports them and a fuse is set, close dispatch.
func (c *Core) siteGateLocked(now time.Time) string {
	if c.stopped {
		return gateStopped
	}
	meter := c.ctrl.SiteMeterDriver
	if meter == "" {
		return gateNoSiteMeter
	}
	c.ctrl.ObserveSiteMeterFreeze(c.tel, now)
	_, at, ok := c.tel.OnlineMeterW(meter)
	if !ok || now.Sub(at) > c.watchdog || c.ctrl.SiteMeterFrozen() {
		return gateMeterStale
	}
	if c.ctrl.SiteFuseAmps > 0 && !phaseCurrentsFresh(c.tel.LatestMetricsByDriver(meter), c.ctrl.SiteFusePhases, c.watchdog, now) {
		return gatePhaseCurrentStale
	}
	return gateOpen
}

// phaseCurrentsFresh follows cmd/ftw's phaseCurrentsFromSnapshots: phase
// currents are optional until the meter has reported one; from then on
// every configured phase must stay fresh.
func phaseCurrentsFresh(metrics []telemetry.MetricSnapshot, phases int, timeout time.Duration, now time.Time) bool {
	if phases <= 0 || phases > 3 {
		phases = 3
	}
	byName := make(map[string]telemetry.MetricSnapshot, len(metrics))
	for _, m := range metrics {
		byName[m.Name] = m
	}
	available, fresh := false, true
	for _, name := range []string{"meter_l1_a", "meter_l2_a", "meter_l3_a"}[:phases] {
		m, ok := byName[name]
		if !ok {
			fresh = false
			continue
		}
		available = true
		if now.Sub(m.UpdatedAt) > timeout {
			fresh = false
		}
	}
	return !available || fresh
}

func (c *Core) commandTimeout() time.Duration {
	if c.interval < 2*time.Second {
		return 2 * time.Second
	}
	return c.interval
}

func (c *Core) sendDefaults(ctx context.Context, names []string, reason string) {
	for _, name := range names {
		if c.observeOnly[name] {
			continue
		}
		cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := c.reg.SendDefault(cmdCtx, name)
		cancel()
		if err != nil {
			slog.Warn("driver default command failed", "name", name, "reason", reason, "err", err)
		}
	}
}

func (c *Core) noteSend(driver string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		slog.Warn("driver command failed", "name", driver, "err", err)
		c.sendErrs[driver] = err.Error()
		return
	}
	delete(c.sendErrs, driver)
}

// SetMode changes the control mode.
func (c *Core) SetMode(mode string) error {
	m := control.Mode(mode)
	if !offeredModes[m] {
		return fmt.Errorf("%w: %q (offered: idle, self_consumption, peak_shaving, charge)", ErrModeUnavailable, mode)
	}
	c.mu.Lock()
	c.ctrl.Mode = m
	c.mu.Unlock()
	slog.Info("mode changed", "mode", m)
	return nil
}

// Reading is one measured value with the time it arrived. A value that is
// not live is absent, never a stale number shown as current.
type Reading struct {
	W    float64 `json:"w"`
	AtMs int64   `json:"at_ms"`
}

// DriverState is one driver's health as Core sees it.
type DriverState struct {
	Name          string `json:"name"`
	Status        string `json:"status"`
	LastSuccessMs int64  `json:"last_success_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	CommandError  string `json:"command_error,omitempty"`
}

// Status is what the host shows. Power uses the site convention: positive
// flows into the site (grid import, battery charge), negative flows out
// (export, PV production, discharge).
type Status struct {
	Version    string                   `json:"version"`
	Mode       string                   `json:"mode"`
	Dispatch   string                   `json:"dispatch"` // "ok" or why it is closed
	TickAtMs   int64                    `json:"tick_at_ms,omitempty"`
	Ticks      uint64                   `json:"ticks"`
	Grid       *Reading                 `json:"grid,omitempty"`
	PV         *Reading                 `json:"pv,omitempty"`
	Battery    *Reading                 `json:"battery,omitempty"`
	BatterySoC *float64                 `json:"battery_soc,omitempty"` // 0..1, capacity-weighted
	Targets    []control.DispatchTarget `json:"targets"`
	Drivers    []DriverState            `json:"drivers"`
}

// Status reports the latest live readings, the gate and driver health.
func (c *Core) Status() Status {
	c.mu.Lock()
	st := Status{
		Version:  Version,
		Mode:     string(c.ctrl.Mode),
		Dispatch: c.gate,
		Ticks:    c.ticks,
		Targets:  append([]control.DispatchTarget{}, c.targets...),
		Drivers:  []DriverState{},
	}
	if !c.tickAt.IsZero() {
		st.TickAtMs = c.tickAt.UnixMilli()
	}
	if c.ticks == 0 && st.Dispatch == gateOpen {
		st.Dispatch = "starting"
	} else if st.Dispatch == gateOpen {
		st.Dispatch = "ok"
	}
	meter := c.ctrl.SiteMeterDriver
	sendErrs := make(map[string]string, len(c.sendErrs))
	for k, v := range c.sendErrs {
		sendErrs[k] = v
	}
	c.mu.Unlock()

	if w, at, ok := c.tel.OnlineMeterW(meter); ok {
		st.Grid = &Reading{W: w, AtMs: at.UnixMilli()}
	}
	st.PV = c.sumOnline(telemetry.DerPV)
	st.Battery = c.sumOnline(telemetry.DerBattery)
	var socWh, capWh float64
	for _, r := range c.tel.LiveBatteryReadings() {
		if r.SoC == nil {
			continue
		}
		w := c.capacity(r.Driver)
		socWh += *r.SoC * w
		capWh += w
	}
	if capWh > 0 {
		soc := socWh / capWh
		st.BatterySoC = &soc
	}

	health := c.tel.AllHealth()
	names := make([]string, 0, len(health))
	for name := range health {
		names = append(names, name)
	}
	sort.Strings(names)
	now := time.Now()
	for _, name := range names {
		h := health[name]
		d := DriverState{Name: name, Status: h.ShownStatus(now).String(), Error: h.ShownError(now), CommandError: sendErrs[name]}
		if h.LastSuccess != nil {
			d.LastSuccessMs = h.LastSuccess.UnixMilli()
		}
		st.Drivers = append(st.Drivers, d)
	}
	return st
}

// sumOnline adds the live power of every driver of one type. The sum is as
// old as its oldest part, so that is the time it carries.
func (c *Core) sumOnline(t telemetry.DerType) *Reading {
	var r *Reading
	for name := range c.tel.OnlineRawWByType(t) {
		w, at, ok := c.tel.OnlineRawW(name, t)
		if !ok {
			continue
		}
		if r == nil {
			r = &Reading{AtMs: at.UnixMilli()}
		}
		r.W += w
		r.AtMs = min(r.AtMs, at.UnixMilli())
	}
	return r
}

// capacity weights a battery's SoC; a battery without a configured
// capacity counts as 1 Wh, so it still shows when it is the only one.
func (c *Core) capacity(driver string) float64 {
	for _, d := range c.cfg.Drivers {
		if d.Name == driver && d.BatteryCapacityWh > 0 {
			return d.BatteryCapacityWh
		}
	}
	return 1
}
