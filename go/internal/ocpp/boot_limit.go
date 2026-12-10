package ocpp

// A charger FTW steers starts at 0 A.
//
// Until a charging profile lands, a charger runs at its own default, which is
// usually its rating. FTW orders a plugged-in car every control tick, but the
// first order still takes a tick plus the charger's own response time. A car
// plugged in during that gap draws the full rating on a fuse FTW has not yet
// shared out. So when a charger a loadpoint names boots and then reports no
// car, FTW sends the same profile it sends to pause: TxDefaultProfile, id 1,
// stack level 0, 0 A for the whole charger. Its first real order has the same
// id, purpose and stack level, so it replaces this one (OCPP 1.6 §3.13.2,
// 2.0.1 K01.FR.05). On a charger whose outlets loadpoints name one by one,
// each named outlet gets its own pause profile instead, for the same reason.

import (
	"context"
	"log/slog"
	"time"
)

// defaultBootLimitSettle is how long the connector statuses after a boot must
// stay quiet before the start limit goes out. The limit covers the whole
// charger, so one socket's Available proves nothing while another socket may
// still report a car. A charger sends its statuses one after another, each
// after FTW's reply, so on a local network the burst ends within tens of
// milliseconds. One second leaves room for a slow link and still sends the
// limit seconds before FTW's first order would take hold.
const defaultBootLimitSettle = time.Second

// SetManagedIDs declares which approved chargers FTW orders: those a loadpoint
// names. An id listed only under ocpp.chargers is approved and metered but
// never ordered, so a 0 A start would hold it at 0 A for good. Replaces the
// previous set; a change applies at the charger's next boot.
func (h *Handler) SetManagedIDs(ids []string) {
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			m[id] = true
		}
	}
	h.mu.Lock()
	h.managed = m
	h.mu.Unlock()
}

// maybeSendBootLimit marks a BootNotification for the 0 A start limit. The
// limit goes out once the connector statuses after it settle, and only when
// none of them showed a car (resolveBootLimit).
//
// A boot alone does not show a fresh start. After a Core restart the new
// process holds no status and no transaction, and much firmware sends its own
// BootNotification on reconnect, before FTW's identity probe, while the car
// goes on charging. A 1.6 charger reports every connector's status after an
// accepted boot (§4.9), and 2.0.1 stations send StatusNotification there too,
// so FTW waits for it. A charger that never reports one gets no start limit,
// as before this file existed.
//
// It skips a boot that answers FTW's own identity probe: that charger did not
// restart, and may be charging under FTW's last order. It also skips a boot
// when the last status FTW holds shows a car or an open transaction, on this
// socket or the one before: FTW orders that car every tick.
func (h *Handler) maybeSendBootLimit(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.chargersLocked(id)
	s.bootLimitEpoch++
	s.bootLimitPending = h.bootLimit != nil && h.adoptedLocked(id) && h.managedLocked(id) &&
		s.identityProbeAttempts == 0 && !s.anyConnected() && !s.anyTransaction()
}

// managedLocked reports whether FTW orders the charger, or one of its outlets.
// The caller holds h.mu.
func (h *Handler) managedLocked(id string) bool {
	return len(h.bootLimitConnectorsLocked(id)) > 0
}

// bootLimitConnectorsLocked is where the start limit goes: connector 0 when a
// loadpoint names the whole charger, else each outlet a loadpoint names, in
// the profile FTW's first order for that outlet replaces. The caller holds
// h.mu.
func (h *Handler) bootLimitConnectorsLocked(id string) []int {
	if len(h.split[id]) == 0 {
		if h.managed[id] {
			return []int{allConnectors}
		}
		return nil
	}
	var out []int
	for _, n := range sortedConnectors(h.split[id]) {
		if h.managed[ConnectorAddress(id, n)] {
			out = append(out, n)
		}
	}
	return out
}

// resolveBootLimit runs after each connector status. A status that shows a car
// or an open transaction on any socket cancels the start limit: FTW orders
// that car every tick, and 0 A for the whole charger would pause it. A status
// with no car starts the settle timer again, so the limit goes out only after
// the statuses have been quiet for bootLimitSettle. FTW keeps one connection
// state per charger and the last status wins, so the cancel happens here, as
// each status arrives, not when the timer fires.
func (h *Handler) resolveBootLimit(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.chargersLocked(id)
	if !s.bootLimitPending {
		return
	}
	if s.anyConnected() || s.anyTransaction() {
		s.bootLimitPending = false
		return
	}
	s.bootLimitEpoch++
	epoch := s.bootLimitEpoch
	time.AfterFunc(h.bootLimitSettle, func() { h.fireBootLimit(id, epoch) })
}

// meterCancelsBootLimitLocked drops a pending start limit when a 1.6 meter
// value shows a car: it names a transaction, or it measures power above zero.
// After a Core restart a two-socket charger may send the running socket's
// meter values before that socket's status, and 0 A for the whole charger
// would pause its car. The caller holds h.mu.
func (s *chargerState) meterCancelsBootLimitLocked(txID *int, w float64) {
	if txID != nil || w > 0 {
		s.bootLimitPending = false
	}
}

// cancelBootLimit drops a pending start limit when FTW orders the charger
// during the settle wait. That order is newer, and a 0 A landing after it
// would undo it.
func (h *Handler) cancelBootLimit(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.chargers[id]; s != nil {
		s.bootLimitPending = false
	}
}

// fireBootLimit sends the start limit when no status, boot or socket change
// came after the timer that calls it, and still no car or transaction shows.
// The send goes through the same one-at-a-time slot as every other order. A
// refusal is logged once; the next boot tries again.
func (h *Handler) fireBootLimit(id string, epoch uint64) {
	h.mu.Lock()
	s := h.chargersLocked(id)
	if s.bootLimitEpoch != epoch {
		h.mu.Unlock()
		return
	}
	send := h.bootLimit
	if !s.bootLimitPending || !h.adoptedLocked(id) || !h.managedLocked(id) || s.anyConnected() || s.anyTransaction() {
		send = nil
	}
	s.bootLimitPending = false
	h.mu.Unlock()
	if send != nil {
		send(id)
	}
}

// sendBootLimit is the Server side of maybeSendBootLimit.
func (s *Server) sendBootLimit(id string) {
	s.handler.mu.Lock()
	connectors := s.handler.bootLimitConnectorsLocked(id)
	s.handler.mu.Unlock()
	for _, n := range connectors {
		if err := s.setLimitOn(context.Background(), id, n, 0, nil); err != nil {
			slog.Warn("ocpp: charger did not take the 0 A start limit; it runs at its own default until FTW's first order",
				"charger", id, "connector", n, "err", err)
		}
	}
}
