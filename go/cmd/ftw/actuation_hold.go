package main

// actuationHold is the one question every device-write path in Core asks
// before it sends: may this box actuate now, and if not, may this one write
// still pass? The driver registry, the EV and OCPP senders, the tick
// supervisor, the watchdog, fault and stale defaults all read it, so a new
// reason to hold is added here once and reaches every path
// (TestEveryMainSendPathAsksTheHold lists them).
//
// Two reasons hold. Off-grid keeps its allow-list inside: the 0 W charger
// hold and a charge the operator forced on one charger
// (drivers.Registry.OffGridAllows). A standby that holds (standby_guard.go)
// admits nothing at all: no default, no stand-down, no phase cycle.
type actuationHold struct {
	offGrid       *offGridGuard
	offGridAllows func(name string, payload []byte) bool
	standby       *standbyGuard
}

func newActuationHold(offGrid *offGridGuard, offGridAllows func(name string, payload []byte) bool) *actuationHold {
	return &actuationHold{offGrid: offGrid, offGridAllows: offGridAllows}
}

// Held reports whether any hold refuses device writes. Defaults and phase
// cycles never pass a hold.
func (h *actuationHold) Held() bool {
	return h != nil && (h.standby.Held() || h.offGrid.Held())
}

// StandbyHeld reports whether this box is a standby that holds. It ticks no
// charger, not even to stand one down.
func (h *actuationHold) StandbyHeld() bool {
	return h != nil && h.standby.Held()
}

// Allows reports whether one command may be sent now.
func (h *actuationHold) Allows(name string, payload []byte) bool {
	return !h.Held() || h.HeldAllows(name, payload)
}

// HeldAllows reports whether one command passes while the hold is set. It is
// the registry's HeldAllows hook.
func (h *actuationHold) HeldAllows(name string, payload []byte) bool {
	if h == nil || h.standby.Held() || !h.offGrid.Held() {
		return false
	}
	return h.offGridAllows != nil && h.offGridAllows(name, payload)
}

// Gate closes an open dispatch decision with the hold's reason. A reason that
// already closed it keeps its own name.
func (h *actuationHold) Gate(d siteDispatchDecision) siteDispatchDecision {
	if h == nil {
		return d
	}
	if h.standby.Held() && d.Allowed() {
		d.Reason = siteDispatchStandby
	}
	return d.offGrid(h.offGrid.Held())
}
