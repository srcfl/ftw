package sitelogic

import "time"

// Reasons for a closed dispatch gate. GateReady (empty) lets dispatch
// emit commands; any other reason allows only stand-down and default
// commands.
const (
	GateReady              = ""
	GateMeterStale         = "site_meter_stale"
	GatePhaseCurrentsStale = "site_phase_currents_stale"
	// GateOffGrid closes dispatch while the off-grid latch is held. The
	// inverter's own backup logic keeps the house up. FTW sends it nothing,
	// not even a default on the way in, and holds the chargers at 0 W.
	GateOffGrid = "off_grid"
)

// GateDecision is the single pre-dispatch freshness verdict shared by
// loadpoint and storage dispatch. An empty Reason means commands may be
// emitted; otherwise only explicit standdown/default commands are allowed.
type GateDecision struct {
	Reason string
}

// Allowed reports whether dispatch may emit commands.
func (d GateDecision) Allowed() bool { return d.Reason == GateReady }

// OffGrid closes an open gate while the off-grid latch is held. A meter or
// setup reason that already holds it shut keeps its own name. held is the
// latch, not a debounced grid state: a fresh off-grid report closes it at
// once, and unknown after a reload keeps it shut.
func (d GateDecision) OffGrid(held bool) GateDecision {
	if held && d.Allowed() {
		d.Reason = GateOffGrid
	}
	return d
}

// OwesDefaults reports whether a closed gate hands the drivers back to
// their autonomous default once (DefaultTracker). Off grid it does not: the
// latch refuses every write, the entry default included, and the house is
// left to the inverter's own backup logic. A stale meter while held waits
// too; if it is still stale when the grid is back, the defaults go then.
func (d GateDecision) OwesDefaults(held bool) bool {
	return !d.Allowed() && !held
}

// FrozenMeter closes the gate when the site meter repeats one reading
// while FTW's orders moved (MeterFreeze). Such a meter answers every poll,
// so its update time alone looks fresh.
func (d GateDecision) FrozenMeter(frozen bool) GateDecision {
	if frozen && d.Allowed() {
		d.Reason = GateMeterStale
	}
	return d
}

// Metric is one named reading and when it arrived, such as a phase
// current.
type Metric struct {
	Name      string
	Value     float64
	UpdatedAt time.Time
}

// GateInput is what EvaluateGate needs to know about the site meter.
type GateInput struct {
	// Meter names the site meter. Without one the gate stays open.
	Meter string
	// MeterSeen is false when the meter has no reading at all.
	MeterSeen      bool
	MeterUpdatedAt time.Time
	// FuseAmps and Phases describe the main fuse. Without a fuse (0 A)
	// phase currents are not required.
	FuseAmps float64
	Phases   int
	// PhaseMetrics are the meter's latest metrics; the gate reads
	// meter_l1_a, meter_l2_a and meter_l3_a among them.
	PhaseMetrics []Metric
	// Timeout is the watchdog window both the meter and its phase currents
	// must stay within.
	Timeout time.Duration
	Now     time.Time
}

// EvaluateGate rejects physical dispatch when the site meter itself is
// stale. Per-phase currents are optional until the meter has emitted at
// least one of them; once available, every configured phase becomes a
// required fuse-safety input and must remain fresh.
func EvaluateGate(in GateInput) GateDecision {
	if in.Meter == "" {
		return GateDecision{}
	}
	if !in.MeterSeen || in.Now.Sub(in.MeterUpdatedAt) > in.Timeout {
		return GateDecision{Reason: GateMeterStale}
	}
	if in.FuseAmps <= 0 {
		return GateDecision{}
	}
	_, available, fresh := PhaseCurrents(in.PhaseMetrics, in.Phases, in.Timeout, in.Now)
	if available && !fresh {
		return GateDecision{Reason: GatePhaseCurrentsStale}
	}
	return GateDecision{}
}

// PhaseCurrents returns the configured phases in L1/L2/L3 order from a
// meter's metrics. available is false when the meter has never exposed
// phase-current telemetry, preserving the documented optional-per-phase
// behaviour. If any phase has appeared, fresh is true only when all
// configured phases exist and are within timeout of now.
func PhaseCurrents(metrics []Metric, phaseCount int, timeout time.Duration, now time.Time) (amps [3]float64, available, fresh bool) {
	if phaseCount <= 0 {
		phaseCount = 3
	}
	if phaseCount > len(amps) {
		phaseCount = len(amps)
	}

	byName := make(map[string]Metric, len(metrics))
	for _, metric := range metrics {
		byName[metric.Name] = metric
	}
	phaseMetricNames := [...]string{"meter_l1_a", "meter_l2_a", "meter_l3_a"}
	fresh = true
	for i := 0; i < phaseCount; i++ {
		metric, ok := byName[phaseMetricNames[i]]
		if !ok {
			fresh = false
			continue
		}
		available = true
		amps[i] = metric.Value
		if now.Sub(metric.UpdatedAt) > timeout {
			fresh = false
		}
	}
	if !available {
		return amps, false, false
	}
	return amps, true, fresh
}

// DefaultTracker emits one default-mode request per driver on entry to a
// closed gate. Drivers added while the gate stays closed are defaulted once
// when first seen. Recovery clears the latch so a later closed spell is
// protected again, without a command every control tick.
type DefaultTracker struct {
	blocked   bool
	siteMeter string
	defaulted map[string]struct{}
}

// Update takes whether the gate owes defaults now, the site meter and the
// registered drivers. It returns the drivers to default this tick, whether
// a closed spell started, and whether one just ended.
func (t *DefaultTracker) Update(blocked bool, siteMeter string, names []string) (pending []string, entered, recovered bool) {
	if !blocked {
		recovered = t.blocked
		t.blocked = false
		t.siteMeter = siteMeter
		t.defaulted = nil
		return nil, false, recovered
	}

	if !t.blocked || t.siteMeter != siteMeter {
		entered = true
		t.defaulted = make(map[string]struct{}, len(names))
	}
	t.blocked = true
	t.siteMeter = siteMeter
	if t.defaulted == nil {
		t.defaulted = make(map[string]struct{}, len(names))
	}
	for _, name := range names {
		if _, ok := t.defaulted[name]; ok {
			continue
		}
		t.defaulted[name] = struct{}{}
		pending = append(pending, name)
	}
	return pending, entered, false
}
