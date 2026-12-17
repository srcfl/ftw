package main

import (
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

const (
	siteDispatchReady              = ""
	siteDispatchMeterStale         = "site_meter_stale"
	siteDispatchPhaseCurrentsStale = "site_phase_currents_stale"
	// siteDispatchOffGrid closes dispatch while the off-grid latch is held
	// (offgrid_guard.go). The inverter's own backup logic keeps the house
	// up. FTW sends it nothing, not even a default on the way in, and holds
	// the chargers at 0 W; see offGrid.
	siteDispatchOffGrid = "off_grid"
)

// siteDispatchDecision is the single pre-dispatch freshness verdict shared
// by loadpoint and storage dispatch. An empty Reason means commands may be
// emitted; otherwise only explicit standdown/default commands are allowed.
type siteDispatchDecision struct {
	Reason string
}

func (d siteDispatchDecision) Allowed() bool { return d.Reason == siteDispatchReady }

// offGrid closes an open gate while the off-grid latch is held. A meter or
// setup reason that already holds it shut keeps its own name. held is the
// latch, not gridstate's debounced state: a fresh off-grid report closes it
// at once, and unknown after a reload keeps it shut.
func (d siteDispatchDecision) offGrid(held bool) siteDispatchDecision {
	if held && d.Allowed() {
		d.Reason = siteDispatchOffGrid
	}
	return d
}

// owesDefaults reports whether a closed gate hands the drivers back to their
// autonomous default once (staleSiteDefaultTracker). Off grid it does not:
// the latch refuses every write, the entry default included, and the house
// is left to the inverter's own backup logic. A stale meter while held waits
// too; if it is still stale when the grid is back, the defaults go then.
func (d siteDispatchDecision) owesDefaults(held bool) bool {
	return !d.Allowed() && !held
}

// frozenMeter closes the gate when the site meter repeats one reading while
// FTW's orders moved (control.State.ObserveSiteMeterFreeze). Such a meter
// answers every poll, so its UpdatedAt alone looks fresh.
func (d siteDispatchDecision) frozenMeter(frozen bool) siteDispatchDecision {
	if frozen && d.Allowed() {
		d.Reason = siteDispatchMeterStale
	}
	return d
}

// evaluateSiteDispatchFreshnessAt rejects physical dispatch when the site
// meter itself is stale. Per-phase currents are optional until the configured
// meter has emitted at least one of them; once available, every configured
// phase becomes a required fuse-safety input and must remain fresh.
func evaluateSiteDispatchFreshnessAt(
	tel *telemetry.Store,
	siteMeter string,
	fuseAmps float64,
	phaseCount int,
	timeout time.Duration,
	now time.Time,
) siteDispatchDecision {
	if tel == nil || siteMeter == "" {
		return siteDispatchDecision{}
	}
	meter := tel.Get(siteMeter, telemetry.DerMeter)
	if meter == nil || now.Sub(meter.UpdatedAt) > timeout {
		return siteDispatchDecision{Reason: siteDispatchMeterStale}
	}
	if fuseAmps <= 0 {
		return siteDispatchDecision{}
	}
	_, available, fresh := sitePhaseCurrentsAt(tel, siteMeter, phaseCount, timeout, now)
	if available && !fresh {
		return siteDispatchDecision{Reason: siteDispatchPhaseCurrentsStale}
	}
	return siteDispatchDecision{}
}

// siteDispatchNow evaluates the tick's pre-dispatch gate on demand, with the
// tick's inputs and watchdog timeout, for operator setpoints that reach
// hardware outside the tick.
func siteDispatchNow(
	tel *telemetry.Store,
	cfg *config.Config,
	cfgMu *sync.RWMutex,
	ctrl *control.State,
	ctrlMu *sync.Mutex,
	now time.Time,
) siteDispatchDecision {
	cfgMu.RLock()
	timeout := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
	cfgMu.RUnlock()
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctrlMu.Lock()
	defer ctrlMu.Unlock()
	return siteDispatchGateLocked(tel, ctrl, timeout, now)
}

// siteMeterWatchdog is the site meter's driver and how old its reading may
// be, read under cfgMu.
func siteMeterWatchdog(cfgMu *sync.RWMutex, cfg *config.Config) (string, time.Duration) {
	cfgMu.RLock()
	meter := cfg.SiteMeterDriver()
	watchdog := time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
	cfgMu.RUnlock()
	if watchdog <= 0 {
		watchdog = 60 * time.Second
	}
	return meter, watchdog
}

// siteDispatchGateLocked is the pre-dispatch verdict the tick and
// siteDispatchNow share: the site meter's age and phase currents, and
// whether it repeats one reading while FTW's devices move. Call it with
// ctrlMu held.
func siteDispatchGateLocked(
	tel *telemetry.Store,
	ctrl *control.State,
	timeout time.Duration,
	now time.Time,
) siteDispatchDecision {
	return siteMeterGateLocked(tel, ctrl, ctrl.SiteMeterDriver, ctrl.SiteFuseAmps, ctrl.SiteFusePhases, timeout, now)
}

// siteMeterGateLocked is siteDispatchGateLocked for a given meter and fuse.
// Setup uses it to judge a candidate's fuse before it enables control. Only
// the running site meter can be frozen. Call it with ctrlMu held.
func siteMeterGateLocked(
	tel *telemetry.Store,
	ctrl *control.State,
	meter string,
	fuseAmps float64,
	phases int,
	timeout time.Duration,
	now time.Time,
) siteDispatchDecision {
	ctrl.ObserveSiteMeterFreeze(tel, now)
	frozen := meter == ctrl.SiteMeterDriver && ctrl.SiteMeterFrozen()
	return evaluateSiteDispatchFreshnessAt(tel, meter, fuseAmps, phases, timeout, now).frozenMeter(frozen)
}

// sitePhaseCurrentsAt returns the configured phases in L1/L2/L3 order.
// available is false when this meter has never exposed phase-current
// telemetry, preserving the documented optional-per-phase behavior. If any
// phase has appeared, fresh is true only when all configured phases exist and
// are within the same watchdog window as the aggregate meter.
func sitePhaseCurrentsAt(
	tel *telemetry.Store,
	siteMeter string,
	phaseCount int,
	timeout time.Duration,
	now time.Time,
) (amps [3]float64, available, fresh bool) {
	if tel == nil || siteMeter == "" {
		return amps, false, false
	}
	return phaseCurrentsFromSnapshots(
		tel.LatestMetricsByDriver(siteMeter), phaseCount, timeout, now,
	)
}

func phaseCurrentsFromSnapshots(
	metrics []telemetry.MetricSnapshot,
	phaseCount int,
	timeout time.Duration,
	now time.Time,
) (amps [3]float64, available, fresh bool) {
	if phaseCount <= 0 {
		phaseCount = 3
	}
	if phaseCount > len(amps) {
		phaseCount = len(amps)
	}

	byName := make(map[string]telemetry.MetricSnapshot, len(metrics))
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

// staleSiteDefaultTracker emits one DefaultMode request per registered driver
// on entry to a stale state. Drivers added while the gate remains closed are
// defaulted once when first observed. Recovery clears the latch so a future
// stale transition is protected again without command spam every control tick.
type staleSiteDefaultTracker struct {
	blocked   bool
	siteMeter string
	defaulted map[string]struct{}
}

func (t *staleSiteDefaultTracker) update(blocked bool, siteMeter string, names []string) (pending []string, entered, recovered bool) {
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
