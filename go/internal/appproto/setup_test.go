package appproto

import (
	"net/http"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/protocol"
)

type setupTestGateway struct {
	stubAPI
	call func(http.ResponseWriter, *http.Request, string, protocol.SetupCall, func() error)
}

func (g *setupTestGateway) ServeAgentSetup(w http.ResponseWriter, r *http.Request, message string, call protocol.SetupCall, guard func() error) {
	g.call(w, r, message, call, guard)
}

func TestSetupCallUsesTheAgentsOwnNoiseSessionAndGrant(t *testing.T) {
	for _, scope := range []string{protocol.ScopeDiagRun, protocol.ScopeSetupWrite} {
		t.Run(scope, func(t *testing.T) {
			r := newAgentRig(t)
			row, _ := r.grant(apiauth.RoleAgent, []string{scope}, nil, protocol.Caps{}, time.Hour, protocol.Principal{Client: "ChatGPT"})
			h, rec := r.agentSession(row)
			t.Cleanup(h.Close)
			called := make(chan struct{}, 1)
			h.cfg.API = &setupTestGateway{call: func(w http.ResponseWriter, req *http.Request, message string, call protocol.SetupCall, guard func() error) {
				called <- struct{}{}
				caller, ok := apiauth.FromRequest(req)
				if !ok || caller.Kind != apiauth.KindAgent || caller.Role != apiauth.RoleAgent || !caller.Scopes.Has(protocol.ScopeSetupWrite) {
					t.Error("caller identity changed")
				}
				if message != protocol.MsgSetupEdit || string(call.JSON) != `{"revision":0,"patch":{"site":{"name":"Home"}}}` || guard() != nil {
					t.Error("request changed")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"revision":1,"saved":false}`))
			}}
			deliver(t, h, protocol.MsgSetupEdit, ptrU32(1), protocol.SetupCall{JSON: []byte(`{"revision":0,"patch":{"site":{"name":"Home"}}}`)})
			if scope == protocol.ScopeDiagRun {
				if got := body[ErrorBody](t, waitFor(t, rec, MsgError)); got.Code != ErrScopeDenied {
					t.Fatal(got)
				}
				select {
				case <-called:
					t.Fatal("read grant reached a write")
				default:
				}
				return
			}
			end := body[APIEnd](t, waitFor(t, rec, MsgAPIEnd))
			if end.Truncated || string(apiChunks(rec)) != `{"revision":1,"saved":false}` {
				t.Fatal(end, string(apiChunks(rec)))
			}
		})
	}
}

func TestRevocationReachesTheSetupSaveGuard(t *testing.T) {
	r := newAgentRig(t)
	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeSetupWrite}, nil, protocol.Caps{}, time.Hour, protocol.Principal{})
	h, rec := r.agentSession(row)
	t.Cleanup(h.Close)
	started, release, checked := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	h.cfg.API = &setupTestGateway{call: func(w http.ResponseWriter, _ *http.Request, _ string, _ protocol.SetupCall, guard func() error) {
		close(started)
		<-release
		checked <- guard()
		_, _ = w.Write([]byte(`{"must_not_leave":true}`))
	}}
	deliver(t, h, protocol.MsgSetupCommit, ptrU32(1), protocol.SetupCall{JSON: []byte(`{}`)})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("setup not called")
	}
	if err := r.access.RevokeAgent(row.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case err := <-checked:
		if err == nil {
			t.Fatal("revocation did not reach save guard")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("guard not checked")
	}
	if got := body[ErrorBody](t, waitFor(t, rec, MsgError)); got.Code != ErrGrantRevoked {
		t.Fatal(got)
	}
	if rec.has(MsgAPIHead) || len(apiChunks(rec)) > 0 {
		t.Fatal("revoked setup returned an answer")
	}
}

// Every core_fix call leaves its own audit row that names the action and
// the fix, refused or not. A revert names the fix that ran.
func TestCoreFixCallsAreAuditedByActionAndTag(t *testing.T) {
	r := newAgentRig(t)
	r.box.identity.Build = "v0.131.0-fix.a1b2c3d4"
	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeSetupWrite}, nil, protocol.Caps{}, time.Hour, protocol.Principal{Client: "ChatGPT"})
	h, rec := r.agentSession(row)
	t.Cleanup(h.Close)
	status := http.StatusOK
	h.cfg.API = &setupTestGateway{call: func(w http.ResponseWriter, _ *http.Request, _ string, _ protocol.SetupCall, _ func() error) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{}`))
	}}
	for i, c := range []struct {
		raw    string
		status int
		want   string
		result string
	}{
		{`{"action":"trial","tag":"v0.131.0-fix.a1b2c3d4","confirmed":true}`, http.StatusOK, "core_fix trial v0.131.0-fix.a1b2c3d4", "ok"},
		{`{"action":"keep","tag":"v0.131.0-fix.a1b2c3d4","confirmed":true}`, http.StatusConflict, "core_fix keep v0.131.0-fix.a1b2c3d4", "refused"},
		{`{"action":"revert","confirmed":true}`, http.StatusOK, "core_fix revert v0.131.0-fix.a1b2c3d4", "ok"},
		{`{"action":"status","tag":"v0.131.0-fix.a1b2c3d4"}`, http.StatusOK, "core_fix status", "ok"},
		{`{"action":"trial","tag":"<script>"}`, http.StatusBadRequest, "core_fix trial", "refused"},
		{`{"action":"drop"}`, http.StatusBadRequest, "core_fix", "refused"},
	} {
		status = c.status
		before := len(r.audit.find(protocol.MsgSetupEdit))
		deliver(t, h, protocol.MsgSetupEdit, ptrU32(uint32(i+1)), protocol.SetupCall{CoreFix: []byte(c.raw)})
		waitFor(t, rec, MsgAPIEnd)
		rows := r.audit.find(protocol.MsgSetupEdit)
		if len(rows) != before+1 {
			t.Fatalf("%s: %d rows, want %d", c.raw, len(rows), before+1)
		}
		if got := rows[len(rows)-1]; got.Target != c.want || got.Result != c.result || got.Principal != "ChatGPT" {
			t.Fatalf("%s: row %+v", c.raw, got)
		}
		rec.reset()
	}
}

// Every phone_link call leaves its own audit row that names it, refused or
// not.
func TestPhoneLinkCallsAreAudited(t *testing.T) {
	r := newAgentRig(t)
	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeSetupWrite}, nil, protocol.Caps{}, time.Hour, protocol.Principal{Client: "Claude"})
	h, rec := r.agentSession(row)
	t.Cleanup(h.Close)
	status := http.StatusOK
	var asked []protocol.SetupCall
	h.cfg.API = &setupTestGateway{call: func(w http.ResponseWriter, _ *http.Request, _ string, call protocol.SetupCall, _ func() error) {
		asked = append(asked, call)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{}`))
	}}
	for i, c := range []struct {
		status int
		result string
	}{{http.StatusOK, "ok"}, {http.StatusConflict, "refused"}} {
		status = c.status
		before := len(r.audit.find(protocol.MsgSetupEdit))
		deliver(t, h, protocol.MsgSetupEdit, ptrU32(uint32(i+1)), protocol.SetupCall{PhoneLink: true})
		waitFor(t, rec, MsgAPIEnd)
		rows := r.audit.find(protocol.MsgSetupEdit)
		if len(rows) != before+1 {
			t.Fatalf("%d rows, want %d", len(rows), before+1)
		}
		if got := rows[len(rows)-1]; got.Target != "phone_link" || got.Result != c.result || got.Principal != "Claude" {
			t.Fatalf("row %+v", got)
		}
		rec.reset()
	}
	if len(asked) != 2 || !asked[0].PhoneLink {
		t.Fatalf("the box was asked %+v", asked)
	}
}

// Without the setup right the gate refuses a phone link before the API
// hears of it.
func TestPhoneLinkNeedsTheSetupRight(t *testing.T) {
	r := newAgentRig(t)
	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeDiagRun}, nil, protocol.Caps{}, time.Hour, protocol.Principal{Client: "Claude"})
	h, rec := r.agentSession(row)
	t.Cleanup(h.Close)
	h.cfg.API = &setupTestGateway{call: func(http.ResponseWriter, *http.Request, string, protocol.SetupCall, func() error) {
		t.Error("the API heard a phone link without the setup right")
	}}
	deliver(t, h, protocol.MsgSetupEdit, ptrU32(1), protocol.SetupCall{PhoneLink: true})
	if got := body[ErrorBody](t, waitFor(t, rec, MsgError)); got.Code != ErrScopeDenied || got.Args["needScope"] != protocol.ScopeSetupWrite {
		t.Fatal(got)
	}
}

// A changed setting leaves an audit row that names the route, refused or
// not, and a path that could hold anything else is left out.
func TestSettingsChangesAreAuditedByRoute(t *testing.T) {
	r := newAgentRig(t)
	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeSetupWrite}, nil, protocol.Caps{}, time.Hour, protocol.Principal{Client: "Claude"})
	h, rec := r.agentSession(row)
	t.Cleanup(h.Close)
	status := http.StatusOK
	h.cfg.API = &setupTestGateway{call: func(w http.ResponseWriter, _ *http.Request, _ string, _ protocol.SetupCall, _ func() error) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{}`))
	}}
	for i, c := range []struct {
		path   string
		status int
		target string
		result string
	}{
		{"/api/cars/car-1", http.StatusOK, "PATCH /api/cars/car-1", "ok"},
		{"/api/agents", http.StatusForbidden, "PATCH /api/agents", "refused"},
		{"/api/drivers/%3Cb%3E/restart", http.StatusNotFound, "[omitted]", "refused"},
	} {
		status = c.status
		deliver(t, h, protocol.MsgSetupEdit, ptrU32(uint32(i+1)), protocol.SetupCall{API: &protocol.SetupAPIWrite{Method: "PATCH", Path: c.path, Confirmed: true}})
		waitFor(t, rec, MsgAPIEnd)
		rows := r.audit.find(protocol.MsgSetupEdit)
		if got := rows[len(rows)-1]; len(rows) != i+1 || got.Target != c.target || got.Result != c.result || got.Principal != "Claude" {
			t.Fatalf("row %+v of %d", got, len(rows))
		}
		rec.reset()
	}
}
