package communitycase

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/protocol"
)

func TestCommunityCasePersistsExactConsentAndRetriesWithSameCase(t *testing.T) {
	dir := t.TempDir()
	report := protocol.CommunityCaseReport{
		Schema: protocol.CommunityCaseSchema, Category: "hardware", Title: "MQTT reading absent", Observed: "No new data",
		Evidence: protocol.CommunityCaseEvidence{DriverID: "home_assistant_charger", FaultCode: "missing_measurement", TestKind: "observation"},
	}
	var calls int
	var token string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if calls == 1 {
			token = got
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/community/cases" || got != token || len(got) != 64 {
			t.Errorf("submission changed request or credential: %s %s", r.Method, r.URL.Path)
		}
		var received protocol.CommunityCaseReport
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil || Hash(received) != Hash(report) {
			t.Errorf("submission differed from the reviewed report: %v", err)
		}
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.CommunityCaseReceipt{ID: caseID(token), Status: "received"})
	}))
	defer server.Close()
	service := &Service{URL: server.URL, http: server.Client()}
	box, err := Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	first, err := box.Approve(report, "assistant-a")
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := box.Approve(report, "assistant-a")
	if err != nil || repeat.ID != first.ID || calls != 0 {
		t.Fatalf("repeated approval: %+v, %v, %d calls", repeat, err, calls)
	}
	if !box.sendNext(context.Background()) || box.List("")[0].State != "queued" {
		t.Fatal("an unsuccessful request lost the local case")
	}
	box, err = Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	if len(box.List("assistant-b")) != 0 || box.List("assistant-a")[0].ID != first.ID {
		t.Fatal("case association was not preserved privately")
	}
	box.state.Entries[0].NextTry = time.Now().Add(-time.Minute)
	if !box.sendNext(context.Background()) || box.List("")[0].State != "received" || calls != 2 {
		t.Fatal("retry did not complete the exact case")
	}
	if link := box.PrivateLink(first.ID); !strings.HasSuffix(link, "/community#"+first.ID+":"+token) {
		t.Fatal("case credential did not stay in a private URL fragment")
	}
}

func TestCommunityObservationsRequireSeparateFutureConsent(t *testing.T) {
	service, err := NewService(DefaultService)
	if err != nil {
		t.Fatal(err)
	}
	box, err := Open(t.TempDir(), service)
	if err != nil {
		t.Fatal(err)
	}
	report := protocol.CommunityCaseReport{
		Schema: protocol.CommunityCaseSchema, Category: "crash", Title: "Core exit observation",
		Evidence: protocol.CommunityCaseEvidence{FaultCode: "process_exit"},
	}
	before := time.Now().Add(-time.Minute)
	if err := box.Observe(report, before, "old"); err != nil || len(box.List("")) != 0 {
		t.Fatal("an observation was staged before consent")
	}
	if err := box.SetAuto(true, true); err != nil {
		t.Fatal(err)
	}
	if err := box.Observe(report, before, "old"); err != nil || len(box.List("")) != 0 {
		t.Fatal("turning sharing on included old events")
	}
	after := time.Now().Add(time.Second)
	if err := box.Observe(report, after, "new"); err != nil {
		t.Fatal(err)
	}
	if err := box.Observe(report, after, "new"); err != nil || len(box.List("")) != 1 {
		t.Fatal("a repeated boot observation created another case")
	}
	if !box.state.Entries[0].Report.PublicSummary {
		t.Fatal("the explicit public summary choice was lost")
	}
	if err := box.SetAuto(false, false); err != nil {
		t.Fatal(err)
	}
	if box.List("")[0].State != "paused" || box.sendNext(context.Background()) {
		t.Fatal("automatic sharing still sends after turning it off")
	}
}

func TestCommunityWithdrawalPersistsAcrossAnUnacknowledgedSubmission(t *testing.T) {
	dir := t.TempDir()
	var postArrived = make(chan string, 1)
	releasePost := make(chan struct{})
	allowPost := sync.OnceFunc(func() { close(releasePost) })
	var deletes atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Method == http.MethodPost {
			postArrived <- token
			<-releasePost
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/community/cases/"+caseID(token) {
			t.Errorf("unexpected withdrawal request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if deletes.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusGone)
	}))
	defer server.Close()
	defer allowPost()
	service := &Service{URL: server.URL, http: server.Client()}
	box, err := Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	original, err := box.Approve(testReport("Core exit"), "assistant-a")
	if err != nil {
		t.Fatal(err)
	}
	sendCompleted := make(chan bool, 1)
	go func(running *Box) { sendCompleted <- running.sendNext(context.Background()) }(box)
	var token string
	select {
	case token = <-postArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("submission never started")
	}
	beforeReply, err := Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	pending := beforeReply.state.Entries[0]
	if token != pending.Token || !pending.MayHaveSent || pending.Receipt != nil || pending.Attempts != 0 {
		t.Fatal("the submission reached the server before its uncertainty was recorded on disk")
	}
	if err := box.Withdraw(context.Background(), original.ID); err != nil {
		t.Fatal(err)
	}
	if box.List("")[0].State != "withdrawing" || box.sendNext(context.Background()) || deletes.Load() != 0 {
		t.Fatal("withdrawal did not wait for the active submission")
	}
	allowPost()
	if !<-sendCompleted {
		t.Fatal("could not record the submission outcome")
	}
	box, err = Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	if box.List("")[0].State != "withdrawing" || !box.sendNext(context.Background()) || deletes.Load() != 1 {
		t.Fatal("a pending withdrawal failed to resume after reopening the outbox")
	}
	box, err = Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	if box.List("")[0].State != "withdrawing" || box.state.Entries[0].NextTry.IsZero() {
		t.Fatal("the outbox lost a withdrawal when the service was unavailable")
	}
	box.state.Entries[0].NextTry = time.Now().Add(-time.Minute)
	if !box.sendNext(context.Background()) || deletes.Load() != 2 || len(box.List("")) != 0 {
		t.Fatal("the outbox did not finish withdrawing an expired case")
	}
}

func TestCommunityWithdrawalRecoversAnOldAttemptWithoutAReceipt(t *testing.T) {
	service := &Service{}
	dir := t.TempDir()
	box, err := Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	item, err := box.Approve(testReport("Core exit"), "")
	if err != nil {
		t.Fatal(err)
	}
	box.state.Entries[0].Attempts = 1
	if err := box.save(box.state); err != nil {
		t.Fatal(err)
	}
	box, err = Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Withdraw(context.Background(), item.ID); err != nil {
		t.Fatal(err)
	}
	if box.List("")[0].State != "withdrawing" {
		t.Fatal("the old on-disk attempt lost its withdrawal token")
	}
}

func TestCommunityObservationDoesNotReturnAfterItsCaseIsEvicted(t *testing.T) {
	service := &Service{}
	dir := t.TempDir()
	box, err := Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	if err := box.SetAuto(true, false); err != nil {
		t.Fatal(err)
	}
	afterConsent := time.Now().Add(time.Second)
	report := testReport("Core exit")
	if err := box.Observe(report, afterConsent, "one-boot"); err != nil {
		t.Fatal(err)
	}
	first := box.state.Entries[0]
	id := caseID(first.Token)
	if _, err := box.updateAttempt(first.Token, &protocol.CommunityCaseReceipt{ID: id, Status: "received"}, nil); err != nil {
		t.Fatal(err)
	}
	for i := range caseLimit {
		if _, err := box.Approve(testReport(fmt.Sprintf("Manual case %d", i)), ""); err != nil {
			t.Fatal(err)
		}
	}
	box, err = Open(dir, service)
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Observe(report, afterConsent, "one-boot"); err != nil {
		t.Fatal(err)
	}
	for _, item := range box.List("") {
		if item.ID == id || item.Title == report.Title {
			t.Fatal("the evicted observation was sent again")
		}
	}
}

func testReport(title string) protocol.CommunityCaseReport {
	return protocol.CommunityCaseReport{
		Schema: protocol.CommunityCaseSchema, Category: "crash", Title: title,
		Evidence: protocol.CommunityCaseEvidence{FaultCode: "process_exit"},
	}
}
