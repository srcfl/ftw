package drivers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

var (
	// ErrControlBlocked is returned until the driver's autonomous default has
	// completed successfully after an ambiguous or failed control command.
	ErrControlBlocked = errors.New("driver control is blocked until autonomous default is confirmed")
	// ErrCommandMayHaveRun is returned when the caller canceled while the
	// driver command had already started but its final result was not yet
	// available. The registry restores the driver's default independently.
	ErrCommandMayHaveRun = errors.New("driver command may have run")
	// ErrActuationHeld is returned while the site is off the grid. Device
	// writes are refused: setpoints, curtailment, phase changes, watchdog
	// defaults, startup defaults and host writes. Only the 0 W charger hold
	// and a forced charge pass (OffGridAllows). Unknown and a config reload
	// do not clear it; only a fresh on-grid reading does.
	ErrActuationHeld = errors.New("off-grid: FTW is observing, not controlling the site")
	// ErrObserveOnly is returned when a configured telemetry-only driver is
	// reached through a generic command or default path instead of the API
	// guard.
	ErrObserveOnly = errors.New("driver is observe_only and cannot be controlled")
	// ErrReadOnlyDriver rejects dispatch before the declared read-only Lua
	// command hook can run, even when that hook exists and would accept it.
	ErrReadOnlyDriver = errors.New("driver is read_only and cannot be controlled")
	// ErrCommandSuperseded is returned when a command no longer belongs
	// to the current per-driver control sequence. A confirmed default invalidates
	// older queued commands without reporting a device fault. In particular, ev_resume is
	// valid only immediately after the ev_pause that opened its cycle; any
	// intervening command, default, exclusion, or lifecycle stop cancels it.
	ErrCommandSuperseded = errors.New("driver command was superseded by a newer control boundary")
	// ErrCommandIneligible is returned when Core health has already excluded
	// an EV driver by the time its command reaches the per-driver command
	// owner. The device is not called.
	ErrCommandIneligible = errors.New("driver is not eligible for EV control")
)

type commandMayHaveRunError struct {
	cause error
}

func (e *commandMayHaveRunError) Error() string {
	return fmt.Sprintf("%s: %v", ErrCommandMayHaveRun, e.cause)
}

func (e *commandMayHaveRunError) Unwrap() error { return e.cause }

func (e *commandMayHaveRunError) Is(target error) bool {
	return target == ErrCommandMayHaveRun
}

const (
	defaultRecoveryTimeout = 5 * time.Second
	// commandRunTimeout is the least time a started command gets to finish.
	// The caller's deadline bounds its wait, not the device's answer.
	commandRunTimeout   = defaultRecoveryTimeout
	defaultRetryInitial = 100 * time.Millisecond
	defaultRetryMax     = 30 * time.Second
)

// DriverControlStatus describes the safety state that the API may expose to
// an operator. DefaultConfirmed is false unless the registry has completed a
// default-mode call successfully for the current driver instance.
type DriverControlStatus struct {
	Blocked          bool
	DefaultConfirmed bool
	RecoveryPending  bool
	Generation       uint64
}

// Registry manages running Lua driver instances — spawn, poll, command, stop.
// Thread-safe.
type Registry struct {
	tel                 *telemetry.Store
	troubleshootingMode bool
	// Set before Add. The callback reads the live installation mode.
	ControlBlocked func() bool
	// CommandBlocked stops new dispatch while safe defaults remain possible.
	CommandBlocked func() bool
	// ActuationHeld refuses every device write, defaults included, except
	// the 0 W charger hold and a charge the operator forced on one charger
	// (OffGridAllows). Set before Add. The
	// callback is live: a config reload that restarts a driver sees the
	// same latch and does not run driver_default_mode on the way back in.
	ActuationHeld func() bool
	// HeldAllows says which single command may still pass while
	// ActuationHeld is true. Nil means the off-grid allow-list
	// (OffGridAllows). Core sets it from its one hold (cmd/ftw), so a hold
	// that admits nothing can refuse the allow-list too.
	HeldAllows func(name string, payload []byte) bool
	// offGridForced names the chargers and V2X drivers the operator forced
	// to charge while the latch is held (offgrid_force.go), under offGridMu.
	offGridMu     sync.Mutex
	offGridForced map[string]struct{}

	// MQTTFactory creates an MQTT capability for a driver given its config.
	// Called on Add; the returned MQTTCap belongs to that driver alone.
	MQTTFactory func(name string, c *config.MQTTConfig) (MQTTCap, error)
	// ModbusFactory creates a Modbus capability.
	ModbusFactory func(name string, c *config.ModbusConfig) (ModbusCap, error)
	// SerialFactory opens one read-only local serial device.
	SerialFactory func(name string, c *config.SerialConfig) (SerialCap, error)
	// ARPLookup resolves an on-LAN IPv4 literal to a MAC for L2-stable
	// identity; hostnames and off-segment addresses yield ("", false).
	// Optional — when nil, devices fall back to endpoint-hash IDs.
	ARPLookup func(host string) (mac string, ok bool)
	// SecretPersister, when set, durably stores a driver secret (keyed by
	// credential owner + key) in the unwatched state KV. Wired by main.go.
	// Optional — when nil, host.persist_secret returns an error and the
	// driver degrades (an OAuth driver re-uses its last in-memory token).
	SecretPersister func(owner, key, value string) error
	// SecretOverride, when set, returns a durably-persisted secret for a
	// driver (the counterpart to SecretPersister). Applied over the
	// config.yaml value at driver_init so a rotated token survives a
	// restart. Returns ("", false) when no override exists.
	SecretOverride         func(owner, key string) (string, bool)
	VehicleWakeReservation func(makeName, serial string) (bool, time.Duration, error)
	// SiteLocation, when set, gives vehicle drivers the site's coordinates
	// (HostEnv.SiteLocation). Wired by main.go to the live config.
	SiteLocation func() (lat, lon float64, ok bool)
	// HasLoadpoint, when set, reports whether a loadpoint uses the driver.
	// Core then orders that charger, and driver_init gets _loadpoint = true.
	// Set before Add. Wired by main.go to the live config.
	HasLoadpoint func(driver string) bool
	// RuntimePolicyResolver returns the verified signed policy of a managed
	// read-only artifact. Nil means bundled, local and control-capable
	// signed drivers, which run without one.
	RuntimePolicyResolver func(config.Driver) (*RuntimePolicy, error)

	mu               sync.Mutex
	rec              map[string]*runningDriver
	recoveryRequired map[string]bool
	nextGeneration   uint64
	lifecycleMu      sync.Mutex
	lifecycleGates   map[string]*lifecycleGate
	spawnRetries     map[string]*spawnRetry
	spawnInflight    map[string]struct{}
	spawnRetryClosed bool
}

// lifecycleGate serializes every lifecycle transition for one driver name.
// The reference count lets unused gates leave the map, while an acquire that
// races the final release still keeps the same gate alive until it owns it.
type lifecycleGate struct {
	mu   sync.Mutex
	refs int
}

// NewRegistry builds a driver registry.
func NewRegistry(tel *telemetry.Store) *Registry {
	return &Registry{
		tel:              tel,
		rec:              map[string]*runningDriver{},
		recoveryRequired: map[string]bool{},
		lifecycleGates:   map[string]*lifecycleGate{},
	}
}

func (r *Registry) controlBlocked() bool {
	return r.ControlBlocked != nil && r.ControlBlocked()
}

func (r *Registry) actuationHeld() bool {
	return r != nil && r.ActuationHeld != nil && r.ActuationHeld()
}

// heldAllows reports whether a command may pass a held latch.
func (r *Registry) heldAllows(name string, payload []byte) bool {
	if r.HeldAllows != nil {
		return r.HeldAllows(name, payload)
	}
	return r.OffGridAllows(name, payload)
}

func (r *Registry) commandBlocked(payload []byte) bool {
	return r.CommandBlocked != nil && r.CommandBlocked() && !IsEVStanddown(payload)
}

// IsEVStanddown admits only the explicit stop forms used by Core. Extra
// fields cannot turn the zero-power exception into a different command.
func IsEVStanddown(payload []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil {
		return false
	}
	var action string
	if json.Unmarshal(fields["action"], &action) != nil {
		return false
	}
	if action == "ev_pause" && len(fields) == 1 {
		return true
	}
	var power *float64
	return action == "ev_set_current" && len(fields) == 2 && json.Unmarshal(fields["power_w"], &power) == nil && power != nil && *power == 0
}

func (r *Registry) acquireLifecycle(name string) func() {
	r.lifecycleMu.Lock()
	if r.lifecycleGates == nil {
		r.lifecycleGates = make(map[string]*lifecycleGate)
	}
	gate := r.lifecycleGates[name]
	if gate == nil {
		gate = &lifecycleGate{}
		r.lifecycleGates[name] = gate
	}
	gate.refs++
	r.lifecycleMu.Unlock()

	gate.mu.Lock()
	return func() {
		gate.mu.Unlock()
		r.lifecycleMu.Lock()
		gate.refs--
		if gate.refs == 0 && r.lifecycleGates[name] == gate {
			delete(r.lifecycleGates, name)
		}
		r.lifecycleMu.Unlock()
	}
}

// SetTroubleshootingMode updates the global incident-diagnostics flag used for
// subsequently started drivers. Use Reload to restart already-running drivers.
func (r *Registry) SetTroubleshootingMode(enabled bool) {
	r.mu.Lock()
	r.troubleshootingMode = enabled
	r.mu.Unlock()
}

// driverRuntime abstracts the Lua driver lifecycle so the registry's
// run-loop, command dispatch, and health tracking stay clean.
type driverRuntime interface {
	Init(ctx context.Context, configJSON []byte) error
	Poll(ctx context.Context) (time.Duration, error)
	Command(ctx context.Context, cmdJSON []byte) error
	DefaultMode(ctx context.Context) error
	Cleanup(ctx context.Context) error
	// Discard closes the runtime without driver_cleanup, which may write
	// hardware. Probes and observe_only drivers leave the device alone.
	Discard()
	Env() *HostEnv
}

// luaRuntime adapts *LuaDriver to driverRuntime. LuaDriver's internal
// signatures take a map (not raw JSON) for ergonomics, so we decode
// once at the boundary.
type luaRuntime struct{ *LuaDriver }

func (l *luaRuntime) Init(ctx context.Context, cfg []byte) error {
	var m map[string]any
	if len(cfg) > 0 {
		_ = json.Unmarshal(cfg, &m)
	}
	return l.LuaDriver.Init(ctx, m)
}
func (l *luaRuntime) DefaultMode(ctx context.Context) error {
	return l.LuaDriver.DefaultModeContext(ctx)
}
func (l *luaRuntime) Cleanup(ctx context.Context) error {
	l.LuaDriver.CleanupContext(ctx)
	return nil
}
func (l *luaRuntime) Release(ctx context.Context) error {
	return l.LuaDriver.ReleaseContext(ctx)
}

// releaser is a runtime that can hand its device back to the owner when the
// driver is removed for good. Returning ErrNoRelease means it cannot, and the
// registry stops it with driver_default_mode instead.
type releaser interface {
	Release(ctx context.Context) error
}

func (l *luaRuntime) Env() *HostEnv { return l.LuaDriver.Env }

func driverInitConfigJSON(cfg config.Driver, troubleshootingMode, loadpoint bool) []byte {
	if len(cfg.Config) == 0 && !troubleshootingMode && !cfg.SupportsPVCurtail && !loadpoint {
		return nil
	}
	m := make(map[string]any, len(cfg.Config)+3)
	for k, v := range cfg.Config {
		m[k] = v
	}
	if troubleshootingMode {
		m["_troubleshooting_mode"] = true
	}
	if cfg.SupportsPVCurtail {
		// Runtime-only ownership signal. A curtail-capable driver may use
		// this to release an FTW-owned stale limit on startup without
		// touching inverter limits when the operator has not opted in.
		m["_supports_pv_curtail"] = true
	}
	if loadpoint {
		// Runtime-only. Core runs driver_default_mode at every start, before
		// its first order. A charger driver must stand down then if Core
		// steers it, and leave it alone if the site only reads it.
		m["_loadpoint"] = true
	}
	b, _ := json.Marshal(m)
	return b
}

type runningDriver struct {
	driver             driverRuntime
	env                *HostEnv
	cfg                config.Driver
	readOnly           bool
	catalogID          string
	generation         uint64
	statusMu           sync.RWMutex
	controlBlocked     bool
	controlEpoch       uint64
	defaultConfirmed   bool
	recoveryPending    bool
	activeMu           sync.Mutex
	activeCancel       context.CancelFunc
	lifecycleCtx       context.Context
	lifecycleCancel    context.CancelFunc
	shutdownMu         sync.Mutex
	shutdownDefaultErr error
	// commandRevision and evPauseRevision belong only to runLoop. Defaults,
	// exclusion, and lifecycle cancellation advance the revision. A successful
	// ev_pause records it; ev_resume is admitted only while it is still current.
	// Ordinary successful setpoints may run during the 3 s pause dwell without
	// canceling the intended resume.
	commandRevision uint64
	evPauseRevision uint64
	evPauseCycleID  uint64
	evPausePending  bool
	// offGridStanddownNoted is set the first time this driver is sent the
	// explicit 0 W charger hold while the off-grid latch is held, so the
	// log line is once per outage rather than once per tick.
	offGridStanddownNoted bool
	// allowHeldWrite is true only for the duration of a command the latch
	// admits (the 0 W hold, or a forced charge), so the driver's own
	// register write for it is not refused with the rest of the host writes.
	allowHeldWrite atomic.Bool
	// Default-recovery backoff bounds; zero means defaultRetryInitial and
	// defaultRetryMax. Tests set them.
	retryInitial time.Duration
	retryMax     time.Duration
	// releaseOnStop is set before stop is sent when the owner removed or
	// disabled the driver. The send on stop orders it before the read.
	releaseOnStop bool
	// Poll loop coordination
	cmdCh     chan driverCmd
	defaultCh chan driverCmd
	stop      chan bool
	done      chan struct{}
}

// runTimeout is the least time one driver call gets: commandRunTimeout, or
// longer when a slow cloud driver asked for it in driver_init.
func (rd *runningDriver) runTimeout() time.Duration {
	timeout := commandRunTimeout
	if rd != nil && rd.env != nil {
		if t := rd.env.CommandTimeout(); t > timeout {
			timeout = t
		}
	}
	return timeout
}

func (rd *runningDriver) controlStatus() DriverControlStatus {
	rd.statusMu.RLock()
	defer rd.statusMu.RUnlock()
	return DriverControlStatus{
		Blocked:          rd.controlBlocked,
		DefaultConfirmed: rd.defaultConfirmed,
		RecoveryPending:  rd.recoveryPending,
		Generation:       rd.generation,
	}
}

func (rd *runningDriver) controlIsBlocked() bool {
	rd.statusMu.RLock()
	blocked := rd.controlBlocked
	rd.statusMu.RUnlock()
	return blocked
}

func (rd *runningDriver) commandEpoch() uint64 {
	rd.statusMu.RLock()
	defer rd.statusMu.RUnlock()
	return rd.controlEpoch
}

func (rd *runningDriver) commandRejection(epoch uint64) error {
	rd.statusMu.RLock()
	defer rd.statusMu.RUnlock()
	if rd.controlBlocked {
		return ErrControlBlocked
	}
	if epoch != rd.controlEpoch {
		return ErrCommandSuperseded
	}
	return nil
}

func (rd *runningDriver) markCommandApplied() {
	rd.statusMu.Lock()
	rd.defaultConfirmed = false
	rd.statusMu.Unlock()
}

func (rd *runningDriver) markDefaultConfirmed() {
	rd.statusMu.Lock()
	// A confirmed default ends all earlier control intent, including commands
	// still in the queue or waiting for room in it. New requests use this epoch.
	rd.controlEpoch++
	rd.controlBlocked = false
	rd.defaultConfirmed = true
	rd.recoveryPending = false
	rd.statusMu.Unlock()
}

// noteOffGridStanddown reports the first 0 W hold of an outage, for a log
// line once per outage rather than once per tick.
func (rd *runningDriver) noteOffGridStanddown() bool {
	rd.statusMu.Lock()
	defer rd.statusMu.Unlock()
	if rd.offGridStanddownNoted {
		return false
	}
	rd.offGridStanddownNoted = true
	return true
}

func (rd *runningDriver) clearOffGridStanddown() {
	rd.statusMu.Lock()
	rd.offGridStanddownNoted = false
	rd.statusMu.Unlock()
}

// releaseOffGridSuppression drops a recovery block that a default set and
// then could not run because the site went off grid. It does not claim the
// default succeeded and does not write.
func (rd *runningDriver) releaseOffGridSuppression() {
	rd.statusMu.Lock()
	rd.controlBlocked = false
	rd.recoveryPending = false
	rd.statusMu.Unlock()
}

func (rd *runningDriver) markDefaultRecoveryPending() {
	rd.statusMu.Lock()
	rd.controlBlocked = true
	rd.defaultConfirmed = false
	rd.recoveryPending = true
	rd.statusMu.Unlock()
}

// stopDevice is the last write before a driver stops. A driver the owner
// removed or disabled hands its device back with driver_release when it has
// one; every other stop, and a driver without release, uses
// driver_default_mode.
func stopDevice(ctx context.Context, rd *runningDriver) error {
	if rd.releaseOnStop {
		if rel, ok := rd.driver.(releaser); ok {
			err := rel.Release(ctx)
			if !errors.Is(err, ErrNoRelease) {
				if err != nil {
					slog.Error("driver failed to hand its device back on removal", "name", rd.cfg.Name, "err", err)
				} else {
					slog.Info("driver handed its device back on removal", "name", rd.cfg.Name)
				}
				return err
			}
		}
	}
	err := rd.driver.DefaultMode(ctx)
	if err != nil {
		slog.Error("driver failed to enter default mode during shutdown", "name", rd.cfg.Name, "err", err)
	}
	return err
}

// commandRunContext gives a started command at least least. A caller deadline
// shorter than that ends only the caller's wait; an explicit cancel still
// stops the command.
func commandRunContext(caller context.Context, least time.Duration) (context.Context, func()) {
	deadline, ok := caller.Deadline()
	if !ok || time.Until(deadline) >= least {
		return caller, func() {}
	}
	run, cancel := context.WithTimeout(context.WithoutCancel(caller), least)
	stop := context.AfterFunc(caller, func() {
		if errors.Is(caller.Err(), context.Canceled) {
			cancel()
		}
	})
	return run, func() {
		stop()
		cancel()
	}
}

func (rd *runningDriver) beginCommand(ctx context.Context) (context.Context, func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	parent := rd.lifecycleCtx
	if parent == nil {
		parent = context.Background()
	}
	commandCtx, cancel := context.WithCancel(parent)
	stopCaller := context.AfterFunc(ctx, cancel)
	rd.activeMu.Lock()
	rd.activeCancel = cancel
	rd.activeMu.Unlock()
	return commandCtx, func() {
		rd.activeMu.Lock()
		rd.activeCancel = nil
		rd.activeMu.Unlock()
		stopCaller()
		cancel()
	}
}

func (rd *runningDriver) cancelActiveCommand() {
	rd.activeMu.Lock()
	cancel := rd.activeCancel
	rd.activeMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (rd *runningDriver) cancelLifecycle() {
	if rd.lifecycleCancel != nil {
		rd.lifecycleCancel()
	}
}

func (rd *runningDriver) setShutdownDefaultError(err error) {
	rd.shutdownMu.Lock()
	rd.shutdownDefaultErr = err
	rd.shutdownMu.Unlock()
}

func (rd *runningDriver) shutdownDefaultFailed() bool {
	rd.shutdownMu.Lock()
	failed := rd.shutdownDefaultErr != nil
	rd.shutdownMu.Unlock()
	return failed
}

type commandState struct {
	mu        sync.Mutex
	started   bool
	completed bool
	err       error
}

func (s *commandState) markStarted() {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
}

func (s *commandState) finish(err error) {
	s.mu.Lock()
	s.completed = true
	s.err = err
	s.mu.Unlock()
}

func (s *commandState) snapshot() (err error, started, completed bool) {
	s.mu.Lock()
	err, started, completed = s.err, s.started, s.completed
	s.mu.Unlock()
	return err, started, completed
}

// commandContextError says whether a command that returned success was cut
// short. The caller's deadline only ends its wait, so a success that arrives
// after it still counts; an explicit cancel does not.
func commandContextError(requestCtx, executionCtx context.Context) error {
	if requestCtx != nil {
		if err := requestCtx.Err(); errors.Is(err, context.Canceled) {
			return err
		}
	}
	if executionCtx != nil {
		if err := executionCtx.Err(); err != nil {
			return err
		}
	}
	return nil
}

type driverCmd struct {
	kind          string
	ctx           context.Context
	payload       []byte
	result        chan error
	state         *commandState
	cycleID       uint64
	controlEpoch  uint64
	checkEVHealth bool
	// outcome runs on the per-driver actor after command/default recovery and
	// before the next queue item. It must stay bounded and perform no I/O.
	outcome func(error)
}

type driverCommandMetadata struct {
	Action string `json:"action"`
}

func commandMetadata(payload []byte) driverCommandMetadata {
	var command driverCommandMetadata
	_ = json.Unmarshal(payload, &command)
	return command
}

func isPhysicalEVCommand(action string) bool {
	switch action {
	case "ev_start", "ev_set_current", "ev_pause", "ev_resume":
		return true
	default:
		return false
	}
}

// Add spawns an operational driver. Before a legacy driver becomes
// controllable, it must confirm its autonomous default once for this
// process. A failed default leaves the driver registered but blocked so the
// recovery loop can retry without opening a control window.
func (r *Registry) Add(ctx context.Context, cfg config.Driver) error {
	release := r.acquireLifecycle(cfg.Name)
	defer release()
	return r.add(ctx, cfg, true)
}

// observeOnlyModbus is the link of a driver that may only watch its device: a
// connection test, or a device the owner set to observe_only. Skipping the
// driver's default mode is not enough, because a driver can write in its own
// driver_init: sungrow puts the inverter back in self-consumption there, which
// takes it from whoever controls it.
type observeOnlyModbus struct{ ModbusCap }

func (observeOnlyModbus) WriteSingle(uint16, uint16) error  { return ErrObserveOnly }
func (observeOnlyModbus) WriteMulti(uint16, []uint16) error { return ErrObserveOnly }

// AddProbe spawns a short-lived, read-only probe. Probes must not write a
// device's default mode during connection testing, and Send rejects them via
// the observe-only flag on the private config copy.
func (r *Registry) AddProbe(ctx context.Context, cfg config.Driver) error {
	cfg.ObserveOnly = true
	release := r.acquireLifecycle(cfg.Name)
	defer release()
	return r.add(ctx, cfg, false)
}

func actuationCapability(caps []string) bool {
	for _, c := range caps {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case "battery", "pv", "ev", "v2x", "v2x_charger", "vehicle", "heatpump":
			return true
		}
	}
	return false
}

// legacyDriverRequiresDefaultMode is the start-time safety gate for bundled
// and local drivers. A driver that can receive commands and claims an
// actuation capability must implement
// driver_default_mode so watchdog/shutdown have somewhere to hand the
// hardware back. read_only drivers are reporting-only even if they stub
// driver_command to refuse.
func legacyDriverRequiresDefaultMode(path string, hasCommand bool) (bool, error) {
	entry, err := ParseCatalogFile(path)
	if err != nil {
		return false, err
	}
	if entry.ReadOnly {
		return false, nil
	}
	return hasCommand && actuationCapability(entry.Capabilities), nil
}

// add is the shared driver construction path. The caller must hold the
// lifecycle gate for cfg.Name. startupDefault is false only for connection
// probes; operational drivers use the startup safety gate.
func (r *Registry) add(ctx context.Context, cfg config.Driver, startupDefault bool) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if _, exists := r.rec[cfg.Name]; exists {
		r.mu.Unlock()
		return fmt.Errorf("driver %q already registered", cfg.Name)
	}
	r.mu.Unlock()
	if startupDefault {
		prevDelay := r.takeSpawnRetry(cfg.Name)
		retryCfg := cfg
		defer func() {
			if err != nil {
				r.scheduleSpawnRetry(retryCfg, prevDelay, err)
			}
		}()
	}

	if cfg.Lua == "" {
		return fmt.Errorf("driver %q: must specify `lua` path", cfg.Name)
	}
	var policy *RuntimePolicy
	if r.RuntimePolicyResolver != nil {
		resolved, policyErr := r.RuntimePolicyResolver(cfg)
		if policyErr != nil {
			return fmt.Errorf("runtime policy: %w", policyErr)
		}
		policy = resolved
	}

	env := NewHostEnv(cfg.Name, r.tel)
	env.ControlBlocked = r.ControlBlocked
	env.ActuationHeld = r.ActuationHeld
	if entry, err := ParseCatalogFile(cfg.Lua); err == nil {
		env.SetupAuthPaths = append([]string{entry.AuthPostPath}, entry.AuthPostPaths...)
	}
	// runLoop owns the capabilities once the driver is registered. Until then
	// every failed return closes what it opened: a leaked MQTT client keeps
	// reconnecting under the same client ID and fights the next Add.
	registered := false
	defer func() {
		if !registered {
			env.closeCapabilities()
		}
	}()
	env.BatteryCapacityWh = cfg.BatteryCapacityWh
	env.BatteryTelemetryOnly = cfg.BatteryTelemetryOnly
	// Wire secret write-back (rotated OAuth tokens). The host must install
	// SecretPersister and SecretOverride before Add: init may persist a
	// secret, and the poll loop starts before Add returns.
	env.ReserveVehicleWake = func(makeName, serial string) (bool, time.Duration, error) {
		if cfg.ObserveOnly || r.VehicleWakeReservation == nil {
			return false, 30 * time.Minute, ErrNoCapability
		}
		return r.VehicleWakeReservation(makeName, serial)
	}
	env.SiteLocation = r.SiteLocation
	secretOwner := cfg.SecretOwner()
	env.PersistSecret = func(key, value string) error {
		if r.SecretPersister == nil {
			return fmt.Errorf("persist_secret: not supported on this host")
		}
		return r.SecretPersister(secretOwner, key, value)
	}
	if mq := cfg.EffectiveMQTT(); mq != nil && r.MQTTFactory != nil {
		dialCfg := *mq
		dialCfg.AllowUnverifiedLocal = cfg.Capabilities.AllowUnverifiedLocal
		cap, err := r.MQTTFactory(cfg.Name, &dialCfg)
		if err != nil {
			return fmt.Errorf("mqtt capability: %w", err)
		}
		env.WithMQTT(cap)
		env.SetEndpoint(fmt.Sprintf("mqtt://%s:%d", dialCfg.Host, dialCfg.Port))
		// Best-effort MAC resolution. Cross-VLAN devices return ""; that's
		// fine — device_id falls back to the endpoint.
		if r.ARPLookup != nil {
			if mac, ok := r.ARPLookup(dialCfg.Host); ok {
				env.SetMAC(mac)
			}
		}
	}
	if mb := cfg.EffectiveModbus(); mb != nil && r.ModbusFactory != nil {
		dialCfg := *mb
		dialCfg.AllowUnverifiedLocal = cfg.Capabilities.AllowUnverifiedLocal
		cap, err := r.ModbusFactory(cfg.Name, &dialCfg)
		if err != nil {
			return fmt.Errorf("modbus capability: %w", err)
		}
		if policy, ok := cap.(interface{ ReadOnly() bool }); ok && policy.ReadOnly() {
			cfg.ObserveOnly = true
			env.DeviceReadOnly = true
		}
		if cfg.ObserveOnly {
			cap = observeOnlyModbus{cap}
		}
		env.WithModbus(cap)
		env.SetEndpoint(fmt.Sprintf("modbus://%s:%d", dialCfg.Host, dialCfg.Port))
		if r.ARPLookup != nil {
			if mac, ok := r.ARPLookup(dialCfg.Host); ok {
				env.SetMAC(mac)
			}
		}
	}
	if serialCfg := cfg.Capabilities.Serial; serialCfg != nil && r.SerialFactory != nil {
		cap, err := r.SerialFactory(cfg.Name, serialCfg)
		if err != nil {
			return fmt.Errorf("serial capability: %w", err)
		}
		env.WithSerial(cap)
		env.SetEndpoint("serial://" + serialCfg.Address)
	}
	if cfg.Capabilities.HTTP != nil {
		env.WithHTTP()
		hosts := mergeAllowedHosts(cfg.Capabilities.HTTP.AllowedHosts, cfg.Config)
		// Cloud drivers declare their fixed network boundary in DRIVER.http_hosts.
		// Older saved configs (and connection probes built from them) may predate
		// that metadata and therefore have no capabilities.http.allowed_hosts.
		// Hydrate only from the Lua driver's own declaration; never from operator
		// input. Explicit config hosts are retained and merged above.
		if entry, err := ParseCatalogFile(cfg.Lua); err == nil {
			for _, h := range entry.HTTPHosts {
				h = strings.TrimSpace(h)
				if h != "" && !slices.Contains(hosts, h) {
					hosts = append(hosts, h)
				}
			}
		}
		if len(hosts) > 0 {
			env.WithHTTPAllowedHosts(hosts)
		}
		if pin := strings.TrimSpace(cfg.Capabilities.HTTP.TLSPinSHA256); pin != "" {
			env.WithHTTPTLSPin(pin)
		}
		if cfg.Capabilities.HTTP.AllowWrite {
			env.WithHTTPAllowWrite()
		}
		// A LAN HTTP device often has no serial until it answers, and the
		// HTTP branch sets no endpoint — so without this it has no stable
		// identity at all and its persistent state is orphaned on a DHCP
		// lease change. Probe only the driver's OWN address, never the
		// merged allowlist: that list also names vendor cloud endpoints,
		// which must not be identity candidates.
		if r.ARPLookup != nil {
			if host := httpDeviceHost(cfg.Config); host != "" {
				if mac, ok := r.ARPLookup(host); ok {
					env.SetMAC(mac)
				}
			}
		}
	}
	if cfg.Capabilities.AllowUnverifiedLocal {
		env.WithAllowUnverifiedLocal()
	}
	// A cloud driver that streams from a fixed vendor host declares it in
	// DRIVER.ws_hosts, as it declares http_hosts. For a driver whose config
	// already grants HTTP, the declaration grants the WebSocket for those
	// hosts, so a saved config needs no capabilities.websocket entry. A
	// driver without HTTP gets no network access from a file edit. Hosts
	// come only from the Lua driver's own declaration and are merged into
	// any the config lists.
	var wsHosts []string
	if cfg.Capabilities.WebSocket != nil {
		wsHosts = append(wsHosts, cfg.Capabilities.WebSocket.AllowedHosts...)
	}
	declaredWS := false
	if entry, err := ParseCatalogFile(cfg.Lua); err == nil && cfg.Capabilities.HTTP != nil {
		for _, h := range entry.WSHosts {
			h = strings.TrimSpace(h)
			if h != "" {
				declaredWS = true
				if !slices.Contains(wsHosts, h) {
					wsHosts = append(wsHosts, h)
				}
			}
		}
	}
	if cfg.Capabilities.WebSocket != nil || declaredWS {
		env.WithWS(NewGorillaWS(cfg.Name, cfg.Capabilities.AllowUnverifiedLocal))
		if len(wsHosts) > 0 {
			env.WithWSAllowedHosts(wsHosts)
		}
	}
	if cfg.Capabilities.TCP != nil {
		// Start with the explicit allowlist from YAML, then layer the
		// driver's own (host, port) on top as a TIGHT host:port entry —
		// not a bare host the way HTTP/WS do it. Raw TCP can hit any
		// service listening on the device (SSH, web UI, ...), so the
		// safe default is "exactly the port the driver was wired to";
		// the operator can still loosen this by listing bare hosts in
		// capabilities.tcp.allowed_hosts when they want any-port access.
		hosts := tcpAllowedHostsFor(cfg)
		env.WithTCP(NewNetTCP(cfg.Name, hosts, cfg.Capabilities.AllowUnverifiedLocal))
		if len(hosts) > 0 {
			env.WithTCPAllowedHosts(hosts)
		}
	}

	luaDrv, err := NewLuaDriverWithPolicy(cfg.Lua, env, policy)
	if err != nil {
		return fmt.Errorf("load lua: %w", err)
	}
	if !cfg.ObserveOnly {
		requiresDefault, catalogErr := legacyDriverRequiresDefaultMode(cfg.Lua, luaDrv.hasEntrypoint("driver_command"))
		if catalogErr != nil {
			luaDrv.CleanupContext(ctx)
			return fmt.Errorf("validate legacy driver controls: %w", catalogErr)
		}
		if requiresDefault && !luaDrv.hasEntrypoint("driver_default_mode") {
			luaDrv.CleanupContext(ctx)
			return fmt.Errorf("driver %q can be commanded but is missing required driver_default_mode", cfg.Name)
		}
	}
	var drv driverRuntime = &luaRuntime{LuaDriver: luaDrv}

	r.mu.Lock()
	troubleshootingMode := r.troubleshootingMode
	r.mu.Unlock()

	// Layer any durably-persisted secret overrides (e.g. a rotated OAuth
	// refresh_token from the unwatched state KV) over the config.yaml
	// values, for driver_init only. rd.cfg below keeps the ORIGINAL cfg so
	// the config-watcher's sameDriverConfig comparison stays stable — a
	// rotated token must never look like an operator edit (that would
	// trigger a restart→re-auth→rotate loop).
	initDriverCfg := cfg
	if r.SecretOverride != nil && len(cfg.Config) > 0 {
		merged := make(map[string]any, len(cfg.Config))
		for k, v := range cfg.Config {
			if ov, ok := r.SecretOverride(secretOwner, k); ok {
				merged[k] = ov
			} else {
				merged[k] = v
			}
		}
		initDriverCfg.Config = merged
	}

	// Pass the driver's config map as JSON to driver_init, with reserved
	// host-level keys injected only at runtime.
	loadpoint := r.HasLoadpoint != nil && r.HasLoadpoint(cfg.Name)
	initCfg := driverInitConfigJSON(initDriverCfg, troubleshootingMode, loadpoint)
	if err := drv.Init(ctx, initCfg); err != nil {
		if cfg.ObserveOnly || r.actuationHeld() {
			drv.Discard()
		} else {
			drv.Cleanup(ctx)
		}
		return fmt.Errorf("driver_init: %w", err)
	}
	var startupDefaultErr error
	actuationHeldAtStart := r.actuationHeld()
	if startupDefault && !cfg.ObserveOnly && !r.controlBlocked() && !actuationHeldAtStart {
		startupTimeout := defaultRecoveryTimeout
		if t := drv.Env().CommandTimeout(); t > startupTimeout {
			startupTimeout = t
		}
		defaultCtx, cancel := context.WithTimeout(ctx, startupTimeout)
		startupDefaultErr = drv.DefaultMode(defaultCtx)
		cancel()
		if startupDefaultErr != nil {
			slog.Error("driver failed to confirm autonomous default at startup; control remains blocked", "name", cfg.Name, "err", startupDefaultErr)
		}
	}

	lifecycleCtx, lifecycleCancel := context.WithCancel(context.Background())
	rd := &runningDriver{
		driver:          drv,
		env:             env,
		cfg:             cfg,
		readOnly:        driverDeclaresReadOnly(luaDrv.L),
		catalogID:       driverCatalogID(luaDrv.L),
		lifecycleCtx:    lifecycleCtx,
		lifecycleCancel: lifecycleCancel,
		cmdCh:           make(chan driverCmd, 8),
		defaultCh:       make(chan driverCmd, 1),
		stop:            make(chan bool, 1),
		done:            make(chan struct{}),
	}
	// The battery's declared idle tolerance belongs to this generation: the
	// one before it was dropped with its telemetry, and a version without it
	// leaves none. The owner's batteries.<name>.idle_tolerance_w still wins.
	// A value Core cannot use is ignored; it never stops the driver.
	idleW, idleDeclared, idleIgnored := driverIdleToleranceW(luaDrv.L)
	if idleIgnored != "" {
		slog.Warn("driver idle_tolerance_w ignored", "name", cfg.Name,
			"value", idleDeclared, "reason", idleIgnored,
			"range", fmt.Sprintf("%d–%d W", config.MinBatteryIdleToleranceW, config.MaxBatteryIdleToleranceW))
	}
	if r.tel != nil {
		r.tel.SetDriverIdleTolerance(cfg.Name, idleW)
	}
	controlBlockedAtStart := r.controlBlocked()
	rd.env.HeldWrites = func() bool { return rd.allowHeldWrite.Load() }
	r.mu.Lock()
	r.nextGeneration++
	rd.generation = r.nextGeneration
	inheritsRecovery := r.recoveryRequired[cfg.Name]
	if startupDefault && !cfg.ObserveOnly && !controlBlockedAtStart && !actuationHeldAtStart {
		if startupDefaultErr == nil {
			rd.defaultConfirmed = true
			if inheritsRecovery {
				delete(r.recoveryRequired, cfg.Name)
			}
		} else {
			rd.controlBlocked = true
			rd.defaultConfirmed = false
			rd.recoveryPending = true
		}
	} else if inheritsRecovery {
		// A replacement that cannot run a startup default (observe_only or a
		// probe) remains unavailable if its predecessor left a lifecycle gate.
		rd.controlBlocked = true
		rd.defaultConfirmed = false
		rd.recoveryPending = true
	}
	r.rec[cfg.Name] = rd
	r.mu.Unlock()
	// Create the health record eagerly so /api/status reflects
	// "driver is running" the instant Add returns, instead of
	// rendering as `not_running: true` until the first successful
	// emit. The previous lazy-on-emit pattern made a freshly-
	// restarted MQTT driver look dead until the first message
	// arrived (which can be 30+ s for slow telemetry topics), and
	// mis-presented an alive-but-waiting driver as a failed one.
	if r.tel != nil {
		r.tel.EnsureDriverHealth(cfg.Name)
		watchMQTTLink(r.tel, cfg.Name, env.MQTT)
	}
	registered = true
	go r.runLoop(rd)
	slog.Info("driver added", "name", cfg.Name, "path", cfg.Lua)
	return nil
}

// runLoop polls the driver at its requested cadence and handles commands.
func (r *Registry) runLoop(rd *runningDriver) {
	defer close(rd.done)
	ctx := rd.lifecycleCtx
	if ctx == nil {
		ctx = context.Background()
	}
	// The first tick can be held back by host.set_warmup_s for a device
	// that answers Modbus before its registers mean anything. Every
	// later tick uses the plain poll interval.
	interval := rd.env.FirstPollDelay()
	timer := time.NewTimer(interval)
	defer timer.Stop()
	invalidateCommandSequence := func() {
		rd.commandRevision++
		rd.evPausePending = false
	}
	var recoveryTimer *time.Timer
	var recoveryC <-chan time.Time
	retryInitial, retryMax := rd.retryInitial, rd.retryMax
	if retryInitial <= 0 {
		retryInitial = defaultRetryInitial
	}
	if retryMax <= 0 {
		retryMax = defaultRetryMax
	}
	retryDelay := retryInitial
	// pollFailed holds while the device's reads fail. The first good poll
	// after it is the device's return.
	pollFailed := false
	clearRecoveryTimer := func() {
		if recoveryTimer != nil {
			if !recoveryTimer.Stop() {
				select {
				case <-recoveryTimer.C:
				default:
				}
			}
		}
		recoveryC = nil
		retryDelay = retryInitial
	}
	scheduleRecovery := func() {
		d := retryDelay
		if d <= 0 {
			d = retryInitial
		}
		if recoveryTimer == nil {
			recoveryTimer = time.NewTimer(d)
		} else {
			if !recoveryTimer.Stop() {
				select {
				case <-recoveryTimer.C:
				default:
				}
			}
			recoveryTimer.Reset(d)
		}
		recoveryC = recoveryTimer.C
		rd.markDefaultRecoveryPending()
		if retryDelay < retryMax {
			retryDelay *= 2
			if retryDelay > retryMax {
				retryDelay = retryMax
			}
		}
	}
	defer clearRecoveryTimer()
	if rd.controlIsBlocked() {
		scheduleRecovery()
	}
	attemptDefault := func() error {
		if r.actuationHeld() {
			return ErrActuationHeld
		}
		if r.controlBlocked() {
			return fmt.Errorf("setup measurement mode blocks device defaults")
		}
		// The actor owns this transition. Invalidate any pause→resume
		// continuation before the default call starts, regardless of whether
		// the device later confirms it.
		invalidateCommandSequence()
		defaultCtx, cancel := context.WithTimeout(context.Background(), rd.runTimeout())
		defaultErr := rd.driver.DefaultMode(defaultCtx)
		if r.tel != nil {
			r.tel.EndCommandControl(rd.cfg.Name, defaultErr != nil)
		}
		cancel()
		if defaultErr != nil {
			scheduleRecovery()
			return defaultErr
		}
		rd.markDefaultConfirmed()
		clearRecoveryTimer()
		r.clearRecoveryRequired(rd.cfg.Name, rd)
		return nil
	}
	restoreAfterCommand := func(commandErr error) error {
		defaultErr := attemptDefault()
		commandOutcome := &commandMayHaveRunError{cause: commandErr}
		if defaultErr != nil {
			return errors.Join(commandOutcome, fmt.Errorf("%w: restore default after ambiguous command: %v", ErrControlBlocked, defaultErr))
		}
		return commandOutcome
	}
	handleDefault := func(cmd driverCmd) {
		if r.actuationHeld() {
			// A default queued just before the latch must not write, and must
			// not leave the driver blocked until a default that will not run.
			rd.releaseOffGridSuppression()
			if cmd.result != nil {
				cmd.result <- ErrActuationHeld
			}
			return
		}
		if r.controlBlocked() {
			if cmd.result != nil {
				cmd.result <- fmt.Errorf("setup measurement mode blocks device defaults")
			}
			return
		}
		invalidateCommandSequence()
		cmdCtx := cmd.ctx
		if cmdCtx == nil {
			cmdCtx = ctx
		}
		// Once accepted, a safety default must survive its caller timing out
		// behind an older command, and a slow cloud driver gets the time it
		// asked for even when its caller waits less. A fresh bounded attempt
		// keeps that request durable without letting the actor block forever.
		var cancel context.CancelFunc
		least := rd.runTimeout()
		if deadline, ok := cmdCtx.Deadline(); cmdCtx.Err() != nil || ok && time.Until(deadline) < least {
			cmdCtx, cancel = context.WithTimeout(context.Background(), least)
		}
		err := rd.driver.DefaultMode(cmdCtx)
		if r.tel != nil {
			r.tel.EndCommandControl(rd.cfg.Name, err != nil)
		}
		if cancel != nil {
			cancel()
		}
		if err == nil {
			rd.markDefaultConfirmed()
			clearRecoveryTimer()
			r.clearRecoveryRequired(rd.cfg.Name, rd)
		} else {
			scheduleRecovery()
		}
		if cmd.result != nil {
			cmd.result <- err
		}
	}
	for {
		// Service an accepted autonomous default before normal control. The
		// blocked status still rejects a normal command if both queues become
		// ready between this check and the main select.
		select {
		case cmd := <-rd.defaultCh:
			handleDefault(cmd)
			continue
		default:
		}
		select {
		case skipDefault := <-rd.stop:
			skipDefault = skipDefault || r.controlBlocked() || r.actuationHeld()
			if skipDefault {
				rd.driver.Discard()
			} else {
				invalidateCommandSequence()
				shutdownCtx, cancel := context.WithTimeout(context.Background(), rd.runTimeout())
				defaultErr := stopDevice(shutdownCtx, rd)
				rd.setShutdownDefaultError(defaultErr)
				cancel()
				// The lifecycle context is already canceled. driver_cleanup
				// gets its own bound so the hand-back it performs (releasing
				// a PV curtailment, for one) still runs.
				cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), rd.runTimeout())
				_ = rd.driver.Cleanup(cleanupCtx)
				cancelCleanup()
			}
			rd.env.closeCapabilities()
			return
		case cmd := <-rd.defaultCh:
			handleDefault(cmd)
		case cmd := <-rd.cmdCh:
			var err error
			reportOutcome := cmd.outcome != nil
			cmdCtx := cmd.ctx
			if cmdCtx == nil {
				cmdCtx = ctx
			}
			if lifecycleErr := ctx.Err(); lifecycleErr != nil {
				invalidateCommandSequence()
				err = lifecycleErr
				if reportOutcome {
					cmd.outcome(err)
				}
				if cmd.state != nil {
					cmd.state.finish(err)
				}
				if cmd.result != nil {
					cmd.result <- err
				}
				continue
			}
			switch cmd.kind {
			case "command":
				standdown := IsEVStanddown(cmd.payload)
				heldWrite := r.actuationHeld() && r.heldAllows(rd.cfg.Name, cmd.payload)
				if r.actuationHeld() && !heldWrite {
					err = ErrActuationHeld
					break
				}
				if standdown && r.actuationHeld() && rd.noteOffGridStanddown() {
					slog.Info("off-grid: explicit charger stand-down at 0 W",
						"driver", rd.cfg.Name,
						"note", "phase changes and resume stay blocked")
				}
				if !r.actuationHeld() {
					rd.clearOffGridStanddown()
				}
				if r.controlBlocked() || r.commandBlocked(cmd.payload) {
					err = fmt.Errorf("setup measurement mode blocks device commands")
					break
				}
				metadata := commandMetadata(cmd.payload)
				action := metadata.Action
				cyclePause := action == "ev_pause" && cmd.cycleID != 0
				cycleResume := action == "ev_resume" && cmd.cycleID != 0
				if rejection := rd.commandRejection(cmd.controlEpoch); rejection != nil {
					err = rejection
					break
				}
				if cancelErr := cmdCtx.Err(); cancelErr != nil {
					if cycleResume && rd.evPausePending && rd.evPauseCycleID == cmd.cycleID {
						rd.evPausePending = false
					}
					err = cancelErr
					break
				}
				if action == "battery" && r.tel != nil {
					if health := r.tel.DriverHealth(rd.cfg.Name); health != nil && health.Calibrating {
						err = ErrCommandIneligible
						reportOutcome = false
						break
					}
				}
				if cmd.checkEVHealth && isPhysicalEVCommand(action) && r.tel != nil {
					health := r.tel.DriverHealth(rd.cfg.Name)
					if health == nil || !health.IsOnline() {
						invalidateCommandSequence()
						err = ErrCommandIneligible
						reportOutcome = false
						break
					}
				}
				if cycleResume && (!rd.evPausePending || rd.evPauseCycleID != cmd.cycleID || rd.evPauseRevision != rd.commandRevision) {
					err = ErrCommandSuperseded
					reportOutcome = false
					break
				}
				if cyclePause && rd.evPausePending {
					err = ErrCommandSuperseded
					reportOutcome = false
					break
				}
				if cmd.state != nil {
					cmd.state.markStarted()
				}
				if cyclePause || cycleResume {
					rd.evPausePending = false
				} else if action == "ev_start" || action == "ev_pause" || action == "ev_resume" {
					// An operator command starts a new intent and must cancel an
					// older automatic pause continuation, but remains valid on its
					// own (manual ev_resume does not require a cycle id).
					invalidateCommandSequence()
				}
				// A wallbox-cycle step keeps its caller's deadline. Its owner gives
				// up at that deadline and sends no resume, so a pause that lands
				// late must fail and restore the default, not latch as pending.
				runCtx, finishRun := cmdCtx, func() {}
				if cmd.cycleID == 0 {
					runCtx, finishRun = commandRunContext(cmdCtx, rd.runTimeout())
				}
				commandCtx, finishCommand := rd.beginCommand(runCtx)
				// SendDefault may close the control window after the earlier queue
				// check but before this actor installs activeCancel. Recheck once the
				// cancel hook exists; after this point a racing default cancels the
				// context passed to the runtime.
				if rejection := rd.commandRejection(cmd.controlEpoch); rejection != nil {
					finishCommand()
					finishRun()
					err = rejection
					break
				}
				var evidence telemetry.CommandEvidence
				if r.tel != nil {
					evidence = r.tel.BeginCommand(rd.cfg.Name, cmd.payload, time.Now())
				}
				if heldWrite {
					rd.allowHeldWrite.Store(true)
				}
				err = rd.driver.Command(commandCtx, cmd.payload)
				rd.allowHeldWrite.Store(false)
				if err == nil {
					err = commandContextError(cmdCtx, commandCtx)
				}
				if r.tel != nil {
					result := "accepted"
					if err != nil {
						result = "failed"
					}
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						result = "unconfirmed"
					}
					r.tel.CompleteCommand(evidence, result)
				}
				if err != nil {
					err = restoreAfterCommand(err)
				} else {
					rd.markCommandApplied()
				}
				if action == "wake_up" || action == "ev_wake" || action == "plug_in" {
					// A telemetry refresh may request an early read even when its
					// wake was throttled, and a plug-in asks for a read alone.
					// Apply that interval to the active timer.
					timer.Reset(rd.env.PollInterval())
				}
				finishCommand()
				finishRun()
				if err == nil && cyclePause {
					rd.evPausePending = true
					rd.evPauseRevision = rd.commandRevision
					rd.evPauseCycleID = cmd.cycleID
				}
			}
			if reportOutcome {
				cmd.outcome(err)
			}
			if cmd.state != nil {
				cmd.state.finish(err)
			}
			if cmd.result != nil {
				cmd.result <- err
			}
		case <-timer.C:
			// Register the poll as the active Lua call so SendDefault can
			// cancel it the same way it cancels an in-flight command.
			pollCtx, finishPoll := rd.beginCommand(ctx)
			returned, err := rd.driver.Poll(pollCtx)
			finishPoll()
			returnedFromOutage := err == nil && pollFailed
			pollFailed = err != nil
			if r.tel != nil {
				r.tel.CountPoll(err != nil)
			}
			if err != nil {
				slog.Warn("driver poll failed", "driver", rd.cfg.Name, "err", err)
				if r.tel != nil {
					r.tel.RecordDriverError(rd.cfg.Name, err.Error())
				}
			} else if r.tel != nil {
				// Bump TickCount so the loop is visibly alive in
				// /api/status, but DON'T touch LastSuccess — that
				// happens inside host.emit when the driver actually
				// delivers telemetry. A driver that polls without
				// emitting (waiting for first MQTT message, or feeding
				// stale cache after upstream death) needs to surface
				// as stale to the watchdog; otherwise a dead ferroamp
				// re-stamps LastSuccess every tick from cached values.
				r.tel.RecordDriverTick(rd.cfg.Name)
			}
			if r.tel != nil {
				// The poll's readings are in the store: whoever streams
				// them sends now, not on its next pulse.
				r.tel.Arrived()
			}
			// Re-arm at the interval the poll returned, or the standing one.
			interval = rd.env.nextPollInterval(returned)
			timer.Reset(interval)
			// A default that failed while the device was away is retried
			// on its first good poll, not when the backoff (up to 30 s)
			// next allows. Once per return: a device that reads but still
			// refuses waits for the backoff again.
			if returnedFromOutage && recoveryC != nil {
				if err := attemptDefault(); err != nil {
					slog.Error("driver default failed on its first good poll after an outage; control remains blocked", "name", rd.cfg.Name, "err", err)
				} else {
					slog.Info("driver default confirmed on its first good poll after an outage", "name", rd.cfg.Name)
				}
			}
		case <-recoveryC:
			if err := attemptDefault(); err != nil {
				slog.Error("driver default recovery failed; control remains blocked", "name", rd.cfg.Name, "err", err)
			}
		}
	}
}

// Remove stops and cleans up a driver. Idempotent. Also wipes the
// driver's entry from the telemetry store so the API status + UI stop
// showing a stale card for a driver that's no longer in config.
func (r *Registry) Remove(name string) {
	r.remove(name, false)
}

// RemoveProbe stops a short-lived probe driver without sending
// driver_default_mode. Test-connection probes must not change device
// operating mode as a side effect of cleanup.
func (r *Registry) RemoveProbe(name string) {
	r.remove(name, true)
}

// clearRecoveryRequired removes the name-level lifecycle gate only when the
// generation that confirmed default is still the current one. If a new
// generation was added while the old one was shutting down, that replacement
// must keep its own recovery gate and retry.
func (r *Registry) clearRecoveryRequired(name string, rd *runningDriver) {
	r.mu.Lock()
	if current, ok := r.rec[name]; ok && current != rd {
		r.mu.Unlock()
		return
	}
	delete(r.recoveryRequired, name)
	r.mu.Unlock()
}

func (r *Registry) remove(name string, skipDefault bool) {
	release := r.acquireLifecycle(name)
	defer release()
	r.removeLocked(name, skipDefault, false)
}

// removeReleasingLocked stops a driver the owner removed or disabled. Its
// last write is driver_release, so the device goes back to the owner's own
// settings rather than staying in FTW's safe stop. The caller holds the
// per-name lifecycle gate, so the instance cannot change in between.
func (r *Registry) removeReleasingLocked(name string) {
	r.mu.Lock()
	if rd, ok := r.rec[name]; ok {
		rd.releaseOnStop = true
	}
	r.mu.Unlock()
	r.removeLocked(name, false, false)
}

// removeLocked stops a driver while its per-name lifecycle gate is held. This
// lets Restart and Reload keep the old generation and its replacement in one
// serialized transition instead of opening an Add/Remove gap.
func (r *Registry) removeLocked(name string, skipDefault, replacing bool) {
	r.mu.Lock()
	_, pending := r.spawnRetries[name]
	r.mu.Unlock()
	r.takeSpawnRetry(name)
	skipDefault = skipDefault || r.controlBlocked() || r.actuationHeld()
	r.mu.Lock()
	rd, ok := r.rec[name]
	if !ok {
		r.mu.Unlock()
		if pending && !replacing && r.tel != nil {
			r.tel.Remove(name)
		}
		return
	}
	// Another party owns an observe_only device's actuation (a retailer VPP,
	// say). Stopping it must not write driver_default_mode or cleanup.
	skipDefault = skipDefault || rd.cfg.ObserveOnly
	if !skipDefault {
		if r.recoveryRequired == nil {
			r.recoveryRequired = make(map[string]bool)
		}
		// Gate a replacement before the old generation is canceled. A
		// concurrent Add must not become controllable while shutdown default
		// is still unknown.
		r.recoveryRequired[name] = true
	}
	delete(r.rec, name)
	r.mu.Unlock()
	// A legacy Lua command may be looping after it has already written the
	// device. Cancel it before waiting for the stop signal, otherwise
	// restart and shutdown can wait forever for runLoop.
	rd.cancelLifecycle()
	rd.cancelActiveCommand()
	rd.stop <- skipDefault
	<-rd.done
	if !skipDefault {
		if rd.shutdownDefaultFailed() {
			// A recovery timer may have succeeded while shutdown was
			// waiting. The shutdown result is the final lifecycle boundary,
			// so reassert the gate if that default failed.
			r.mu.Lock()
			if r.recoveryRequired == nil {
				r.recoveryRequired = make(map[string]bool)
			}
			r.recoveryRequired[name] = true
			r.mu.Unlock()
		} else {
			r.clearRecoveryRequired(name, rd)
		}
	}
	if r.tel != nil {
		if replacing {
			r.tel.RemoveForReplacement(name)
		} else {
			r.tel.Remove(name)
		}
	}
	slog.Info("driver removed", "name", name)
}

// Send dispatches a command JSON blob to a specific driver. Blocks until the
// driver's runLoop processes it or ctx expires.
func (r *Registry) Send(ctx context.Context, name string, payload []byte) error {
	_, err := r.sendWithGeneration(ctx, name, payload, 0, false, nil)
	return err
}

// SendWithOutcome is Send with one actor-owned completion step. outcome runs
// after any command-failure default recovery and before the next command for
// this driver, which lets Core publish exclusion without opening a queue gap.
// The callback must not perform I/O or wait on the registry.
func (r *Registry) SendWithOutcome(ctx context.Context, name string, payload []byte, outcome func(error)) error {
	_, err := r.sendWithGeneration(ctx, name, payload, 0, true, outcome)
	return err
}

// SendEVContinuation sends one internal pause/resume cycle step. cycleID is
// actor metadata, not part of the driver payload, so public/manual ev_resume
// remains a standalone command while Core's async continuation is ordered
// against defaults, exclusion, and driver lifecycle.
func (r *Registry) SendEVContinuation(ctx context.Context, name string, payload []byte, cycleID uint64) error {
	_, err := r.sendWithGeneration(ctx, name, payload, cycleID, true, nil)
	return err
}

func (r *Registry) sendWithGeneration(ctx context.Context, name string, payload []byte, cycleID uint64, checkEVHealth bool, outcome func(error)) (uint64, error) {
	// A charger stand-down at 0 W is the one write the off-grid latch
	// allows, so a car cannot drain the battery that keeps the house up.
	// A phase_mode field or a resume is not that write: on 2026-12-03
	// Easee logged that it re-asserted 0 A after a phaseMode write or
	// resume, which is a phase change with a 0 A side effect. A charger
	// the operator forced (offgrid_force.go) may also take an ordinary
	// charge command, never a phase field or a default.
	if r.actuationHeld() && !r.heldAllows(name, payload) {
		return 0, ErrActuationHeld
	}
	if r.controlBlocked() || r.commandBlocked(payload) {
		return 0, fmt.Errorf("setup measurement mode blocks device commands")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r.mu.Lock()
	rd, ok := r.rec[name]
	generation := uint64(0)
	if ok {
		generation = rd.generation
	}
	r.mu.Unlock()
	if !ok {
		return 0, fmt.Errorf("driver %q not found", name)
	}
	if rd.cfg.ObserveOnly {
		return generation, ErrObserveOnly
	}
	if rd.readOnly {
		return generation, ErrReadOnlyDriver
	}
	if err := ctx.Err(); err != nil {
		return generation, err
	}
	resCh := make(chan error, 1)
	state := &commandState{}
	epoch := rd.commandEpoch()
	select {
	case rd.cmdCh <- driverCmd{kind: "command", ctx: ctx, payload: payload, result: resCh, state: state, cycleID: cycleID, controlEpoch: epoch, checkEVHealth: checkEVHealth, outcome: outcome}:
	case <-ctx.Done():
		return generation, ctx.Err()
	}
	select {
	case err := <-resCh:
		return generation, err
	case <-ctx.Done():
		err, started, completed := state.snapshot()
		if completed {
			return generation, err
		}
		if started {
			return generation, &commandMayHaveRunError{cause: ctx.Err()}
		}
		return generation, ctx.Err()
	}
}

// SendDefault sends the default/watchdog command to a driver. Defaults use a
// dedicated one-slot queue so stale normal commands cannot prevent the
// autonomous path from being accepted. Once accepted, the generation stays
// blocked until the default succeeds or the recovery timer retries it. An
// observe_only driver is refused with ErrObserveOnly, as main's watchdog does.
func (r *Registry) SendDefault(ctx context.Context, name string) error {
	if r.actuationHeld() {
		return ErrActuationHeld
	}
	if r.controlBlocked() {
		return fmt.Errorf("setup measurement mode blocks device defaults")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	rd, ok := r.rec[name]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("driver %q not found", name)
	}
	if rd.cfg.ObserveOnly {
		return ErrObserveOnly
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Close the control window before enqueueing. Canceling the active Lua call
	// lets a context-aware host operation return to this same actor before the
	// queued default runs; the registry never calls one driver in parallel.
	rd.markDefaultRecoveryPending()
	rd.cancelActiveCommand()
	resCh := make(chan error, 1)
	cmd := driverCmd{kind: "default", ctx: ctx, result: resCh}
	select {
	case rd.defaultCh <- cmd:
	default:
		// Another accepted default already supplies the durable safety request.
		// Wait only for room or this caller's deadline.
		select {
		case rd.defaultCh <- cmd:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case err := <-resCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CanControl checks the loaded driver's write authority without sending a
// command. Registry.Send still checks it again for the selected generation.
func (r *Registry) CanControl(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	rd, ok := r.rec[name]
	return ok && !rd.readOnly && !rd.cfg.ObserveOnly
}

// DeclaresReadOnly reports whether the loaded driver named name declares
// read_only = true in its DRIVER table. loaded is false when no driver of
// that name runs, so a caller can tell "reads only" from "not running";
// CanControl answers false for both.
func (r *Registry) DeclaresReadOnly(name string) (readOnly, loaded bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rd, ok := r.rec[name]
	if !ok {
		return false, false
	}
	return rd.readOnly, true
}

// ControlStatus returns the command safety state for the current driver
// generation without creating or changing any state.
func (r *Registry) ControlStatus(name string) (DriverControlStatus, bool) {
	r.mu.Lock()
	rd, ok := r.rec[name]
	r.mu.Unlock()
	if !ok {
		return DriverControlStatus{}, false
	}
	return rd.controlStatus(), true
}

// Names returns the currently registered driver names.
// Env returns the HostEnv for a driver, or nil if not registered.
// Used by main to read identity (make/sn/mac/endpoint) after init.
func (r *Registry) Env(name string) *HostEnv {
	r.mu.Lock()
	rd, ok := r.rec[name]
	r.mu.Unlock()
	if !ok {
		return nil
	}
	return rd.env
}

func (r *Registry) Names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.rec))
	for n := range r.rec {
		out = append(out, n)
	}
	return out
}

// ShutdownAll stops every driver at once, so a slow or unreachable device
// does not hold back the others' default mode. Blocks until all poll loops
// exit.
func (r *Registry) ShutdownAll() {
	// An attempt in flight holds its gate and tears its driver down itself
	// once it sees the registry closed. Wait for it.
	for _, n := range r.closeSpawnRetries() {
		r.acquireLifecycle(n)()
	}
	var wg sync.WaitGroup
	for _, n := range r.Names() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.Remove(n)
		}()
	}
	wg.Wait()
}

// Reload diffs a new driver list against running state and applies add/
// remove/restart. Drivers with changed lua path, capabilities, or config
// map are restarted. Drivers marked Disabled are treated as "not in the
// new list" — running ones get stopped, missing ones are not added.
func (r *Registry) Reload(ctx context.Context, newDrivers []config.Driver, troubleshootingMode bool) {
	ctx = replacementContext(ctx)
	// Filter out disabled drivers — they behave like removed from the
	// registry's perspective but remain in config.yaml for re-enable.
	active := make([]config.Driver, 0, len(newDrivers))
	for _, d := range newDrivers {
		if d.Disabled {
			continue
		}
		active = append(active, d)
	}
	// Stop retrying a driver that failed to start and has left the config.
	for _, n := range r.pendingSpawnRetries() {
		if _, ok := findDriver(active, n); !ok {
			release := r.acquireLifecycle(n)
			r.removeLocked(n, false, false)
			release()
		}
	}

	r.mu.Lock()
	troubleshootingChanged := r.troubleshootingMode != troubleshootingMode
	r.troubleshootingMode = troubleshootingMode
	oldCfgs := make(map[string]config.Driver, len(r.rec))
	for n, rd := range r.rec {
		oldCfgs[n] = rd.cfg
	}
	r.mu.Unlock()

	// Remove or restart. Keep the same name gate through the whole transition;
	// otherwise an Add can register between Remove and the replacement Add.
	for n, old := range oldCfgs {
		newCfg, stillThere := findDriver(active, n)
		requiresRestart := stillThere && (troubleshootingChanged || !sameDriverConfig(old, newCfg))
		if !stillThere {
			// The owner removed or disabled it: hand the device back.
			release := r.acquireLifecycle(n)
			r.removeReleasingLocked(n)
			release()
		} else if requiresRestart {
			if troubleshootingChanged {
				slog.Info("driver troubleshooting mode changed, restarting", "name", n, "enabled", troubleshootingMode)
			} else {
				slog.Info("driver config changed, restarting", "name", n)
			}
			release := r.acquireLifecycle(n)
			r.removeLocked(n, false, true)
			if err := r.add(ctx, newCfg, true); err != nil {
				slog.Warn("reload driver failed", "name", n, "err", err)
			}
			release()
		}
	}
	// Add new
	for _, d := range active {
		release := r.acquireLifecycle(d.Name)
		r.mu.Lock()
		current, exists := r.rec[d.Name]
		var currentCfg config.Driver
		if exists {
			currentCfg = current.cfg
		}
		r.mu.Unlock()
		if exists && !troubleshootingChanged && sameDriverConfig(currentCfg, d) {
			release()
			continue
		}
		if exists {
			r.removeLocked(d.Name, false, true)
		}
		if err := r.add(ctx, d, true); err != nil {
			slog.Warn("add driver failed", "name", d.Name, "err", err)
		}
		release()
	}
}

// Restart stops a driver (if running) and re-adds it with the provided cfg.
// If cfg.Disabled is true, this is a no-op after the stop. Used by the API
// restart endpoint so the driver picks up fresh credentials / re-auths.
func (r *Registry) Restart(ctx context.Context, cfg config.Driver) error {
	release := r.acquireLifecycle(cfg.Name)
	defer release()
	r.removeLocked(cfg.Name, false, !cfg.Disabled)
	if cfg.Disabled {
		return nil
	}
	return r.add(replacementContext(ctx), cfg, true)
}

// Restart a driver by name using whatever cfg it was last started with.
// Returns an error if the driver isn't running (use Restart with a cfg
// to spawn from scratch).
func (r *Registry) RestartByName(ctx context.Context, name string) error {
	release := r.acquireLifecycle(name)
	defer release()
	r.mu.Lock()
	rd, ok := r.rec[name]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("driver %q not running", name)
	}
	cfg := rd.cfg
	r.removeLocked(name, false, !cfg.Disabled)
	if cfg.Disabled {
		return nil
	}
	return r.add(replacementContext(ctx), cfg, true)
}

// replacementContext keeps the caller's values but not its cancellation. A
// replacement Add runs after the old generation has already stopped, so an
// HTTP client that disconnects mid-restart must not cancel driver_init and
// leave the driver (perhaps the site meter) stopped until the next reload.
func replacementContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(ctx)
}

// PollInterval returns the cadence a running driver is polled at now.
// Repository activation uses it to wait for two fresh cycles before declaring
// a new artifact healthy.
func (r *Registry) PollInterval(name string) (time.Duration, bool) {
	r.mu.Lock()
	rd, ok := r.rec[name]
	r.mu.Unlock()
	if !ok {
		return 0, false
	}
	return rd.env.ScheduledPollInterval(), true
}

// tcpAllowedHostsFor builds the effective allowlist for a TCP-capable
// driver. Explicit `capabilities.tcp.allowed_hosts` entries come first
// (verbatim — operator can write either "host" or "host:port"). The
// driver's own `config.host` is then auto-added as a tight `host:port`
// entry when `config.port` is also set, falling back to bare host
// otherwise. The tight default is deliberate: raw TCP can poke any
// service on the same IP, so "P1 reader on :23" should not also grant
// access to SSH on :22 of the same device.
func tcpAllowedHostsFor(cfg config.Driver) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, 4)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	for _, h := range cfg.Capabilities.TCP.AllowedHosts {
		add(h)
	}
	if cfg.Config != nil {
		host, _ := cfg.Config["host"].(string)
		var port int
		switch p := cfg.Config["port"].(type) {
		case int:
			port = p
		case int64:
			port = int(p)
		case uint64:
			port = int(p)
		case float64:
			port = int(p)
		}
		// An IPv6 literal may come bracketed; the checker compares bare hosts.
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		}
		if host != "" && port > 0 {
			// JoinHostPort brackets an IPv6 literal, so the entry parses
			// as host and port again in tcpHostAllowed (#725).
			add(net.JoinHostPort(host, strconv.Itoa(port)))
		} else if host != "" {
			add(host)
		}
	}
	return out
}

// mergeAllowedHosts returns the explicit allowlist plus any host implied
// by the driver's free-form config (`host` or `url` keys), deduplicated.
// Saves the user from listing the same IP under both `config.host` and
// `capabilities.http.allowed_hosts` — the common foot-gun when a driver
// only talks to one device.
func mergeAllowedHosts(explicit []string, drvCfg map[string]any) []string {
	seen := make(map[string]struct{}, len(explicit)+2)
	out := make([]string, 0, len(explicit)+2)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	for _, h := range explicit {
		add(h)
	}
	if drvCfg != nil {
		if v, ok := drvCfg["host"].(string); ok {
			add(v)
		}
		if v, ok := drvCfg["url"].(string); ok {
			if u, err := url.Parse(v); err == nil && u.Host != "" {
				add(u.Host)
			}
		}
	}
	return out
}

// httpDeviceHost returns the address of the device an HTTP driver talks
// to, taken from its own config block: the `host` key, else the host part
// of `url`. Any port is stripped — ARP keys on the L3 address alone.
// Returns "" for a driver with neither (a cloud driver whose base URL
// lives in the Lua source, not in config).
func httpDeviceHost(drvCfg map[string]any) string {
	if drvCfg == nil {
		return ""
	}
	if v, ok := drvCfg["host"].(string); ok {
		if h := strings.TrimSpace(v); h != "" {
			host, _, _ := splitHostPortLower(h)
			return host
		}
	}
	if v, ok := drvCfg["url"].(string); ok {
		if u, err := url.Parse(strings.TrimSpace(v)); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	return ""
}

func findDriver(list []config.Driver, name string) (config.Driver, bool) {
	for _, d := range list {
		if d.Name == name {
			return d, true
		}
	}
	return config.Driver{}, false
}

func sameDriverConfig(a, b config.Driver) bool {
	if a.Lua != b.Lua ||
		a.IsSiteMeter != b.IsSiteMeter ||
		a.BatteryCapacityWh != b.BatteryCapacityWh ||
		a.BatteryTelemetryOnly != b.BatteryTelemetryOnly ||
		a.ObserveOnly != b.ObserveOnly ||
		a.SupportsPVCurtail != b.SupportsPVCurtail ||
		a.Disabled != b.Disabled ||
		a.Capabilities.AllowUnverifiedLocal != b.Capabilities.AllowUnverifiedLocal {
		return false
	}
	aMq, bMq := a.EffectiveMQTT(), b.EffectiveMQTT()
	if (aMq == nil) != (bMq == nil) {
		return false
	}
	if aMq != nil && (aMq.Host != bMq.Host || aMq.Port != bMq.Port ||
		aMq.Username != bMq.Username || aMq.Password != bMq.Password) {
		return false
	}
	aMb, bMb := a.EffectiveModbus(), b.EffectiveModbus()
	if (aMb == nil) != (bMb == nil) {
		return false
	}
	if aMb != nil && (aMb.Host != bMb.Host || aMb.Port != bMb.Port || aMb.UnitID != bMb.UnitID ||
		aMb.TimeoutS != bMb.TimeoutS || aMb.SolarmanSerial != bMb.SolarmanSerial) {
		return false
	}
	if !reflect.DeepEqual(a.Capabilities.Serial, b.Capabilities.Serial) ||
		a.Capabilities.Standalone != b.Capabilities.Standalone {
		return false
	}
	aTCP, bTCP := a.Capabilities.TCP, b.Capabilities.TCP
	if (aTCP == nil) != (bTCP == nil) {
		return false
	}
	if aTCP != nil && !reflect.DeepEqual(aTCP.AllowedHosts, bTCP.AllowedHosts) {
		return false
	}
	// add builds the HTTP and WebSocket grants into the host, so a revoked
	// allow_write or a rotated TLS pin needs a restart to reach the driver.
	// slices.Equal treats a nil and an empty allowlist alike, as add does,
	// so a settings save and its file-watcher reload agree.
	aHTTP, bHTTP := a.Capabilities.HTTP, b.Capabilities.HTTP
	if (aHTTP == nil) != (bHTTP == nil) {
		return false
	}
	if aHTTP != nil && (!slices.Equal(aHTTP.AllowedHosts, bHTTP.AllowedHosts) ||
		aHTTP.TLSPinSHA256 != bHTTP.TLSPinSHA256 || aHTTP.AllowWrite != bHTTP.AllowWrite) {
		return false
	}
	aWS, bWS := a.Capabilities.WebSocket, b.Capabilities.WebSocket
	if (aWS == nil) != (bWS == nil) {
		return false
	}
	if aWS != nil && !slices.Equal(aWS.AllowedHosts, bWS.AllowedHosts) {
		return false
	}
	// Compare the free-form Config map. Previously omitted, so a changed
	// cloud-driver password in drivers[i].config.password was silently
	// ignored by the hot-reload diff — the driver kept running with the
	// stale credentials. The empty-map case below handles nil versus empty.
	if len(a.Config) == 0 && len(b.Config) == 0 {
		return true
	}
	if reflect.DeepEqual(a.Config, b.Config) {
		return true
	}
	// YAML decodes whole numbers as int; JSON decodes them as float64.
	// Compare their wire values so a settings save and its file-watcher
	// reload do not restart an unchanged driver twice. JSON keeps strings,
	// booleans and numbers distinct, including inside nested settings.
	aj, aerr := json.Marshal(a.Config)
	bj, berr := json.Marshal(b.Config)
	return aerr == nil && berr == nil && bytes.Equal(aj, bj)
}
