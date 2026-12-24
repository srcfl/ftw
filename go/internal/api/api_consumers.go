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
// The known parts of the household's load: a sauna, a heat pump, a stove, a
// charger someone else controls. Each reports what it draws, here, from
// Home Assistant or from a configured driver, and may give its own
// prediction. Core measures them; the forecast worker learns and forecasts
// them, and Core plans the energy it controls around them. Nothing here
// commands a device.
//
// The reply also says how the rest of the household splits across the
// phases, as learned, and how the household forecast with the parts in it
// has scored against the house forecast alone at each lead.

func (s *Server) handleGetConsumers(w http.ResponseWriter, r *http.Request) {
	hub := s.deps.Consumers
	list := hub.Statuses(time.Now())
	if list == nil {
		list = []consumers.Status{}
	}
	score := hub.Score()
	if score == nil {
		score = []consumers.LeadScore{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"consumers": list, "rest_phases": hub.Rest(), "score": score})
}

// mayReportConsumers refuses a caller without ftw.dispatch.write: what a
// part of the load draws changes how the battery is planned. The LAN's own
// page has every scope; an assistant gets it for these routes with the
// setup grant and the owner's yes.
func mayReportConsumers(w http.ResponseWriter, r *http.Request) bool {
	if caller, ok := apiauth.FromRequest(r); ok && caller.Scopes.Has(protocol.ScopeDispatchWrite) {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "telling the planner about a consumer needs " + protocol.ScopeDispatchWrite + ", which the owner grants in the FTW app"})
	return false
}

func (s *Server) consumersRunning(w http.ResponseWriter) bool {
	if s.deps.Consumers == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "consumer inputs are not running on this box"})
		return false
	}
	return true
}

func (s *Server) handlePutConsumer(w http.ResponseWriter, r *http.Request) {
	if !mayReportConsumers(w, r) || !s.consumersRunning(w) {
		return
	}
	body, err := readJSONBody(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	in, err := consumers.DecodeInput(body)
	if err == nil {
		var st consumers.Status
		st, err = s.deps.Consumers.Report(r.PathValue("name"), in, time.Now())
		if err == nil {
			writeJSON(w, http.StatusOK, st)
			return
		}
	}
	if errors.Is(err, consumers.ErrInvalid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

func (s *Server) handleDeleteConsumer(w http.ResponseWriter, r *http.Request) {
	if !mayReportConsumers(w, r) || !s.consumersRunning(w) {
		return
	}
	forget := r.URL.Query().Get("forget") == "true"
	writeJSON(w, http.StatusOK, map[string]bool{"cleared": s.deps.Consumers.Clear(r.PathValue("name"), forget, time.Now())})
}
