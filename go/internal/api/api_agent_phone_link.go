package api

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appproto"
)

// An owner's assistant asks the box for a phone link and hands it to the
// owner, who opens it on the phone with the FTW app (ADR 0014, decision 7).
// The phone pairs as an owner through FTW Cloud, also away from home. The link
// is an owner's QR code that works once and for five minutes, and the box makes
// one only while it has no phone at all: the next phone comes from a phone
// already paired or from this page.

// appPhoneLinker is the enroller's half of the phone link. Optional, so an
// enroller without it answers that the box cannot make one.
type appPhoneLinker interface {
	MintPhoneLink() (string, time.Time, error)
}

var (
	// ErrAppPhonePaired is a phone link asked for while a phone is paired.
	ErrAppPhonePaired = errors.New("api: this box already has a phone")
	// ErrNoCloudHome is a phone link asked for while the box has no home
	// at FTW Cloud.
	ErrNoCloudHome = errors.New("api: this box has no FTW Cloud home")
)

// The reasons a refusal names beside its registry code.
const (
	phoneLinkPaired   = "phone_paired"
	phoneLinkNoHome   = "cloud_home"
	phoneLinkDisabled = "app_link"
)

type agentPhoneLink struct {
	// URL is the v3 link. Its fragment carries the code and never reaches a
	// server.
	URL         string `json:"url"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

// handleAgentPhoneLink serves the phone_link setup call. The setup grant
// carries it, checked again here, and only an assistant's grant: support
// access gets no phone.
func (s *Server) handleAgentPhoneLink(w http.ResponseWriter, r *http.Request) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Connect as an assistant with setup access."})
		return
	}
	if !setupAuthority(w, r) {
		return
	}
	linker, ok := s.deps.AppEnroll.(appPhoneLinker)
	if s.deps.AppEnroll == nil || !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "The FTW app link is off on this box. Turn it on under Settings → FTW app on the box's page.", "code": appproto.ErrUnavailable, "reason": phoneLinkDisabled})
		return
	}
	url, expires, err := linker.MintPhoneLink()
	switch {
	case err == nil:
	case errors.Is(err, ErrAppPhonePaired):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "This box already has a phone. Add the next one in the FTW app on a phone already connected, or on the box's page under Settings → FTW app.",
			"code":  appproto.ErrPrecondition, "reason": phoneLinkPaired})
		return
	case errors.Is(err, ErrNoCloudHome):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "This box has no FTW Cloud home now, so a phone could not reach it with a link. Try again in a minute.",
			"code":  appproto.ErrUnavailable, "reason": phoneLinkNoHome})
		return
	default:
		slog.Warn("phone link not made", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "The box could not make a phone link."})
		return
	}
	slog.Info("phone link made for an assistant", "agent", caller.Subject, "expires", expires.UTC().Format(time.RFC3339))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, agentPhoneLink{URL: url, ExpiresAtMs: expires.UnixMilli()})
}
