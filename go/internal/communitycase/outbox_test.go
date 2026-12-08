package communitycase

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
