package telemetry

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/units"
)

// DerType classifies what kind of reading a DER produces.
type DerType int

const (
	DerMeter DerType = iota
	DerPV
	DerBattery
	DerEV
	// DerV2X is a bidirectional EV charger. Its power uses the same
	// site convention as batteries: positive means charging the vehicle,
	// negative means discharging the vehicle into the site/grid.
	DerV2X
	// DerVehicle is a read-only reading from the connected vehicle
	// itself (e.g. via TeslaBLEProxy), distinct from DerEV which is
	// the charger. Carries SoC + `charge_limit_pct`/`charging_state`/
	// `time_to_full_min`/`stale` in Data. `soc_fresh=false` marks a
	// cached replay rather than a new upstream observation. RawW is
	// always 0 — vehicle readings don't conflict with dispatch math,
	// they only inform the loadpoint manager's SoC-source selection
	// and the UI.
	DerVehicle
)

var allDerTypes = []DerType{DerMeter, DerPV, DerBattery, DerEV, DerV2X, DerVehicle}

// AllDerTypes returns the DER types the telemetry store knows about.
func AllDerTypes() []DerType {
	out := make([]DerType, len(allDerTypes))
	copy(out, allDerTypes)
	return out
}

// String returns the canonical string form ("meter", "pv", "battery",
// "ev", "v2x_charger", "vehicle").
func (d DerType) String() string {
	switch d {
	case DerMeter:
		return "meter"
	case DerPV:
		return "pv"
	case DerBattery:
		return "battery"
	case DerEV:
		return "ev"
	case DerV2X:
		return "v2x_charger"
	case DerVehicle:
		return "vehicle"
	}
	return "unknown"
}

// ParseDerType parses the string form back into a DerType.
func ParseDerType(s string) (DerType, error) {
	switch s {
	case "meter":
		return DerMeter, nil
	case "pv":
		return DerPV, nil
	case "battery":
		return DerBattery, nil
	case "ev":
		return DerEV, nil
	case "v2x_charger":
		return DerV2X, nil
	case "vehicle":
		return DerVehicle, nil
	}
	return 0, fmt.Errorf("unknown der type %q", s)
}

// DerReading is one DER telemetry snapshot (raw + smoothed + optional SoC).
type DerReading struct {
	Driver       string
	DerType      DerType
	RawW         float64
	SmoothedW    float64
	SoC          *float64  // optional; 0..1 fraction for every DER including vehicles
	SoCUpdatedAt time.Time // last SoC source observation (receipt time for legacy drivers)
	// SoCCeiling is a battery's own charge ceiling, 0..1, and SoCCeilingAt
	// when its driver last reported it. Read it through SoCCeilingNow.
	SoCCeiling   *float64
	SoCCeilingAt time.Time
	// SoCFloorOnGrid and SoCFloorOffGrid are the minimum charge levels the
	// battery's device holds with the grid present and off the grid, 0..1,
	// and the *At fields when its driver last reported each. They are the
	// device's own settings, never defaults. Read them through
	// SoCFloorOnGridNow and SoCFloorOffGridNow.
	SoCFloorOnGrid    *float64
	SoCFloorOffGrid   *float64
	SoCFloorOnGridAt  time.Time
	SoCFloorOffGridAt time.Time
	Data              json.RawMessage
	UpdatedAt         time.Time
	// Poll is the driver poll the reading came from, as the driver host
	// numbers them; 0 when it came outside a poll.
	Poll uint64
}

// DriverStatus describes the health of one driver.
type DriverStatus int

const (
	StatusOk DriverStatus = iota
	StatusDegraded
	StatusOffline
)

func (s DriverStatus) String() string {
	switch s {
	case StatusOk:
		return "ok"
	case StatusDegraded:
		return "degraded"
	case StatusOffline:
		return "offline"
	}
	return "unknown"
}

// DriverHealth tracks per-driver health metrics.
type DriverHealth struct {
	Name              string
	Status            DriverStatus
	LastSuccess       *time.Time
	ConsecutiveErrors int
	LastError         string
	TickCount         uint64

	// StartedAt is when this record was created, which is when the driver
	// was added. Until its first success the watchdog measures from here,
	// so a driver that has not had time to emit is not already stale.
	StartedAt time.Time

	// WatchdogTimeoutOverride, when > 0, replaces the site-wide
	// timeout in WatchdogScan for this driver only. Drivers with
	// intrinsically slow polling cadences (Tesla BLE proxy, cloud
	// EV APIs) set this from lua via host.set_watchdog_timeout_s so
	// the loadpoint controller doesn't see them as flapping just
	// because their emit interval brushes the 60 s default. The
	// dispatcher still uses LastSuccess + this override for stale
	// detection — there is no separate "degraded" state.
	WatchdogTimeoutOverride time.Duration

	// DeviceFault means the driver reaches the device but the device
	// cannot actuate — e.g. a Ferroamp EnergyHub in Fault Mode with its
	// relays open. It is orthogonal to Status: the driver keeps emitting
	// fresh telemetry (so the watchdog sees it as alive and RecordSuccess
	// keeps Status=ok), but IsOnline() returns false so the dispatcher and
	// the MPC plan exclude it — otherwise we keep commanding a dead battery
	// and the un-delivered power silently becomes grid import.
	// DeviceFaultReason is operator-facing.
	//
	// Read it; do not assign it. It is derived from the two sources below
	// so that both reach every consumer — /api/health, the driver
	// inventory, the support report — through one field.
	Calibrating       bool
	DeviceFault       bool
	DeviceFaultReason string

	// The two writers behind DeviceFault, kept apart so neither can undo
	// the other. A driver re-asserts its own view on every poll; without
	// the split, a core-set fault would be cleared by the next poll of a
	// driver that believes the device is fine, and the two would flip the
	// derived flag back and forth for as long as the fault lasted.
	//
	// driverFault: the driver's own verdict, via host.set_device_fault.
	// commandFault: core's verdict, when the driver has refused the
	// commands core sent it. Refusing to actuate is the same condition
	// seen from the other end of the wire.
	driverFault        bool
	driverFaultReason  string
	commandFault       bool
	commandFaultReason string

	// LinkDownSince and LinkError describe a connection the driver depends
	// on, such as its MQTT broker, while it is down: since when, and why
	// ("MQTT broker 192.168.1.50:1883: not authorised"). Only SetDriverLink
	// writes them. Emits and poll errors leave them alone, so Modbus
	// readings that keep arriving cannot hide a dead broker. Status,
	// IsOnline and the source state ignore them; ShownStatus and ShownError
	// add them for the owner (link.go).
	LinkDownSince *time.Time
	LinkError     string
}

// refreshDeviceFault recomputes the derived fault from its two sources.
// The driver's own reason wins when both are set: it saw the device.
func (h *DriverHealth) refreshDeviceFault() {
	h.DeviceFault = h.driverFault || h.commandFault
	switch {
	case h.driverFault:
		h.DeviceFaultReason = h.driverFaultReason
	case h.commandFault:
		h.DeviceFaultReason = h.commandFaultReason
	default:
		h.DeviceFaultReason = ""
	}
}

// RecordSuccess resets error state and marks the driver healthy. Call
// this when the driver actually delivered fresh telemetry (i.e. on
// host.emit), not just when its poll loop returned without error.
// LastSuccess is the timestamp the watchdog uses to decide stale-
// ness, so it must only advance when real data flowed.
func (h *DriverHealth) RecordSuccess() {
	now := time.Now()
	h.LastSuccess = &now
	h.ConsecutiveErrors = 0
	h.LastError = ""
	h.Status = StatusOk
	h.TickCount++
}

// RecordTick marks one poll cycle as completed without error, but
// without claiming fresh data flowed. Bumps TickCount so the loop is
// visibly alive in /api/status, but leaves LastSuccess untouched so
// the watchdog correctly flips the driver offline when emits stop.
//
// Why split this from RecordSuccess: an MQTT-fed driver (ferroamp)
// caches the last payload per topic and emits from cache on every
// poll. If the upstream stops publishing — e.g. the EnergyHub loses
// power on a fuse blow — the cache stays populated, the lua poll
// returns nil, and without this split the registry's per-poll
// RecordSuccess would re-stamp LastSuccess forever. Issue: real-world
// outage on 2026-05-02 where ferroamp showed pv_w=-3996.7040 to four
// decimals identical for 30+ minutes after the inverter died.
func (h *DriverHealth) RecordTick() {
	h.TickCount++
}

// RecordError bumps the error counter and degrades the status after 3 in a row.
// An offline driver stays offline: only fresh data brings it back. Lifting it
// to degraded made its held readings live again until the next watchdog scan.
func (h *DriverHealth) RecordError(err string) {
	h.ConsecutiveErrors++
	h.LastError = err
	h.TickCount++
	if h.ConsecutiveErrors >= 3 && h.Status != StatusOffline {
		h.Status = StatusDegraded
	}
}

// SetOffline marks the driver offline. WatchdogScan is the only runtime
// caller: staleness is the one condition that takes a driver offline, so
// this is the single place that writes StatusOffline. Tests use it to put
// a driver in that state directly.
func (h *DriverHealth) SetOffline() {
	h.Status = StatusOffline
}

// SetDeviceFault records the driver's own verdict that the device can't
// actuate. Independent of Status so a driver that keeps emitting from cache
// doesn't flap it back on every RecordSuccess.
func (h *DriverHealth) SetDeviceFault(faulted bool, reason string) {
	h.driverFault = faulted
	h.driverFaultReason = ""
	if faulted {
		h.driverFaultReason = reason
	}
	h.refreshDeviceFault()
}

// SetCommandFault records core's verdict that the device can't actuate,
// because it refused the commands core sent it. Kept apart from
// SetDeviceFault so a driver still reporting itself healthy cannot clear it.
func (h *DriverHealth) SetCommandFault(faulted bool, reason string) {
	h.commandFault = faulted
	h.commandFaultReason = ""
	if faulted {
		h.commandFaultReason = reason
	}
	h.refreshDeviceFault()
}

// IsOnline reports the driver's health for inventories and diagnostics.
func (h *DriverHealth) IsOnline() bool {
	return h.Status != StatusOffline && !h.DeviceFault
}

// CanControl also requires the device to be outside autonomous calibration.
func (h *DriverHealth) CanControl() bool {
	return h.IsOnline() && !h.Calibrating
}

// TelemetryLive reports whether this driver's last reading is still a
// measurement of now. DeviceFault does not fail it: that flag means the
// device cannot take a command, not that its meter went quiet. A charger
// that refuses setpoints while still drawing 11 kW is live load, and the
// house-vs-car split, the app's EV node, and BatteryCoversEV all have to
// see it. StatusOffline is the watchdog's word that the reading is stale.
func (h *DriverHealth) TelemetryLive() bool {
	return h != nil && h.Status != StatusOffline
}

// LastReadFailed reports whether the driver's latest poll failed, so its
// readings are held from an earlier one. Only failed reads count: a refused
// command sets DeviceFault and leaves this alone.
func (h *DriverHealth) LastReadFailed() bool {
	return h != nil && h.ConsecutiveErrors > 0
}

// MetricSample is one (driver, metric, ts, value) tuple buffered for the
// long-format TS database. State.Store consumes these via FlushSamples.
type MetricSample struct {
	Driver string
	Metric string
	TsMs   int64
	Value  float64
	// Unit is the optional display unit from host.emit_metric ("°C", "Hz").
	// Carried to the TS DB so the metric catalog stays labelled across
	// restarts, not only while the driver is live.
	Unit string
}

// Store is the central telemetry sink that drivers emit into and that the
// control loop reads from. Thread-safe.
type Store struct {
	mu                  sync.RWMutex
	readings            map[string]*DerReading // key = driver + ":" + der_type
	filters             map[string]*KalmanFilter1D
	health              map[string]*DriverHealth
	commands            map[string]CommandEvidence
	controlObservations map[string][]ControlObservation
	// inverters holds each driver's latest inverter stream reading, apart
	// from readings so no site sum can include it (inverter.go).
	inverters map[string]InverterReading
	// lowSoCCeilings is the last battery ceiling per driver logged as too low
	// to trust (battery_soc_ceiling.go).
	lowSoCCeilings map[string]float64

	processNoise     float64
	measurementNoise float64

	// Per-cycle metric buffer. Drivers push via EmitMetric, the control loop
	// drains via FlushSamples once per tick. Decouples the hot path from
	// the (potentially blocking) DB writer.
	pendingMu sync.Mutex
	pending   []MetricSample

	// Live cache of latest value per (driver, metric). Lets consumers
	// (e.g. the fuse-over-limit notification rule) read a metric without
	// waiting for the control loop to flush it to the TS DB.
	latestMu     sync.RWMutex
	latestMetric map[string]metricSnap

	// arrivals hear of each finished poll (see Arrived).
	arrivalsMu sync.Mutex
	arrivals   map[chan struct{}]struct{}

	// pollHours counts driver polls and their errors, all drivers together,
	// one slot per clock hour of the last day, since born. Guarded by mu.
	pollHours [24]pollHour
	born      time.Time
}

// pollHour is one clock hour's driver polls, all drivers together.
type pollHour struct {
	hour          int64 // Unix hours
	polls, errors uint64
}

type metricSnap struct {
	Value     float64
	Unit      string
	Register  string
	Title     string
	UpdatedAt time.Time
}

// NewStore creates an empty telemetry store with default Kalman params.
func NewStore() *Store {
	return &Store{
		readings:         make(map[string]*DerReading),
		filters:          make(map[string]*KalmanFilter1D),
		health:           make(map[string]*DriverHealth),
		inverters:        make(map[string]InverterReading),
		latestMetric:     make(map[string]metricSnap),
		born:             time.Now(),
		processNoise:     100, // W of expected change between samples
		measurementNoise: 50,  // W of sensor noise
	}
}

func key(driver string, t DerType) string {
	return driver + ":" + t.String()
}

// maxReadingW is far past any home's connection. A device fills a register it
// has no value for with the largest number the register holds. As float32 or
// int32 that is finite, so only its size tells it from a reading.
const maxReadingW = 100e6

// ValidateReading enforces the site-convention invariants before telemetry
// reaches smoothing, history buffering, control, or models.
func ValidateReading(t DerType, rawW float64, soc *float64) error {
	if !finite(rawW) {
		return fmt.Errorf("%s power is non-finite: %v", t, rawW)
	}
	if math.Abs(rawW) > maxReadingW {
		return fmt.Errorf("%s power %g W is not a reading", t, rawW)
	}
	if soc != nil && !finite(*soc) {
		return fmt.Errorf("%s soc is non-finite: %v", t, *soc)
	}
	if soc != nil && !units.ValidFraction(*soc) {
		return fmt.Errorf("%s soc must be a 0..1 fraction, got %.3f", t, *soc)
	}
	switch t {
	case DerPV:
		if rawW > 0 {
			return fmt.Errorf("pv power must be <= 0 in site convention, got %.3f W", rawW)
		}
	case DerEV:
		if rawW < 0 {
			return fmt.Errorf("ev power must be >= 0 in site convention, got %.3f W", rawW)
		}
	}
	return nil
}

func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// freshSoCObservation reports whether this emit contains a new SoC
// observation. Legacy drivers omit soc_fresh, so a non-nil SoC stays fresh by
// default. Vehicle drivers that replay a cached value set soc_fresh=false.
// Invalid explicit freshness data fails closed.
func freshSoCObservation(t DerType, soc *float64, data json.RawMessage) bool {
	if soc == nil {
		return false
	}
	if t != DerVehicle || len(data) == 0 {
		return true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return false
	}
	raw, ok := fields["soc_fresh"]
	if !ok {
		return true
	}
	var fresh bool
	if err := json.Unmarshal(raw, &fresh); err != nil {
		return false
	}
	return fresh
}

// BatterySoCMaxAge bounds how long a battery reading carries its last SoC
// forward while the driver keeps emitting power without a new SoC. Past it the
// SoC is nil, so the existing unknown-SoC paths engage: dispatch stops
// discharging the pack, and the planner, battery-boost lease and hold
// validation treat it as unavailable. At 0.5C a pack moves about 4% in this
// window. Battery drivers read SoC on every poll (seconds apart), so it still
// rides out many missed reads. Vehicles keep their own VehicleMaxAge check.
const BatterySoCMaxAge = 5 * time.Minute

// Update feeds a new reading. Applies Kalman smoothing and stores both raw
// and smoothed values.
func (s *Store) Update(driver string, t DerType, rawW float64, soc *float64, data json.RawMessage) {
	s.UpdateFromPoll(driver, t, rawW, soc, data, 0)
}

// UpdateFromPoll is Update for a reading from driver poll number poll, so
// readings from one poll can be told apart from an earlier poll's.
func (s *Store) UpdateFromPoll(driver string, t DerType, rawW float64, soc *float64, data json.RawMessage, poll uint64) {
	if err := ValidateReading(t, rawW, soc); err != nil {
		return
	}
	socFresh := freshSoCObservation(t, soc, data)
	k := key(driver, t)
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.filters[k]
	if !ok {
		f = NewKalman(s.processNoise, s.measurementNoise)
		s.filters[k] = f
	}
	smoothed := f.Update(rawW)
	now := time.Now()
	var socUpdatedAt time.Time
	if socFresh {
		socUpdatedAt = now
		if t == DerVehicle {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(data, &fields)
			if raw, present := fields["soc_observed_at_ms"]; present {
				var ms int64
				if json.Unmarshal(raw, &ms) != nil || ms <= 0 || ms > now.UnixMilli() {
					socFresh = false
				} else {
					socUpdatedAt = time.UnixMilli(ms)
					if previous := s.readings[k]; previous != nil && !socUpdatedAt.After(previous.SoCUpdatedAt) {
						socFresh = false
					}
				}
			}
		}
	}
	// Preserve last-known SoC when the new emit doesn't include one or marks a
	// non-nil value as a cached replay.
	// Some devices (e.g. Ferroamp ESO) publish SoC less frequently than
	// the power-flow telemetry; a missing field this tick doesn't mean
	// the battery has no SoC. Keep its original observation time so callers and
	// persisted metrics can still distinguish it from a fresh number.
	// A battery SoC older than BatterySoCMaxAge is not carried: it is unknown.
	if !socFresh {
		socUpdatedAt = time.Time{}
		prev, ok := s.readings[k]
		switch {
		case !ok || prev.SoC == nil:
			soc = nil
		case t == DerBattery && now.Sub(prev.SoCUpdatedAt) > BatterySoCMaxAge:
			soc = nil
		default:
			soc = prev.SoC
			socUpdatedAt = prev.SoCUpdatedAt
		}
	}
	var socCeiling, floorOn, floorOff *float64
	var socCeilingAt, floorOnAt, floorOffAt time.Time
	if t == DerBattery {
		socCeiling, socCeilingAt = s.socCeilingFor(driver, data, s.readings[k], now)
		floorOn, floorOff, floorOnAt, floorOffAt = socFloorsFor(data, s.readings[k], now)
	}
	s.readings[k] = &DerReading{
		Driver:            driver,
		DerType:           t,
		RawW:              rawW,
		SmoothedW:         smoothed,
		SoC:               soc,
		SoCUpdatedAt:      socUpdatedAt,
		SoCCeiling:        socCeiling,
		SoCCeilingAt:      socCeilingAt,
		SoCFloorOnGrid:    floorOn,
		SoCFloorOffGrid:   floorOff,
		SoCFloorOnGridAt:  floorOnAt,
		SoCFloorOffGridAt: floorOffAt,
		Data:              data,
		UpdatedAt:         now,
		Poll:              poll,
	}

	s.observeCommand(driver, t, rawW, data, now)
	s.recordControlObservation(driver, t, rawW, data, now)
	s.freezeStepWindows(now)

	// Auto-buffer the standard fields (raw, not smoothed — we store ground
	// truth and let consumers smooth as they like).
	tsMs := now.UnixMilli()
	s.pendingMu.Lock()
	s.pending = append(s.pending,
		MetricSample{Driver: driver, Metric: t.String() + "_w", TsMs: tsMs, Value: rawW},
	)
	if socFresh {
		s.pending = append(s.pending,
			MetricSample{Driver: driver, Metric: t.String() + "_soc", TsMs: socUpdatedAt.UnixMilli(), Value: *soc},
		)
	}
	s.pendingMu.Unlock()
}

// EmitMetric buffers an arbitrary scalar metric for the long-format TS DB.
// Use for diagnostic data drivers want to record beyond the standard
// pv/battery/meter shape (temperatures, voltages, frequencies, etc.).
// Drained by the control loop via FlushSamples.
// EmitMetric records a scalar metric. unit is an optional display unit
// (e.g. "°C", "Hz", "kW") carried into the live snapshot so the UI can group
// and label metrics; pass "" when unknown. register is an optional source
// address (e.g. a Modbus register id) carried into the live snapshot for the
// per-driver detail view; pass "" when not applicable. title is an optional
// human-readable label (e.g. the device's own point title) surfaced as the
// per-signal explanation in the detail view; pass "" when not available.
func (s *Store) EmitMetric(driver, name string, value float64, unit, register, title string) {
	if !finite(value) {
		return
	}
	now := time.Now()
	s.pendingMu.Lock()
	s.pending = append(s.pending, MetricSample{
		Driver: driver, Metric: name, TsMs: now.UnixMilli(), Value: value, Unit: unit,
	})
	s.pendingMu.Unlock()
	s.latestMu.Lock()
	s.latestMetric[driver+":"+name] = metricSnap{Value: value, UpdatedAt: now, Unit: unit, Register: register, Title: title}
	s.latestMu.Unlock()
}

// MetricSnapshot is a snapshot of one (driver, metric) latest value.
type MetricSnapshot struct {
	Name      string    `json:"name"`
	Value     float64   `json:"value"`
	Unit      string    `json:"unit,omitempty"`
	Register  string    `json:"register,omitempty"`
	Title     string    `json:"title,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// LatestMetricsByDriver returns the latest live cache entries for one
// driver, sorted by metric name. Used by /api/drivers/{name} to render
// the "what's it actually emitting right now" panel without spinning
// up a TS-DB query per metric.
func (s *Store) LatestMetricsByDriver(driver string) []MetricSnapshot {
	prefix := driver + ":"
	s.latestMu.RLock()
	defer s.latestMu.RUnlock()
	out := make([]MetricSnapshot, 0)
	for k, v := range s.latestMetric {
		if len(k) <= len(prefix) || k[:len(prefix)] != prefix {
			continue
		}
		out = append(out, MetricSnapshot{
			Name:      k[len(prefix):],
			Value:     v.Value,
			Unit:      v.Unit,
			Register:  v.Register,
			Title:     v.Title,
			UpdatedAt: v.UpdatedAt,
		})
	}
	return out
}

// LatestMetric returns the most recent value for a given (driver, metric).
// ok=false when nothing has been emitted yet. Used by consumers that need
// live values (e.g. fuse-over-limit rule reading meter_l1_a) without
// waiting for the control loop's flush to the TS DB.
func (s *Store) LatestMetric(driver, name string) (float64, time.Time, bool) {
	s.latestMu.RLock()
	defer s.latestMu.RUnlock()
	if snap, ok := s.latestMetric[driver+":"+name]; ok {
		return snap.Value, snap.UpdatedAt, true
	}
	return 0, time.Time{}, false
}

// FlushSamples returns + clears all buffered metric samples. The control
// loop calls this once per cycle and forwards to the persistent store.
func (s *Store) FlushSamples() []MetricSample {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	out := s.pending
	s.pending = nil
	return out
}

// Get returns the latest reading for a driver+type, or nil if absent.
func (s *Store) Get(driver string, t DerType) *DerReading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.readings[key(driver, t)]; ok {
		return r
	}
	return nil
}

// LiveMeterPower returns a driver's measured meter power, with when it was
// measured, only while that driver is live and its device reports no fault.
// A cached reading survives its driver going stale, offline or faulted, so
// callers that judge the site from the meter ask here instead of reading the
// cache directly.
func (s *Store) LiveMeterPower(driver string) (ControlObservation, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.health[driver]
	if !ok || !h.TelemetryLive() || h.DeviceFault {
		return ControlObservation{}, false
	}
	r := s.readings[key(driver, DerMeter)]
	if r == nil {
		return ControlObservation{}, false
	}
	return ControlPowerObservation(r.RawW, r.Data, r.UpdatedAt)
}

// LivePower returns one driver's measured power of a type, with when it was
// measured, only while that driver is live. A cached reading survives its
// driver going stale or offline. A DeviceFault does not hide it: a charger
// that cannot take a command still draws.
func (s *Store) LivePower(driver string, t DerType) (float64, time.Time, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.health[driver]
	if !ok || !h.TelemetryLive() {
		return 0, time.Time{}, false
	}
	r := s.readings[key(driver, t)]
	if r == nil {
		return 0, time.Time{}, false
	}
	return r.RawW, r.UpdatedAt, true
}

// ReadingsByType returns all readings of a given type (e.g. all batteries).
func (s *Store) ReadingsByType(t DerType) []*DerReading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*DerReading, 0)
	for _, r := range s.readings {
		if r.DerType == t {
			out = append(out, r)
		}
	}
	return out
}

// LiveBatteryReadings returns a copy of every battery reading whose driver's
// telemetry is still live (TelemetryLive), sorted by driver name. A driver the
// watchdog marked offline is left out, so a stale reading is not shown as the
// battery's current state. A device fault does not drop it: that flag means
// the device cannot take a command, not that its readings stopped.
func (s *Store) LiveBatteryReadings() []DerReading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DerReading, 0)
	for _, r := range s.readings {
		if r.DerType != DerBattery {
			continue
		}
		if h, ok := s.health[r.Driver]; !ok || !h.TelemetryLive() {
			continue
		}
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b DerReading) int { return strings.Compare(a.Driver, b.Driver) })
	return out
}

// SiteReadings returns a copy of every reading of one type and true while
// every driver behind them is live. One driver that is not live makes it
// return false: a sum without that driver is not the site's.
func (s *Store) SiteReadings(t DerType) ([]DerReading, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DerReading, 0)
	for _, r := range s.readings {
		if r.DerType != t {
			continue
		}
		if h, ok := s.health[r.Driver]; !ok || !h.TelemetryLive() {
			return nil, false
		}
		out = append(out, *r)
	}
	return out, true
}

// SumOnlineEVW returns the summed SmoothedW across every EV driver that
// is still reporting. Used by the status endpoint, the loadmodel sampler,
// the MPC divergence check, the app snapshot, and the control loop's
// grid bias — all of them need the same "what is the EV charger drawing
// right now (and it's trustworthy)" signal, derived the same way.
//
// Watchdog-offline drivers are skipped so a dangling 3.6 kW last-known
// reading can't sneak into load or grid accounting after the driver has
// actually stopped reporting. A DeviceFault does not skip: that flag
// means the charger cannot take a command, not that it stopped drawing.
//
// Sub-watt floor: when the Kalman residual decays toward zero (driver
// reports a real 0 W), the smoothed value asymptotes to denormals like
// 1e-77. Those leak through any `> 0` guard and corrupt downstream
// arithmetic — most acutely the BatteryCoversEV cap in control/dispatch.go,
// which on a non-zero EVChargingW flips a planned discharge target into
// a charge command and trips applyPlanSignFloor for the whole tick.
// Floor at 1 W: real EV chargers draw kW or zero; nothing in between
// matters here, and forcing exact 0 keeps every consumer's `> 0` guard
// honest.
func (s *Store) SumOnlineEVW() float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var sum float64
	for _, r := range s.readings {
		if r.DerType != DerEV {
			continue
		}
		h, ok := s.health[r.Driver]
		if !ok || !h.TelemetryLive() {
			continue
		}
		sum += r.SmoothedW
	}
	if math.Abs(sum) < 1.0 {
		return 0
	}
	return sum
}

// FreshBatterySoCOnline reports whether at least one battery has a charge
// level no older than BatterySoCMaxAge at now, from a driver that is online
// and not calibrating. These are the planner's own gates on its starting
// charge (mpc currentSoC and onlineFleetParams), so a caller can wait for
// the first battery reading the planner will accept.
func (s *Store) FreshBatterySoCOnline(now time.Time) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.readings {
		if r.DerType != DerBattery || r.SoC == nil || r.SoCUpdatedAt.IsZero() {
			continue
		}
		if h, ok := s.health[r.Driver]; !ok || !h.CanControl() {
			continue
		}
		if age := now.Sub(r.SoCUpdatedAt); age >= 0 && age <= BatterySoCMaxAge {
			return true
		}
	}
	return false
}

// BatteryNow is a battery FTW can control, as it reads now.
type BatteryNow struct {
	SoC, W float64
	// Ceiling is the highest level the battery's own device allows, 1 when
	// it reports none.
	Ceiling float64
	// TakesNoCharge is the driver reporting charge_capable false.
	TakesNoCharge bool
}

// ControllableBattery is the driver's battery when FTW can control it and its
// charge level is no older than BatterySoCMaxAge at now.
func (s *Store) ControllableBattery(driver string, now time.Time) (BatteryNow, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if h, ok := s.health[driver]; !ok || !h.CanControl() {
		return BatteryNow{}, false
	}
	for _, r := range s.readings {
		if r.Driver != driver || r.DerType != DerBattery || r.SoC == nil || r.SoCUpdatedAt.IsZero() {
			continue
		}
		if age := now.Sub(r.SoCUpdatedAt); age < 0 || age > BatterySoCMaxAge {
			return BatteryNow{}, false
		}
		b := BatteryNow{SoC: *r.SoC, W: r.SmoothedW, Ceiling: 1}
		if ceiling, ok := r.SoCCeilingNow(now); ok {
			b.Ceiling = min(1, ceiling)
		}
		var data struct {
			ChargeCapable *bool `json:"charge_capable"`
		}
		_ = json.Unmarshal(r.Data, &data) // not an object: nothing reported
		b.TakesNoCharge = data.ChargeCapable != nil && !*data.ChargeCapable
		return b, true
	}
	return BatteryNow{}, false
}

// CalibratingBatteries names the batteries that answer and calibrate
// themselves, sorted: a battery reading from a driver that is online and
// reports a calibration of its own. The planner leaves them out until they
// are done. One that has gone quiet is offline, not calibrating.
func (s *Store) CalibratingBatteries() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for _, r := range s.readings {
		if r.DerType != DerBattery {
			continue
		}
		if h, ok := s.health[r.Driver]; ok && h.IsOnline() && h.Calibrating {
			out = append(out, r.Driver)
		}
	}
	slices.Sort(out)
	return out
}

// EveryBatteryCalibrates reports whether there is a battery and every one
// answers and calibrates itself. One that is offline or under FTW's control
// keeps the planner from leaving storage out.
func (s *Store) EveryBatteryCalibrates() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	any := false
	for _, r := range s.readings {
		if r.DerType != DerBattery {
			continue
		}
		h, ok := s.health[r.Driver]
		if !ok || !h.IsOnline() || !h.Calibrating {
			return false
		}
		any = true
	}
	return any
}

// SumOnlineV2XW returns the summed SmoothedW across bidirectional V2X
// chargers that are still reporting. Positive values mean vehicle
// charging; negative values mean the vehicle is discharging into the
// site/grid. DeviceFault is not a skip, for the same reason as
// SumOnlineEVW: a charger that cannot take a command can still move
// power.
func (s *Store) SumOnlineV2XW() float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var sum float64
	for _, r := range s.readings {
		if r.DerType != DerV2X {
			continue
		}
		h, ok := s.health[r.Driver]
		if !ok || !h.TelemetryLive() {
			continue
		}
		sum += r.SmoothedW
	}
	if math.Abs(sum) < 1.0 {
		return 0
	}
	return sum
}

// OnlineLowerW returns the lower of a driver's raw and smoothed power of
// one type, while the driver is still reporting and its latest poll
// succeeded. A held reading after a failed poll returns false.
func (s *Store) OnlineLowerW(driver string, t DerType) (float64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, found := s.readings[key(driver, t)]
	h, known := s.health[driver]
	if !found || !known || !h.TelemetryLive() || h.LastReadFailed() {
		return 0, false
	}
	w := math.Min(r.RawW, r.SmoothedW)
	return w, !math.IsNaN(w) && !math.IsInf(w, 0)
}

// OnlinePowerObservation returns a driver's latest power of one type with
// the time it was measured, while the driver is still reporting. dated is
// true when the source gave that time; otherwise it is when the reading
// arrived, and a source that repeats an old value looks new. smoothedW is the
// smoothed power beside it.
func (s *Store) OnlinePowerObservation(driver string, t DerType) (p ControlObservation, smoothedW float64, dated, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, found := s.readings[key(driver, t)]
	h, known := s.health[driver]
	if !found || !known || !h.TelemetryLive() || math.IsNaN(r.SmoothedW) || math.IsInf(r.SmoothedW, 0) {
		return ControlObservation{}, 0, false, false
	}
	p, ok = ControlPowerObservation(r.RawW, r.Data, r.UpdatedAt)
	if !ok || math.IsNaN(p.PowerW) || math.IsInf(p.PowerW, 0) {
		return ControlObservation{}, 0, false, false
	}
	return p, r.SmoothedW, datedPower(r.Data), true
}

// OnlineLowerWByDriver returns the lower of raw and smoothed power of every
// driver of one type that is still reporting.
func (s *Store) OnlineLowerWByDriver(t DerType) map[string]float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]float64)
	for _, r := range s.readings {
		h, known := s.health[r.Driver]
		if w := math.Min(r.RawW, r.SmoothedW); r.DerType == t && known && h.TelemetryLive() && !math.IsNaN(w) && !math.IsInf(w, 0) {
			out[r.Driver] = w
		}
	}
	return out
}

// SumOnlineHigherW sums the higher of raw and smoothed power over the
// readings of these types whose drivers are still reporting.
func (s *Store) SumOnlineHigherW(types ...DerType) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var sum float64
	for _, r := range s.readings {
		if h, ok := s.health[r.Driver]; ok && h.TelemetryLive() && slices.Contains(types, r.DerType) {
			sum += math.Max(r.RawW, r.SmoothedW)
		}
	}
	return sum
}

// OnlineMeterW returns a site meter's latest power and when it arrived,
// while its driver is still reporting. A watchdog-offline meter returns
// false, so its last value never counts as a new reading.
func (s *Store) OnlineMeterW(driver string) (w float64, at time.Time, ok bool) {
	return s.OnlineRawW(driver, DerMeter)
}

// OnlineRawW returns a driver's latest raw power of one type and when it
// arrived, while the driver is still reporting. A watchdog-offline driver
// returns false.
func (s *Store) OnlineRawW(driver string, t DerType) (w float64, at time.Time, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, found := s.readings[key(driver, t)]
	if !found || math.IsNaN(r.RawW) || math.IsInf(r.RawW, 0) {
		return 0, time.Time{}, false
	}
	if h, known := s.health[driver]; !known || !h.TelemetryLive() {
		return 0, time.Time{}, false
	}
	return r.RawW, r.UpdatedAt, true
}

// OnlineMeterSample is OnlineMeterW with the reading's data, which holds
// the phase values.
func (s *Store) OnlineMeterSample(driver string) (w float64, data json.RawMessage, at time.Time, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, found := s.readings[key(driver, DerMeter)]
	if !found || math.IsNaN(r.RawW) || math.IsInf(r.RawW, 0) {
		return 0, nil, time.Time{}, false
	}
	if h, known := s.health[driver]; !known || !h.TelemetryLive() {
		return 0, nil, time.Time{}, false
	}
	return r.RawW, r.Data, r.UpdatedAt, true
}

// OnlineRawWByType returns the latest raw power of every driver of one type
// that is still reporting. A watchdog-offline driver is left out.
func (s *Store) OnlineRawWByType(t DerType) map[string]float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]float64)
	for _, r := range s.readings {
		if r.DerType != t || math.IsNaN(r.RawW) || math.IsInf(r.RawW, 0) {
			continue
		}
		if h, known := s.health[r.Driver]; known && h.TelemetryLive() {
			out[r.Driver] = r.RawW
		}
	}
	return out
}

// ReadingsByDriver returns all readings from one driver.
func (s *Store) ReadingsByDriver(driver string) []*DerReading {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*DerReading, 0)
	for _, r := range s.readings {
		if r.Driver == driver {
			out = append(out, r)
		}
	}
	return out
}

// IsStale reports whether the reading is older than timeout.
func (s *Store) IsStale(driver string, t DerType, timeout time.Duration) bool {
	r := s.Get(driver, t)
	if r == nil {
		return true
	}
	return time.Since(r.UpdatedAt) > timeout
}

// DriverHealth returns a snapshot of the health record for a driver
// (or nil if unknown). Mutations must go through Store methods or
// DriverHealthMut in single-threaded test setup.
func (s *Store) DriverHealth(name string) *DriverHealth {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.health[name]
	if h == nil {
		return nil
	}
	cp := *h
	return &cp
}

// DriverHealthMut returns the (mutable) health record, creating if missing.
// Holds no lock after return — callers must not share the pointer across
// goroutines. Runtime code should use the Store RecordDriver* helpers.
func (s *Store) DriverHealthMut(name string) *DriverHealth {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.driverHealthLocked(name)
}

func (s *Store) driverHealthLocked(name string) *DriverHealth {
	h, ok := s.health[name]
	if !ok {
		h = &DriverHealth{Name: name, StartedAt: time.Now()}
		s.health[name] = h
	}
	return h
}

func (s *Store) EnsureDriverHealth(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.driverHealthLocked(name)
}

func (s *Store) RecordDriverSuccess(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.driverHealthLocked(name).RecordSuccess()
}

func (s *Store) RecordDriverTick(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.driverHealthLocked(name).RecordTick()
}

func (s *Store) RecordDriverError(name, err string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.driverHealthLocked(name).RecordError(err)
}

// CountPoll counts one finished driver poll, failed or not. The driver
// registry's poll loop is the one caller: an OCPP charger's messages are not
// polls and are counted neither way.
func (s *Store) CountPoll(failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPollLocked(time.Now(), failed)
}

// countPollLocked counts one poll in its clock hour, reusing the slot of the
// same hour a day before.
func (s *Store) countPollLocked(now time.Time, failed bool) {
	hour := now.Unix() / 3600
	slot := &s.pollHours[hour%int64(len(s.pollHours))]
	if slot.hour != hour {
		*slot = pollHour{hour: hour}
	}
	slot.polls++
	if failed {
		slot.errors++
	}
}

// PollsLastDay is how many driver polls ran in the 24 clock hours up to now,
// all drivers together, how many of them failed, and how much of the day the
// count covers: the counts live in memory, so after a restart they cover
// only the time since. The anonymous fleet report coarsens the share into a
// bucket; no driver's name is counted.
func (s *Store) PollsLastDay(now time.Time) (polls, errors uint64, covered time.Duration) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	covered = min(24*time.Hour, max(0, now.Sub(s.born)))
	hour := now.Unix() / 3600
	for _, slot := range s.pollHours {
		if slot.hour > hour-int64(len(s.pollHours)) && slot.hour <= hour {
			polls += slot.polls
			errors += slot.errors
		}
	}
	return polls, errors, covered
}

// Remove drops all in-memory state for a driver: readings, Kalman
// filters, the health entry and the latest emit_metric snapshots. Called
// from the driver Registry when a driver is removed from config (or
// restarted — the next Update will repopulate) so the API status + UI stop
// rendering the stale card. A replacement under the same name that no
// longer emits a metric (e.g. site-meter phase currents) must not inherit
// the old, ageing snapshot, which would read as stale and block dispatch.
// A battery's outstanding order bound survives until raw power confirms its
// replacement. Historical TS-DB samples stay queryable.
func (s *Store) Remove(driver string) {
	s.remove(driver, false)
}

// RemoveForReplacement drops the old driver's readings and health counters
// but keeps a known calibration until the replacement reports its state.
func (s *Store) RemoveForReplacement(driver string) {
	s.remove(driver, true)
}

func (s *Store) remove(driver string, replacing bool) {
	s.mu.Lock()
	for _, t := range allDerTypes {
		k := key(driver, t)
		delete(s.readings, k)
		delete(s.filters, k)
	}
	if old := s.health[driver]; replacing && old != nil && old.Calibrating {
		s.health[driver] = &DriverHealth{
			Name: driver, StartedAt: time.Now(), Status: StatusOffline, Calibrating: true,
		}
	} else {
		delete(s.health, driver)
	}
	delete(s.inverters, driver)
	delete(s.lowSoCCeilings, driver)
	for _, kind := range allDerTypes {
		delete(s.controlObservations, key(driver, kind))
	}
	for k, c := range s.commands {
		c.Baseline, c.StepAfter = nil, nil
		s.commands[k] = c
	}
	s.clearCommandEvidenceLocked(driver, time.Now())
	s.mu.Unlock()

	prefix := driver + ":"
	s.latestMu.Lock()
	for k := range s.latestMetric {
		if strings.HasPrefix(k, prefix) {
			delete(s.latestMetric, k)
		}
	}
	s.latestMu.Unlock()
}

// AllHealth returns a snapshot of all driver health entries.
func (s *Store) AllHealth() map[string]DriverHealth {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]DriverHealth, len(s.health))
	for name, h := range s.health {
		out[name] = *h
	}
	return out
}

// WatchdogScan checks each known driver's LastSuccess timestamp, or its
// StartedAt before the first success, against timeout and toggles Status
// accordingly. Returns the list of drivers whose
// status just changed (name → new online state). Call this once per control
// cycle so the control loop can react (e.g. exclude offline drivers from
// dispatch and ask them to revert to autonomous mode).
func (s *Store) WatchdogScan(timeout time.Duration) []WatchdogTransition {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var out []WatchdogTransition
	for name, h := range s.health {
		eff := timeout
		if h.WatchdogTimeoutOverride > 0 {
			eff = h.WatchdogTimeoutOverride
		}
		since := h.StartedAt
		if h.LastSuccess != nil {
			since = *h.LastSuccess
		}
		stale := since.IsZero() || now.Sub(since) > eff
		wasOnline := h.Status != StatusOffline
		if stale && wasOnline {
			h.SetOffline()
			out = append(out, WatchdogTransition{Name: name, Online: false})
		} else if !stale && !wasOnline {
			h.Status = StatusOk
			h.ConsecutiveErrors = 0
			out = append(out, WatchdogTransition{Name: name, Online: true})
		}
	}
	return out
}

// SetDriverWatchdogTimeout installs a per-driver watchdog override.
// Zero clears it (revert to the site-wide default). Lazily creates a
// DriverHealth entry — drivers can call this from driver_init before
// any telemetry has flowed.
func (s *Store) SetDriverWatchdogTimeout(name string, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.health[name]
	if !ok {
		h = &DriverHealth{Name: name, StartedAt: time.Now()}
		s.health[name] = h
	}
	h.WatchdogTimeoutOverride = d
}

// SetDriverDeviceFault flags (or clears) a device-level fault for the driver,
// creating the health record if needed. Wired to host.set_device_fault.
func (s *Store) SetDriverDeviceFault(name string, faulted bool, reason string) {
	s.mu.Lock()
	h, ok := s.health[name]
	if !ok {
		h = &DriverHealth{Name: name, StartedAt: time.Now()}
		s.health[name] = h
	}
	before := h.DeviceFault
	h.SetDeviceFault(faulted, reason)
	changed := h.DeviceFault != before
	s.mu.Unlock()
	// Log only the transition (the driver re-asserts the fault every poll) so
	// the entry/exit surfaces in /api/logs as an operator alert without spam.
	if changed {
		if faulted {
			slog.Warn("driver device fault — excluding from dispatch + plan until it recovers", "driver", name, "reason", reason)
		} else {
			slog.Info("driver device fault cleared — back in control", "driver", name)
		}
	}
}

// SetDriverCalibrating records a device-managed calibration. Measurements
// remain live while the dispatcher and planner wait for control to resume.
// The watchdog still marks a silent driver offline. Only a driver report
// can end calibration; elapsed time alone is not permission to send commands.
func (s *Store) SetDriverCalibrating(name string, calibrating bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.health[name]
	if !ok {
		h = &DriverHealth{Name: name, StartedAt: time.Now()}
		s.health[name] = h
	}
	h.Calibrating = calibrating
}

// SetDriverCommandFault records that core could not get its commands into
// this device (or that it can again). Unlike SetDriverDeviceFault this does
// NOT create a health record: only a driver that has been running can have
// refused a command, and a removed driver must not be resurrected as a card
// in the UI by a late verdict about it. Removing a driver therefore clears
// this fault along with the rest of its health.
func (s *Store) SetDriverCommandFault(name string, faulted bool, reason string) {
	s.mu.Lock()
	h, ok := s.health[name]
	if !ok {
		s.mu.Unlock()
		return
	}
	before := h.DeviceFault
	h.SetCommandFault(faulted, reason)
	changed := h.DeviceFault != before
	s.mu.Unlock()
	if changed {
		if faulted {
			slog.Warn("driver refused control — excluding from dispatch + plan until it accepts a command again",
				"driver", name, "reason", reason)
		} else {
			slog.Info("driver command fault cleared — back in control", "driver", name)
		}
	}
}

// WatchdogTransition describes a driver whose online state just flipped.
type WatchdogTransition struct {
	Name   string
	Online bool
}
