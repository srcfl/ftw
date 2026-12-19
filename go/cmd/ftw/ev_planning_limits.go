package main

import (
	"sync"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/ocpp"
)

// planningLimitsForLoadpoint is the power range and the steps the planner
// gets for a loadpoint's session. phasesFixed names the chargers that cannot
// switch phases; the plan counts the phases they are wired on.
func planningLimitsForLoadpoint(st loadpoint.State, cfgMu *sync.RWMutex, cfg *config.Config, phasesFixed func(driver string) bool) (minW, maxW float64, steps []float64) {
	lp := loadpoint.Config{MinChargeW: st.MinChargeW, MaxChargeW: st.MaxChargeW, AllowedStepsW: st.AllowedStepsW}
	cfgMu.RLock()
	for _, configured := range cfg.Loadpoints {
		if configured.ID == st.ID {
			lp.PhaseMode = configured.PhaseMode
			break
		}
	}
	site := loadpoint.SiteFuse{MaxAmps: cfg.Fuse.MaxAmps, Voltage: cfg.Fuse.Voltage, PhaseCnt: cfg.Fuse.Phases}
	cfgMu.RUnlock()
	if phasesFixed != nil && phasesFixed(st.DriverName) {
		lp = loadpoint.FixPhases(lp, site)
	}
	return loadpoint.PlanningLimits(st, lp, site)
}

// ocppPhasesFixed names the adopted OCPP chargers that cannot switch from
// three phases to one (ocpp.Handler.SwitchesPhases). Lua drivers are never
// named: they turn the phase order into their charger's own commands.
func ocppPhasesFixed(srv *ocpp.Server) func(driver string) bool {
	return func(name string) bool {
		return srv != nil && srv.Handler().IsApproved(name) && !srv.Handler().SwitchesPhases(name)
	}
}
