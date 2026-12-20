package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/protocol"
)

// ---- /api/consumers ----
//
// A consumer tells the planner what it does: a sauna that runs, a heat pump
// that says what it will draw. Core plans energy around it and never
// commands it. Measured consumers come from configured drivers; an
// announcement comes here, from Home Assistant, other automation or an
// assistant, and expires on its own.

func (s *Server) handleGetConsumers(w http.ResponseWriter, r *http.Request) {
	reports := s.deps.Consumers.Reports(time.Now())
	if reports == nil {
		reports = []consumers.Report{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"consumers": reports})
}

// mayAnnounceConsumers refuses a caller without ftw.dispatch.write: what a
// consumer will draw changes how the battery is planned. The LAN's own page
// has every scope; an assistant gets it for these routes with the setup
// grant and the owner's yes.
func mayAnnounceConsumers(w http.ResponseWriter, r *http.Request) bool {
	if caller, ok := apiauth.FromRequest(r); ok && caller.Scopes.Has(protocol.ScopeDispatchWrite) {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "telling the planner about a consumer needs " + protocol.ScopeDispatchWrite + ", which the owner grants in the FTW app"})
	return false
}

func (s *Server) handlePutConsumer(w http.ResponseWriter, r *http.Request) {
	if !mayAnnounceConsumers(w, r) {
		return
	}
	if s.deps.Consumers == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "consumer inputs are not running on this box"})
		return
	}
	var req consumers.Announcement
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	report, err := s.deps.Consumers.Announce(r.PathValue("name"), req, time.Now())
	if errors.Is(err, consumers.ErrInvalid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleDeleteConsumer(w http.ResponseWriter, r *http.Request) {
	if !mayAnnounceConsumers(w, r) {
		return
	}
	if s.deps.Consumers == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "consumer inputs are not running on this box"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cleared": s.deps.Consumers.Clear(r.PathValue("name"))})
}
