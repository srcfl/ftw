package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/protocol"
)

type setupAuthorityKey struct{}

type setupAccessError struct {
	status  int
	message string
}

func (e *setupAccessError) Error() string { return e.message }

func setupWriteCheck(r *http.Request) func() error {
	return func() error {
		if r.Context().Err() != nil {
			return &setupAccessError{http.StatusRequestTimeout, "Setup request ended. Read the current status before retrying."}
		}
		if check, ok := r.Context().Value(setupAuthorityKey{}).(func() error); ok {
			if err := check(); err != nil {
				return &setupAccessError{http.StatusForbidden, "Setup access ended. Read the current status after connecting again."}
			}
		}
		// The live authority check may itself wait for another operation.
		if r.Context().Err() != nil {
			return &setupAccessError{http.StatusRequestTimeout, "Setup request ended. Read the current status before retrying."}
		}
		return nil
	}
}

func setupAuthority(w http.ResponseWriter, r *http.Request) bool {
	if err := setupWriteCheck(r)(); err != nil {
		denied := err.(*setupAccessError)
		writeJSON(w, denied.status, map[string]string{"error": denied.Error()})
		return false
	}
	return true
}

// ServeAgentSetup is a typed entry to the same draft service as Settings.
// The caller stays an agent. Its setup grant covers the box's settings and
// never opens grants, Cloud consent, password changes or hardware commands.
func (s *Server) ServeAgentSetup(w http.ResponseWriter, r *http.Request, message string, call protocol.SetupCall, authorize func() error) {
	caller, named := apiauth.FromRequest(r)
	need, known := protocol.RegistryAgentCalls[message]
	if !known || !named || caller.Kind != apiauth.KindAgent || !apiauth.AgentRole(caller.Role) || !caller.Scopes.Has(need) || authorize == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "This setup operation is not granted."})
		return
	}
	r = r.Clone(context.WithValue(r.Context(), setupAuthorityKey{}, authorize))
	if !setupAuthority(w, r) {
		return
	}
	if call.CommunityCase != nil {
		if message != protocol.MsgSetupEdit || len(call.JSON) != 0 || call.DriverLab != nil {
			caseError(w, caseRefusal(http.StatusBadRequest, "E_CASE_INVALID", "Invalid community case route."))
			return
		}
		s.handleAgentCommunityCase(w, r, *call.CommunityCase)
		return
	}
	if call.Standby != nil {
		if message != protocol.MsgSetupEdit {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid standby route."})
			return
		}
		s.handleAgentStandby(w, r, *call.Standby)
		return
	}
	if call.API != nil {
		if message != protocol.MsgSetupEdit {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid settings route."})
			return
		}
		s.handleAgentWrite(w, r, *call.API)
		return
	}
	if call.PhoneLink {
		if message != protocol.MsgSetupEdit || len(call.JSON) != 0 || call.DriverLab != nil || call.CoreFix != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid phone link route."})
			return
		}
		s.handleAgentPhoneLink(w, r)
		return
	}
	if call.CoreFix != nil {
		if message != protocol.MsgSetupEdit || len(call.JSON) != 0 || call.DriverLab != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid core fix route."})
			return
		}
		s.handleAgentCoreFix(w, r, call.CoreFix)
		return
	}
	if call.DriverLab != nil {
		if message != protocol.MsgSetupEdit || len(call.JSON) != 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid driver draft route."})
			return
		}
		r.URL = &url.URL{Path: "/api/setup/driver-lab"}
		r.RequestURI = r.URL.Path
		r.Method = http.MethodPost
		r.Body = io.NopCloser(bytes.NewReader(call.DriverLab))
		r.ContentLength = int64(len(call.DriverLab))
		s.handleAgentDriverLab(w, r)
		return
	}
	var path string
	var handle http.HandlerFunc
	switch message {
	case protocol.MsgSetupSchema:
		path, handle = "/api/setup/schema", s.handleSetupSchema
	case protocol.MsgSetupStatus:
		path, handle = "/api/setup/draft", s.handleSetupDraft
	case protocol.MsgSetupEdit:
		path, handle = "/api/setup/draft", s.handleSetupEdit
	case protocol.MsgSetupReset:
		path, handle = "/api/setup/reset", s.handleSetupReset
	case protocol.MsgSetupValidate:
		path, handle = "/api/setup/validate", s.handleSetupValidate
	case protocol.MsgSetupCommit:
		path, handle = "/api/setup/commit", s.handleSetupCommit
	case protocol.MsgSetupRestart:
		path, handle = "/api/setup/restart", s.handleSetupRestart
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "This setup operation is unavailable on this box."})
		return
	}
	r.URL = &url.URL{Path: path}
	r.RequestURI = path
	r.Method = http.MethodPost
	if message == protocol.MsgSetupStatus || message == protocol.MsgSetupSchema {
		r.Method = http.MethodGet
	}
	r.Body = io.NopCloser(bytes.NewReader(call.JSON))
	r.ContentLength = int64(len(call.JSON))
	handle(w, r)
}
