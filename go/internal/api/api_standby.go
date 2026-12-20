package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/protocol"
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

// SetStandby is standby.set from a phone: the reason a takeover is refused
// for, or "" when it was done.
func (s *Server) SetStandby(active bool) (string, error) {
	if s.deps.Standby == nil {
		return StandbyNotConfigured.Reason, nil
	}
	_, err := s.deps.Standby.Set(active)
	var refused *StandbyRefusal
	if errors.As(err, &refused) {
		return refused.Reason, nil
	}
	return "", err
}

// handleAgentStandby is standby.set from an assistant, within setup.edit
// under the setup grant. Taking control needs the user's yes in the chat;
// holding again does not.
func (s *Server) handleAgentStandby(w http.ResponseWriter, r *http.Request, call protocol.SetupStandby) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Connect as an assistant with setup access."})
		return
	}
	if call.Active && !call.Confirmed {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": agentWriteNeedsYes,
			"error": "Tell the user that this box will take control of the home's devices from the primary box, which has stopped answering, and ask in the chat. After their yes, send the same request with confirmed: true."})
		return
	}
	if !setupAuthority(w, r) {
		return
	}
	if s.deps.Standby == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": StandbyNotConfigured.Message,
			"code": appproto.ErrPrecondition, "reason": StandbyNotConfigured.Reason})
		return
	}
	slog.Warn("assistant sets standby", "agent", caller.Subject, "active", call.Active)
	status, err := s.deps.Standby.Set(call.Active)
	var refused *StandbyRefusal
	switch {
	case errors.As(err, &refused):
		writeJSON(w, http.StatusConflict, map[string]string{"error": refused.Message,
			"code": appproto.ErrPrecondition, "reason": refused.Reason})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, status)
	}
}

// StandbyHealth is the standby block for health.get, or nil on a box that is
// no standby.
func (s *Server) StandbyHealth() *appproto.HealthStandby {
	if s.deps.Standby == nil {
		return nil
	}
	st := s.deps.Standby.Status()
	return &appproto.HealthStandby{State: st.State, Reason: st.Reason, PrimarySeenAgoS: st.PrimarySeenAgoS}
}
