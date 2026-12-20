package api

import (
	"encoding/json"
	"errors"
	"net/http"
)

// A standby box (site.standby_for) writes to no device until the owner moves
// control of the home to it. docs/standby-failover.md.

// StandbyStatus is the standby block on /api/health.
type StandbyStatus struct {
	// State is standby (held, the primary answers or has not been checked),
	// ready (held, the primary has been down long enough to take over) or
	// active (this box controls the home).
	State string `json:"state"`
	// Reason says why: primary_healthy, primary_unknown, primary_down or
	// taken_over.
	Reason string `json:"reason"`
	// PrimarySeenAgoS is the time since the primary last answered healthy.
	// Absent until it has.
	PrimarySeenAgoS *int64 `json:"primary_seen_ago_s,omitempty"`
}

// StandbyRefusal is why a takeover was refused, with what to do next.
type StandbyRefusal struct {
	Reason  string
	Message string
}

func (e *StandbyRefusal) Error() string { return e.Message }

// StandbyNotConfigured is the answer on a box that is no standby.
var StandbyNotConfigured = &StandbyRefusal{
	Reason:  "standby_not_configured",
	Message: "This box is not a standby. Set site.standby_for to the primary box's address in setup, and restart.",
}

// Standby is the box's standby guard. Nil on a box that is not a standby.
type Standby interface {
	Status() StandbyStatus
	// Set moves control to this box (true) or holds it again (false).
	// Holding always succeeds.
	Set(active bool) (StandbyStatus, error)
}

func (s *Server) handleStandbySet(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Active *bool `json:"active"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Active == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `send {"active": true} to take over or {"active": false} to hold`})
		return
	}
	if s.deps.Standby == nil {
		writeStandbyRefusal(w, StandbyNotConfigured)
		return
	}
	status, err := s.deps.Standby.Set(*body.Active)
	if err != nil {
		var refused *StandbyRefusal
		if errors.As(err, &refused) {
			writeStandbyRefusal(w, refused)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func writeStandbyRefusal(w http.ResponseWriter, refused *StandbyRefusal) {
	writeJSON(w, http.StatusConflict, map[string]string{"error": refused.Message, "reason": refused.Reason})
}
