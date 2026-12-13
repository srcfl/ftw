package api

import (
	"net/http"
)

// GET /api/research/share is the owner's research-sharing choice and how far
// the uploads have come.
func (s *Server) handleResearchShare(w http.ResponseWriter, r *http.Request) {
	if s.deps.Research == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "research sharing is not available on this box"})
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Research.Status())
}

// POST /api/research/share {"sharing": true|false} records the owner's
// answer. false stops the uploads and forgets the key; what was sent stays,
// unless the key predates that rule (Status.StopDeletes), when the box asks
// the receiver to delete it.
func (s *Server) handleResearchShareSet(w http.ResponseWriter, r *http.Request) {
	if s.deps.Research == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "research sharing is not available on this box"})
		return
	}
	var body struct {
		Sharing *bool `json:"sharing"`
	}
	if err := readJSON(r, &body); err != nil || body.Sharing == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `send {"sharing": true} or {"sharing": false}`})
		return
	}
	st, err := s.deps.Research.SetSharing(*body.Sharing)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// GET /api/research/share/preview is the newest closed day as it would go
// out, so the owner can see exactly what sharing sends.
func (s *Server) handleResearchSharePreview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Research == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "research sharing is not available on this box"})
		return
	}
	ep, reason, err := s.deps.Research.Preview(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if ep == nil {
		writeJSON(w, http.StatusOK, map[string]any{"episode": nil, "reason": reason})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"episode": ep})
}
