package main

import (
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/sitelogic"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The gate's reasons and verdict are sitelogic's, shared with the Homey
// core; these names keep cmd/ftw's call sites.
const (
	siteDispatchReady              = sitelogic.GateReady
	siteDispatchMeterStale         = sitelogic.GateMeterStale
	siteDispatchPhaseCurrentsStale = sitelogic.GatePhaseCurrentsStale
	// siteDispatchOffGrid closes dispatch while the off-grid latch is held
	// (offgrid_guard.go). The inverter's own backup logic keeps the house
	// up. FTW sends it nothing, not even a default on the way in, and holds
	// the chargers at 0 W; see sitelogic.GateDecision.OffGrid.
	siteDispatchOffGrid = sitelogic.GateOffGrid
)

// siteDispatchDecision is the single pre-dispatch freshness verdict shared
// by loadpoint and storage dispatch. An empty Reason means commands may be
// emitted; otherwise only explicit standdown/default commands are allowed.
type siteDispatchDecision = sitelogic.GateDecision

// evaluateSiteDispatchFreshnessAt rejects physical dispatch when the site
// meter itself is stale, or its phase currents are once it has sent them
// (control.SiteMeterFreshness).
func evaluateSiteDispatchFreshnessAt(
	tel *telemetry.Store,
	siteMeter string,
	fuseAmps float64,
	phaseCount int,
	timeout time.Duration,
	now time.Time,
) siteDispatchDecision {
	return control.SiteMeterFreshness(tel, siteMeter, fuseAmps, phaseCount, timeout, now)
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
	return ctrl.SiteMeterGate(tel, meter, fuseAmps, phases, timeout, now)
}

// staleSiteDefaultTracker emits one DefaultMode request per registered driver
// on entry to a stale state (sitelogic.DefaultTracker).
type staleSiteDefaultTracker = sitelogic.DefaultTracker
