package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/protocol"
)

type fakeStandby struct {
	status StandbyStatus
	err    error
	asked  []bool
}

func (f *fakeStandby) Status() StandbyStatus { return f.status }
func (f *fakeStandby) Set(active bool) (StandbyStatus, error) {
	f.asked = append(f.asked, active)
	return f.status, f.err
}

func standbyCall(t *testing.T, deps *Deps, method, path, body string) (int, map[string]any) {
	t.Helper()
	deps.Tel = telemetry.NewStore()
	srv := New(deps)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v (%s)", path, err, w.Body.String())
	}
	return w.Code, out
}

func TestHealthCarriesTheStandbyBlockOnlyOnAStandby(t *testing.T) {
	if _, body := standbyCall(t, &Deps{}, http.MethodGet, "/api/health", ""); body["standby"] != nil {
		t.Fatalf("a box that is no standby shows %v", body["standby"])
	}
	ago := int64(42)
	sb := &fakeStandby{status: StandbyStatus{State: "standby", Reason: "primary_healthy", PrimarySeenAgoS: &ago}}
	_, body := standbyCall(t, &Deps{Standby: sb}, http.MethodGet, "/api/health", "")
	got, _ := body["standby"].(map[string]any)
	if got["state"] != "standby" || got["reason"] != "primary_healthy" || got["primary_seen_ago_s"] != float64(42) {
		t.Fatalf("standby block = %v", body["standby"])
	}
}

func TestStandbySetNamesTheCause(t *testing.T) {
	code, body := standbyCall(t, &Deps{}, http.MethodPost, "/api/standby", `{"active":true}`)
	if code != http.StatusConflict || body["reason"] != "standby_not_configured" {
		t.Fatalf("not a standby: %d %v", code, body)
	}
	sb := &fakeStandby{err: &StandbyRefusal{Reason: "primary_healthy", Message: "The primary box answers."}}
	code, body = standbyCall(t, &Deps{Standby: sb}, http.MethodPost, "/api/standby", `{"active":true}`)
	if code != http.StatusConflict || body["reason"] != "primary_healthy" || body["error"] == "" {
		t.Fatalf("refusal: %d %v", code, body)
	}
	for _, bad := range []string{``, `{}`, `{"active":"yes"}`} {
		if code, _ := standbyCall(t, &Deps{Standby: sb}, http.MethodPost, "/api/standby", bad); code != http.StatusBadRequest {
			t.Fatalf("body %q: %d", bad, code)
		}
	}
	sb = &fakeStandby{status: StandbyStatus{State: "active", Reason: "taken_over"}}
	code, body = standbyCall(t, &Deps{Standby: sb}, http.MethodPost, "/api/standby", `{"active":true}`)
	if code != http.StatusOK || body["state"] != "active" || len(sb.asked) != 1 || !sb.asked[0] {
		t.Fatalf("takeover: %d %v %v", code, body, sb.asked)
	}
}

func agentStandbyCall(t *testing.T, s *Server, call protocol.SetupStandby, scopes ...string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/setup/draft", nil)
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{Kind: apiauth.KindAgent, Role: apiauth.RoleAgent, Subject: "agent:test", Scopes: apiauth.NewScopeSet(scopes...)}))
	w := httptest.NewRecorder()
	s.ServeAgentSetup(w, r, protocol.MsgSetupEdit, protocol.SetupCall{Standby: &call}, func() error { return nil })
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return w.Code, out
}

// An assistant takes control with the setup grant and the user's yes; it
// holds again without one.
func TestAssistantStandbyNeedsTheSetupGrantAndTheUsersYes(t *testing.T) {
	sb := &fakeStandby{status: StandbyStatus{State: "active", Reason: "taken_over"}}
	s := New(&Deps{Standby: sb, Tel: telemetry.NewStore()})
	if code, _ := agentStandbyCall(t, s, protocol.SetupStandby{Active: true, Confirmed: true}, protocol.ScopeHealthRead); code != http.StatusForbidden || len(sb.asked) != 0 {
		t.Fatalf("without the setup grant: %d asked %v", code, sb.asked)
	}
	code, body := agentStandbyCall(t, s, protocol.SetupStandby{Active: true}, protocol.ScopeSetupWrite)
	if code != http.StatusBadRequest || body["code"] != agentWriteNeedsYes || len(sb.asked) != 0 {
		t.Fatalf("without the user's yes: %d %v asked %v", code, body, sb.asked)
	}
	code, body = agentStandbyCall(t, s, protocol.SetupStandby{Active: true, Confirmed: true}, protocol.ScopeSetupWrite)
	if code != http.StatusOK || body["state"] != "active" || len(sb.asked) != 1 || !sb.asked[0] {
		t.Fatalf("takeover: %d %v asked %v", code, body, sb.asked)
	}
	if code, _ = agentStandbyCall(t, s, protocol.SetupStandby{Active: false}, protocol.ScopeSetupWrite); code != http.StatusOK || len(sb.asked) != 2 || sb.asked[1] {
		t.Fatalf("hold: %d asked %v", code, sb.asked)
	}
	sb.err = &StandbyRefusal{Reason: "primary_healthy", Message: "The primary box answers."}
	code, body = agentStandbyCall(t, s, protocol.SetupStandby{Active: true, Confirmed: true}, protocol.ScopeSetupWrite)
	if code != http.StatusConflict || body["code"] != protocol.ErrPrecondition || body["reason"] != "primary_healthy" {
		t.Fatalf("refusal: %d %v", code, body)
	}
	none := New(&Deps{Tel: telemetry.NewStore()})
	if code, body := agentStandbyCall(t, none, protocol.SetupStandby{Active: true, Confirmed: true}, protocol.ScopeSetupWrite); code != http.StatusConflict || body["reason"] != "standby_not_configured" {
		t.Fatalf("not a standby: %d %v", code, body)
	}
}

// The generic settings call does not run it: control of the home has its
// own op.
func TestStandbyRouteSendsTheAssistantToStandbySet(t *testing.T) {
	s := New(&Deps{Tel: telemetry.NewStore()})
	open, instead := agentWrite("POST /api/standby", s.marks["POST /api/standby"])
	if open || !strings.Contains(instead, protocol.OpStandbySet) {
		t.Fatalf("open=%v instead=%q", open, instead)
	}
	if reason, err := s.SetStandby(true); err != nil || reason != "standby_not_configured" {
		t.Fatalf("phone op on a box that is no standby: %q %v", reason, err)
	}
}

func TestStandbyHealthForHealthGet(t *testing.T) {
	if got := New(&Deps{Tel: telemetry.NewStore()}).StandbyHealth(); got != nil {
		t.Fatalf("no standby: %+v", got)
	}
	ago := int64(7)
	sb := &fakeStandby{status: StandbyStatus{State: "active", Reason: "taken_over", PrimarySeenAgoS: &ago}}
	got := New(&Deps{Standby: sb, Tel: telemetry.NewStore()}).StandbyHealth()
	if got == nil || got.State != "active" || got.Reason != "taken_over" || *got.PrimarySeenAgoS != 7 {
		t.Fatalf("standby: %+v", got)
	}
}
