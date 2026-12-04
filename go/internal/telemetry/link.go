package telemetry

import "time"

// LinkGrace is how long a connection a driver depends on may be down before
// the owner sees it. The MQTT client retries a refused or lost broker every
// few seconds, so a broker restart passes without a mark. A fixed time, not
// the watchdog timeout: that one measures readings, which a driver with a
// second protocol keeps delivering, and a slow cloud driver may stretch it.
const LinkGrace = 30 * time.Second

// LinkProblem is why the driver's link is down, once it has been down for
// LinkGrace, or "".
func (h *DriverHealth) LinkProblem(now time.Time) string {
	if h == nil || h.LinkDownSince == nil || now.Sub(*h.LinkDownSince) < LinkGrace {
		return ""
	}
	return h.LinkError
}

// ShownStatus is the status the owner sees. A link down past its grace makes
// an ok driver degraded. Offline stays offline; control reads Status.
func (h *DriverHealth) ShownStatus(now time.Time) DriverStatus {
	if h.Status == StatusOk && h.LinkProblem(now) != "" {
		return StatusDegraded
	}
	return h.Status
}

// ShownError is the error the owner sees: the down link first, since it is
// the likely cause of a read error beside it, then the last read error.
func (h *DriverHealth) ShownError(now time.Time) string {
	link := h.LinkProblem(now)
	switch {
	case link == "":
		return h.LastError
	case h.LastError == "":
		return link
	default:
		return link + "; " + h.LastError
	}
}

// SetDriverLink records that a connection the driver depends on went down,
// since when and why, or that it is up (down false). It creates no record:
// a late report about a removed driver must not bring its card back.
func (s *Store) SetDriverLink(name string, down bool, since time.Time, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.health[name]
	if !ok {
		return
	}
	if !down {
		h.LinkDownSince, h.LinkError = nil, ""
		return
	}
	if reason == "" {
		reason = "not connected"
	}
	h.LinkDownSince, h.LinkError = &since, reason
}
