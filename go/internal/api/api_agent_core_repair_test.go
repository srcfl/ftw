package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/communitycase"
	"github.com/srcfl/ftw/go/internal/corerepair"
	"github.com/srcfl/ftw/go/protocol"
)

type testRepairRunner func(context.Context, corerepair.Job) (corerepair.Receipt, error)

func (f testRepairRunner) Test(ctx context.Context, job corerepair.Job) (corerepair.Receipt, error) {
	return f(ctx, job)
}

func TestCoreRepairChatRequiresHomeAssistantOwnerReview(t *testing.T) {
	site, _ := setupTestServer(t)
	site.deps.Agents = newStubAgents("home")
	base := strings.Repeat("1", 40)
	site.deps.CoreRepairBase = base
	service, err := communitycase.NewService(communitycase.DefaultService)
	if err != nil {
		t.Fatal(err)
	}
	box, err := communitycase.Open(t.TempDir(), service)
	if err != nil {
		t.Fatal(err)
	}
	site.deps.CommunityCases = box
	started := make(chan corerepair.Job, 1)
	site.deps.CoreRepairWorker = testRepairRunner(func(_ context.Context, job corerepair.Job) (corerepair.Receipt, error) {
		started <- job
		exit := 0
		return corerepair.Receipt{
			Schema: 1, BaseCommit: job.BaseCommit, BaseArchiveSHA256: strings.Repeat("2", 64),
			PatchSHA256: job.SHA256, CandidateSHA256: strings.Repeat("3", 64), Suite: job.Suite,
			BinaryStartupCheck: "passed", ImageID: "sha256:" + strings.Repeat("4", 64),
			Status: "passed", Stage: "complete", ExitCode: &exit,
		}, nil
	})
	var revoked atomic.Bool
	agent := func(subject, operation string, call protocol.SetupCoreRepair, scopes ...string) (int, repairResponse) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{
			Kind: apiauth.KindAgent, Role: apiauth.RoleAgent, Subject: subject, Scopes: apiauth.NewScopeSet(scopes...),
		}))
		w := httptest.NewRecorder()
		body, err := protocol.Marshal(protocol.SetupCall{CoreRepair: &call})
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := protocol.DecodeSetupCall(body)
		if err != nil {
			t.Fatal(err)
		}
		site.ServeAgentSetup(w, r, operation, decoded, func() error {
			if revoked.Load() {
				return context.Canceled
			}
			return nil
		})
		var out repairResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(w.Body)
		}
		return w.Code, out
	}
	fromAgent := func(call protocol.SetupCoreRepair) (int, repairResponse) {
		return agent("assistant-a", protocol.MsgSetupEdit, call, protocol.ScopeDiagRun, protocol.ScopeSetupWrite)
	}
	fromOwner := func(action, id, hash string) (int, repairResponse) {
		t.Helper()
		payload, err := json.Marshal(map[string]string{"action": action, "id": id, "sha256": hash})
		if err != nil {
			t.Fatal(err)
		}
		r := ingressRequest(http.MethodPost, "/api/core-repair/review")
		r.Body = io.NopCloser(bytes.NewReader(payload))
		r.ContentLength = int64(len(payload))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		WithHomeAssistantIngress(site.Handler()).ServeHTTP(w, r)
		var out repairResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(w.Body)
		}
		return w.Code, out
	}
	patch := "--- a/go/example.go\n+++ b/go/example.go\n@@ -1 +1 @@\n-old\n+new\n"
	hash := labDigest(patch)
	stage := protocol.SetupCoreRepair{Action: "stage", BaseCommit: base, Suite: "api", SHA256: hash, SizeBytes: len(patch), PatchChunk: patch[:16]}
	if code, _ := agent("assistant-a", protocol.MsgSetupEdit, stage, protocol.ScopeSetupWrite); code != http.StatusForbidden {
		t.Fatalf("missing diagnostics admitted: %d", code)
	}
	if code, _ := agent("assistant-a", protocol.MsgSetupCommit, stage, protocol.ScopeDiagRun, protocol.ScopeSetupWrite); code != http.StatusBadRequest {
		t.Fatalf("wrong setup route admitted: %d", code)
	}
	code, first := fromAgent(stage)
	if code != http.StatusOK || first.Draft == nil || first.Draft.State != "uploading" {
		t.Fatalf("stage %d: %+v", code, first)
	}
	id := first.Draft.ID
	stage.Offset, stage.PatchChunk = 16, patch[16:]
	code, upload := fromAgent(stage)
	if code != http.StatusOK || upload.Draft.State != "staged" || upload.Draft.Patch != "" {
		t.Fatalf("upload %d: %+v", code, upload.Draft)
	}
	if code, _ := agent("assistant-b", protocol.MsgSetupEdit, protocol.SetupCoreRepair{Action: "status", ID: id}, protocol.ScopeDiagRun, protocol.ScopeSetupWrite); code != http.StatusNotFound {
		t.Fatalf("another assistant could read the patch status: %d", code)
	}
	if code, _ := fromOwner("test", id, hash); code != http.StatusConflict {
		t.Fatalf("owner could run a patch not requested for test: %d", code)
	}
	if code, _ := fromOwner("prepare_case", id, hash); code != http.StatusConflict {
		t.Fatalf("unverified draft could be prepared as a test case: %d", code)
	}
	code, pending := fromAgent(protocol.SetupCoreRepair{Action: "test", ID: id, SHA256: hash})
	if code != http.StatusOK || pending.Draft.State != "awaiting_approval" {
		t.Fatalf("test request %d: %+v", code, pending.Draft)
	}
	select {
	case <-started:
		t.Fatal("assistant started a build without local approval")
	default:
	}
	if code, _ := fromOwner("test", id, strings.Repeat("0", 64)); code != http.StatusNotFound {
		t.Fatalf("wrong SHA could start: %d", code)
	}
	code, review := fromOwner("read", id, hash)
	if code != http.StatusOK || review.Draft.Patch != patch || review.Draft.BaseCommit != base {
		t.Fatalf("owner read %d: %+v", code, review.Draft)
	}
	revoked.Store(true)
	if code, _ := fromOwner("test", id, hash); code != http.StatusConflict {
		t.Fatalf("owner could run a revoked assistant's request: %d", code)
	}
	revoked.Store(false)
	if code, _ := fromOwner("test", id, hash); code != http.StatusAccepted {
		t.Fatalf("owner approval: %d", code)
	}
	select {
	case job := <-started:
		if job.Patch != patch || job.SHA256 != hash || job.BaseCommit != base || job.Suite != "api" {
			t.Fatal("worker received a different job")
		}
	case <-time.After(time.Second):
		t.Fatal("worker not called")
	}
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		code, out := fromAgent(protocol.SetupCoreRepair{Action: "status", ID: id})
		if code == http.StatusOK && out.Draft.State == "passed" {
			if out.Draft.Patch != "" || out.Draft.Receipt == nil || out.Draft.Receipt.PatchSHA256 != hash {
				t.Fatalf("invalid proof: %+v", out.Draft)
			}
			code, prepared := fromOwner("prepare_case", id, hash)
			draft, found := site.communityDraft(prepared.CommunityDraftID)
			if code != http.StatusOK || !found || draft.Actor != "assistant-a" || draft.Report.PublicSummary {
				t.Fatalf("could not prepare local private report: %d, %+v", code, draft)
			}
			report := draft.Report
			if report.Evidence.TestKind != "isolated" || report.Evidence.Outcome != "pass" ||
				report.Evidence.PatchSHA256 != hash || report.Evidence.CandidateSHA256 != out.Draft.Receipt.CandidateSHA256 ||
				len(box.List("")) != 0 {
				t.Fatalf("unexpected case evidence or an unapproved report was sent: %+v", report)
			}
			data, err := json.Marshal(report)
			if err != nil || bytes.Contains(data, []byte("example.go")) {
				t.Fatalf("case exposed patch contents: %s (%v)", data, err)
			}
			report.Category, report.Title, report.Evidence = "configuration", "Config reload failed", protocol.CommunityCaseEvidence{}
			body, err := json.Marshal(ownerCaseRequest{Action: "preview", DraftID: draft.ID, Report: &report})
			if err != nil {
				t.Fatal(err)
			}
			request := ingressRequest(http.MethodPost, "/api/community/cases")
			request.Body = io.NopCloser(bytes.NewReader(body))
			request.ContentLength = int64(len(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			WithHomeAssistantIngress(site.Handler()).ServeHTTP(response, request)
			var edited struct{ Draft communityDraft }
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &edited) != nil ||
				edited.Draft.Report.Title != report.Title || edited.Draft.Report.Evidence != draft.Report.Evidence ||
				len(box.List("")) != 0 {
				t.Fatalf("editing the local case changed the receipt or sent it: %d %s", response.Code, response.Body)
			}
			return
		}
	}
	t.Fatal("approved test did not finish")
}

func TestCoreRepairStopsWhenTheApprovedGrantEnds(t *testing.T) {
	workerStarted := make(chan struct{})
	workerStopped := make(chan struct{})
	job := corerepair.Job{ID: strings.Repeat("1", 32)}
	s := New(&Deps{CoreRepairWorker: testRepairRunner(func(ctx context.Context, _ corerepair.Job) (corerepair.Receipt, error) {
		close(workerStarted)
		<-ctx.Done()
		close(workerStopped)
		return corerepair.Receipt{}, ctx.Err()
	})})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	draft := &repairDraft{repairView: repairView{ID: job.ID, State: "testing"}, cancel: cancel}
	s.coreRepair.drafts[job.ID] = draft
	var revoked atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runCoreRepair(ctx, cancel, draft, job, func() error {
			if revoked.Load() {
				return context.Canceled
			}
			return nil
		})
	}()
	<-workerStarted
	revoked.Store(true)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("revocation did not stop the job")
	}
	select {
	case <-workerStopped:
	default:
		t.Fatal("worker never received cancellation")
	}
	if draft.State != "stopped" || draft.Receipt != nil || draft.cancel != nil {
		t.Fatalf("stale proof after revocation: %+v", draft.repairView)
	}
}
