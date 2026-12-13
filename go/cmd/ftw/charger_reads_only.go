package main

import "github.com/srcfl/ftw/go/internal/loadpoint"

// chargerReadsOnly reports a charger whose running driver Core may never
// command: the driver declares read_only, or the owner set Observe only.
// The registry refuses every command to it. A driver that is not running
// does not count, since CanControl alone cannot tell the two apart.
func chargerReadsOnly(reg interface {
	DeclaresReadOnly(string) (bool, bool)
	CanControl(string) bool
}) func(string) bool {
	return func(name string) bool {
		if reg == nil || name == "" {
			return false
		}
		if _, loaded := reg.DeclaresReadOnly(name); !loaded {
			return false
		}
		return !reg.CanControl(name)
	}
}

// loadpointDispatchGate is the loadpoint controller's per-charger gate: an
// approved OCPP charger that is online, or a driver Core may command whose
// health is online. A charger Core only reads keeps its observations and
// goals but gets no command and no wake work. The registry refuses every
// command to it, so each tick only logged the refusal: 73 639 times in one
// week at one site.
func loadpointDispatchGate(ocppApproved, readsOnly, healthOnline func(string) bool) func(string) bool {
	return func(name string) bool {
		if ocppApproved != nil && ocppApproved(name) {
			return true
		}
		if readsOnly != nil && readsOnly(name) {
			return false
		}
		return healthOnline != nil && healthOnline(name)
	}
}

// evSurplusReservesW is the solar dispatch leaves for solar-only cars, and
// the curtail headroom. Core cannot start or raise a car on a charger it
// only reads, so that car reserves just what it draws now: no start floor,
// no ramp headroom, no curtail headroom. The reserve still covers its
// draw, so the battery never feeds a solar-only car, and that draw does
// not eat the reserve of a charger Core controls. On 7 Dec 2026 a car at
// 0 W on a Tesla Wall Connector held its 3.45 kW start floor back from the
// home battery, and the site exported it.
func evSurplusReservesW(states []loadpoint.State, readsOnly func(string) bool, wakeKickActiveIDs map[string]bool) (reserveW, curtailW float64) {
	var commandable, observed []loadpoint.State
	for _, st := range states {
		if readsOnly != nil && readsOnly(st.DriverName) {
			observed = append(observed, st)
			continue
		}
		commandable = append(commandable, st)
	}
	reserveW = loadpoint.SurplusReserveW(commandable, wakeKickActiveIDs) + loadpoint.SurplusChargingW(observed)
	curtailW = loadpoint.SurplusPotentialW(commandable)
	return reserveW, curtailW
}

// commandableLoadpoints leaves out the loadpoints whose charger Core only
// reads. Core cannot start or steer the car there, so the plan and the
// deadline reserve do not schedule it.
func commandableLoadpoints(states []loadpoint.State, readsOnly func(string) bool) []loadpoint.State {
	if readsOnly == nil {
		return states
	}
	out := make([]loadpoint.State, 0, len(states))
	for _, st := range states {
		if readsOnly(st.DriverName) {
			continue
		}
		out = append(out, st)
	}
	return out
}
