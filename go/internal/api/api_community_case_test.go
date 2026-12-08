package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/bootincident"
	"github.com/srcfl/ftw/go/internal/communitycase"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/protocol"
)

func TestCommunityCaseAgentDraftAndLocalApprovalWithoutGitHub(t *testing.T) {
	connection, err := communitycase.NewService(communitycase.DefaultService)
	if err != nil {
		t.Fatal(err)
	}
	box, err := communitycase.Open(t.TempDir(), connection)
	if err != nil {
		t.Fatal(err)
	}
	s := New(&Deps{CommunityCases: box, Version: "v0.182.0-beta.1", CommunityRuntime: "home_assistant"})
	agentSubject := "agent:case-fixture"
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		return r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{
			Kind: apiauth.KindAgent, Subject: agentSubject, Role: apiauth.RoleAgent,
			Scopes: apiauth.NewScopeSet(protocol.ScopeSetupWrite, protocol.ScopeDiagRun),
		}))
	}
	w := httptest.NewRecorder()
	s.ServeAgentSetup(w, request(), protocol.MsgSetupEdit, protocol.SetupCall{
		CommunityCase: &protocol.SetupCommunityCase{
			Action: "stage", Category: "configuration", Title: "Configuration will not reload", Observed: "Reload showed a warning",
		},
	}, func() error { return nil })
	var staged struct{ Draft communityDraft }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &staged) != nil ||
		staged.Draft.ID == "" || staged.Draft.Report.PublicSummary || len(box.List("")) != 0 {
		t.Fatal(w.Code, w.Body)
	}
	owner := func(payload ownerCaseRequest) *httptest.ResponseRecorder {
		t.Helper()
		r := ingressRequest(http.MethodPost, "/api/community/cases")
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.ContentLength = int64(len(b))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		WithHomeAssistantIngress(s.Handler()).ServeHTTP(w, r)
		return w
	}
	w = owner(ownerCaseRequest{Action: "send", DraftID: staged.Draft.ID, SHA256: "wrong"})
	if w.Code != http.StatusConflict || len(box.List("")) != 0 {
		t.Fatal(w.Code, w.Body)
	}
	w = owner(ownerCaseRequest{Action: "send", DraftID: staged.Draft.ID, SHA256: staged.Draft.SHA256})
	if w.Code != http.StatusAccepted || len(box.List(agentSubject)) != 1 || len(box.List("agent:other")) != 0 {
		t.Fatal(w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	intruder := request()
	intruder.URL.Path = "/api/community/cases"
	intruder.Header.Set("Content-Type", "application/json")
	intruder.Body = io.NopCloser(bytes.NewBufferString(`{"action":"automatic","auto":true}`))
	s.Handler().ServeHTTP(w, intruder)
	if enabled, _ := box.Auto(); w.Code != http.StatusForbidden || enabled {
		t.Fatal("assistant could change the owner's sharing choice", w.Code, w.Body)
	}
}

func TestCommunityCaseUsesSavedBindingAndRecognizesOOM(t *testing.T) {
	cfg := &config.Config{Loadpoints: []config.Loadpoint{{ID: "my-charger", DriverName: "private-name"}}}
	s := New(&Deps{Cfg: cfg, CfgMu: &sync.RWMutex{}, Version: "v0.182.0-beta.1"})
	evidence := s.communityEvidence("configuration", "")
	if evidence.FaultCode != "missing_binding" || evidence.DriverID != "" {
		t.Fatalf("unexpected binding evidence: %+v", evidence)
	}
	if got := communityBootEvidence(evidence, bootincident.Observation{Kind: bootincident.OutOfMemory}); got.FaultCode != "oom_kill" {
		t.Fatalf("unexpected OOM fault: %s", got.FaultCode)
	}
}

func TestCommunityCaseRejectsNonOwnerAndIgnoresClaimedEvidence(t *testing.T) {
	connection, err := communitycase.NewService(communitycase.DefaultService)
	if err != nil {
		t.Fatal(err)
	}
	box, err := communitycase.Open(t.TempDir(), connection)
	if err != nil {
		t.Fatal(err)
	}
	s := New(&Deps{CommunityCases: box, Version: "v0.182.0-beta.1"})
	body := []byte(`{"action":"preview","report":{"category":"hardware","title":"Driver result","evidence":{"test_kind":"physical","outcome":"pass","driver_id":"forged"}}}`)
	req := ingressRequest(http.MethodPost, "/api/community/cases")
	req.Header.Set("Content-Type", "application/json")
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.RemoteAddr = "1.1.1.1:8500"
	fake := httptest.NewRecorder()
	WithHomeAssistantIngress(s.Handler()).ServeHTTP(fake, req)
	if fake.Code != http.StatusForbidden {
		t.Fatal("forged supervisor admitted", fake.Code, fake.Body)
	}
	real := ingressRequest(http.MethodPost, "/api/community/cases")
	real.Header.Set("Content-Type", "application/json")
	real.Body = io.NopCloser(bytes.NewReader(body))
	real.ContentLength = int64(len(body))
	ok := httptest.NewRecorder()
	WithHomeAssistantIngress(s.Handler()).ServeHTTP(ok, real)
	var out struct{ Draft communityDraft }
	if ok.Code != http.StatusOK || json.Unmarshal(ok.Body.Bytes(), &out) != nil ||
		out.Draft.Report.Evidence.TestKind != "observation" || out.Draft.Report.Evidence.DriverID != "" {
		t.Fatal(ok.Code, ok.Body)
	}
}
