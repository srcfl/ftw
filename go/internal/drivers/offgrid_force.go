package drivers

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
)

// ErrOffGridForceUnheld is returned when a charge is forced while the site is
// not off the grid. There is nothing to force then; the ordinary path runs.
var ErrOffGridForceUnheld = errors.New("off-grid force: the site is not off the grid")

// A forced off-grid charge is the operator's one-off exception to the 0 W
// charger hold: one charger or V2X driver may take ordinary charge commands
// while the latch is held. Core does not know the inverter's island-mode
// output limit, so the operator who passes force_off_grid accepts that risk.
// The force lives in memory only: a restart, the grid's return or the end of
// that session clears it, and the next outage starts at 0 W again.

// offGridForcedFields are the keys a forced ev_set_current may carry. Every
// phase key (phase_mode, phase_split_w, min_phase_hold_s) is absent on
// purpose: a phase change is never part of a forced charge.
var offGridForcedFields = map[string]bool{
	"action":             true,
	"power_w":            true,
	"voltage":            true,
	"max_amps_per_phase": true,
	"site_phases":        true,
	"cap_amps_per_phase": true,
	"expected_w":         true,
}

// IsOffGridForcedCharge admits the ordinary charge commands a forced charger
// may take: a bare ev_start or ev_resume, an ev_set_current of zero or more
// watts without any phase field, and a V2X charge (v2x_set_power of zero or
// more watts, nothing else). Discharge, curtailment, battery setpoints and
// phase changes are not charges.
func IsOffGridForcedCharge(payload []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil {
		return false
	}
	var action string
	if json.Unmarshal(fields["action"], &action) != nil {
		return false
	}
	power := func() bool {
		var w *float64
		return json.Unmarshal(fields["power_w"], &w) == nil && w != nil && !math.IsNaN(*w) && !math.IsInf(*w, 0) && *w >= 0
	}
	switch action {
	case "ev_start", "ev_resume":
		return len(fields) == 1
	case "ev_set_current":
		for key := range fields {
			if !offGridForcedFields[key] {
				return false
			}
		}
		return power()
	case "v2x_set_power":
		return len(fields) == 2 && power()
	}
	return false
}

// OffGridAllows reports whether a command to name may pass the off-grid
// latch: the 0 W charger hold for any charger, and a charge for the one the
// operator forced. It says nothing about other gates.
func (r *Registry) OffGridAllows(name string, payload []byte) bool {
	if IsEVStanddown(payload) {
		return true
	}
	return r.OffGridForced(name) && IsOffGridForcedCharge(payload)
}

// ForceOffGrid lets one charger or V2X driver charge while the site is off
// the grid. It fails when the latch is not held.
func (r *Registry) ForceOffGrid(name string) error {
	if !r.actuationHeld() {
		return ErrOffGridForceUnheld
	}
	r.offGridMu.Lock()
	defer r.offGridMu.Unlock()
	if r.offGridForced == nil {
		r.offGridForced = map[string]struct{}{}
	}
	r.offGridForced[name] = struct{}{}
	return nil
}

// EndOffGridForce returns name to the 0 W hold: its session ended, or the
// operator paused it.
func (r *Registry) EndOffGridForce(name string) {
	if r == nil {
		return
	}
	r.offGridMu.Lock()
	delete(r.offGridForced, name)
	r.offGridMu.Unlock()
}

// EndOffGridForces clears every force. Main calls it each tick the latch is
// not held, so a force never outlives the outage it was given in.
func (r *Registry) EndOffGridForces() {
	if r == nil {
		return
	}
	r.offGridMu.Lock()
	r.offGridForced = nil
	r.offGridMu.Unlock()
}

// OffGridForced reports whether name holds a force under a held latch. A
// force left over from an outage that has ended counts for nothing.
func (r *Registry) OffGridForced(name string) bool {
	if r == nil || !r.actuationHeld() {
		return false
	}
	r.offGridMu.Lock()
	defer r.offGridMu.Unlock()
	_, ok := r.offGridForced[name]
	return ok
}

// OffGridForcedDrivers lists the forced chargers and V2X drivers, sorted;
// empty while the latch is not held.
func (r *Registry) OffGridForcedDrivers() []string {
	if r == nil || !r.actuationHeld() {
		return nil
	}
	r.offGridMu.Lock()
	defer r.offGridMu.Unlock()
	out := make([]string, 0, len(r.offGridForced))
	for name := range r.offGridForced {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}
