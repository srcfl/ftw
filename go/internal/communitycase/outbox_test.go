package communitycase

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/protocol"
)

func testReport(title string) protocol.CommunityCaseReport {
	source := "DRIVER = { id = \"fixture\", version = \"1.0.1\" }\n-- " + title + "\n"
	return protocol.CommunityCaseReport{
		Schema: protocol.CommunityCaseSchema, Title: title,
		Summary: "The fixture meter read zero.", Evidence: "Replay of the vendor fixture shows 1200 W.",
		Fix: protocol.CommunityFix{
			Kind: protocol.CommunityFixDriver, DriverID: "fixture", DriverVersion: "1.0.1",
			BaseVersion: "1.0.0", BaseSHA256: strings.Repeat("a", 64),
			Source: source, SourceSHA256: protocol.CommunityDigest(source),
		},
		Box: protocol.CommunityBoxFacts{CoreVersion: "v0.187.0-beta.1", Arch: "arm64"},
	}
}

// testSigner stands in for cloud.key and records what it signed.
type testSigner struct {
	key    *ecdsa.PrivateKey
	mu     sync.Mutex
	signed [][]byte
}

func newTestSigner(t *testing.T) *testSigner {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &testSigner{key: key}
}

func (s *testSigner) sign(message []byte) ([]byte, []byte, error) {
	s.mu.Lock()
	s.signed = append(s.signed, append([]byte(nil), message...))
	s.mu.Unlock()
	digest := sha256.Sum256(message)
	r, v, err := ecdsa.Sign(rand.Reader, s.key, digest[:])
	if err != nil {
		return nil, nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	v.FillBytes(sig[32:])
	pub, _ := s.key.PublicKey.ECDH()
	return pub.Bytes(), sig, nil
}

func (s *testSigner) verify(t *testing.T, r *http.Request, body []byte) {
	t.Helper()
	key, _ := base64.RawURLEncoding.DecodeString(r.Header.Get(protocol.CommunityBoxKeyHeader))
	sig, _ := base64.RawURLEncoding.DecodeString(r.Header.Get(protocol.CommunityBoxSignatureHeader))
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	digest := sha256.Sum256(protocol.CommunityCaseSigned(caseID(token), body))
	pub, _ := s.key.PublicKey.ECDH()
	if len(sig) != 64 || string(key) != string(pub.Bytes()) ||
		!ecdsa.Verify(&s.key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("the submission does not carry the box's signature over its id and body")
	}
}

func TestCaseIsSignedAndRetriedWithTheSameToken(t *testing.T) {
	dir := t.TempDir()
	report := testReport("Fixture meter reads zero")
	signer := newTestSigner(t)
	var calls int
	var token string
	issue := "https://github.com/srcfl/device-drivers/issues/412"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(protocol.CommunityCaseReceipt{ID: caseID(got), Status: "published", IssueURL: issue})
			return
		}
		calls++
		if calls == 1 {
			token = got
		}
		body, _ := io.ReadAll(r.Body)
		signer.verify(t, r, body)
		var received protocol.CommunityCaseReport
		if r.Method != http.MethodPost || r.URL.Path != "/v1/community/cases" || got != token || len(got) != 64 ||
			json.Unmarshal(body, &received) != nil || Hash(received) != Hash(report) {
			t.Errorf("the submission changed: %s %s", r.Method, r.URL.Path)
		}
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(protocol.CommunityCaseReceipt{ID: caseID(token), Status: "received"})
	}))
	defer server.Close()
	service := &Service{URL: server.URL, http: server.Client()}
	box, err := Open(dir, service, signer.sign)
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
	box, err = Open(dir, service, signer.sign)
	if err != nil {
		t.Fatal(err)
	}
	if len(box.List("assistant-b")) != 0 || box.List("assistant-a")[0].ID != first.ID {
		t.Fatal("the case lost its assistant")
	}
	box.state.Entries[0].NextTry = time.Now().Add(-time.Minute)
	if !box.sendNext(context.Background()) || box.List("")[0].State != "received" || calls != 2 {
		t.Fatal("retry did not complete the exact case")
	}
	view, err := box.Refresh(context.Background(), first.ID)
	if err != nil || view.State != "published" || view.Receipt.IssueURL != issue {
		t.Fatalf("refresh did not show the issue: %+v %v", view, err)
	}
}

// A report without code is queued, signed, sent and kept like a fix.
func TestReportTravelsLikeAFix(t *testing.T) {
	report := testReport("Meter drops out at night")
	report.Fix = protocol.CommunityFix{Kind: protocol.CommunityFixReport, DriverID: "fixture", DriverVersion: "1.0.0"}
	signer := newTestSigner(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		signer.verify(t, r, body)
		var received protocol.CommunityCaseReport
		if json.Unmarshal(body, &received) != nil || received.Fix != report.Fix || received.Validate() != nil {
			t.Errorf("the report changed: %s", body)
		}
		w.WriteHeader(http.StatusCreated)
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		_ = json.NewEncoder(w).Encode(protocol.CommunityCaseReceipt{ID: caseID(token), Status: "received"})
	}))
	defer server.Close()
	dir := t.TempDir()
	service := &Service{URL: server.URL, http: server.Client()}
	box, err := Open(dir, service, signer.sign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box.Approve(report, "assistant-a"); err != nil || !box.sendNext(context.Background()) {
		t.Fatal("the report was not sent", err)
	}
	if box, err = Open(dir, service, signer.sign); err != nil {
		t.Fatal("a stored report did not load again", err)
	}
	if view := box.List("")[0]; view.State != "received" || view.Kind != protocol.CommunityFixReport || view.DriverID != "fixture" {
		t.Fatalf("%+v", view)
	}
}

// A service that takes no cases (intake off: 404) stops the retries with a
// visible state; the case stays local, so withdrawing needs no network.
func TestServiceThatTakesNoCasesStopsRetries(t *testing.T) {
	var posts, deletes atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
		} else {
			posts.Add(1)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	service := &Service{URL: server.URL, http: server.Client()}
	box, err := Open(t.TempDir(), service, newTestSigner(t).sign)
	if err != nil {
		t.Fatal(err)
	}
	report := testReport("Closed intake")
	item, err := box.Approve(report, "")
	if err != nil {
		t.Fatal(err)
	}
	if !box.sendNext(context.Background()) {
		t.Fatal("the attempt was not recorded")
	}
	if view := box.List("")[0]; view.State != "not_accepted" || view.Refused != RefusedClosed {
		t.Fatalf("closed intake shows %+v", view)
	}
	box.state.Entries[0].NextTry = time.Now().Add(-time.Hour)
	if box.sendNext(context.Background()) || posts.Load() != 1 {
		t.Fatal("the box retried a service that takes no cases")
	}
	if _, err := box.Approve(report, ""); err != nil || !box.sendNext(context.Background()) || posts.Load() != 2 {
		t.Fatal("sending again did not retry")
	}
	if err := box.Withdraw(context.Background(), item.ID); err != nil || len(box.List("")) != 0 || deletes.Load() != 0 {
		t.Fatal("a case FTW never kept needed the network to withdraw")
	}
}

// Withdrawing a received case FTW no longer holds (404) is done.
func TestWithdrawalOfAMissingCaseIsDone(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(protocol.CommunityCaseReceipt{ID: caseID(token), Status: "received"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	service := &Service{URL: server.URL, http: server.Client()}
	box, err := Open(t.TempDir(), service, newTestSigner(t).sign)
	if err != nil {
		t.Fatal(err)
	}
	item, err := box.Approve(testReport("Received then withdrawn"), "")
	if err != nil || !box.sendNext(context.Background()) || box.List("")[0].State != "received" {
		t.Fatal("the case was not received", err)
	}
	if err := box.Withdraw(context.Background(), item.ID); err != nil || box.List("")[0].State != "withdrawing" {
		t.Fatal("withdrawal was not queued", err)
	}
	if !box.sendNext(context.Background()) || len(box.List("")) != 0 {
		t.Fatal("a 404 withdrawal stayed in the queue")
	}
}

// A refusal proves only that its own attempt left nothing at FTW. When an
// earlier attempt got no answer, FTW may hold the case, so a withdrawal
// still asks FTW to delete it.
func TestRefusalAfterALostReplyKeepsTheWithdrawalRemote(t *testing.T) {
	for _, lost := range []string{"no answer", "power cut"} {
		t.Run(lost, func(t *testing.T) {
			var posts, deletes atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if posts.Add(1) == 1 {
					// FTW stored the case, but the reply never arrived.
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			defer server.Close()
			dir := t.TempDir()
			service := &Service{URL: server.URL, http: server.Client()}
			signer := newTestSigner(t)
			box, err := Open(dir, service, signer.sign)
			if err != nil {
				t.Fatal(err)
			}
			item, err := box.Approve(testReport("Lost reply"), "")
			if err != nil {
				t.Fatal(err)
			}
			if lost == "no answer" {
				if !box.sendNext(context.Background()) || box.List("")[0].State != "queued" {
					t.Fatal("the first attempt was not recorded")
				}
				box.state.Entries[0].NextTry = time.Now().Add(-time.Minute)
			} else {
				// The box stops after marking the attempt and sending it.
				box.mu.Lock()
				_, err := box.reserve(context.Background())
				box.sending = ""
				box.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				posts.Add(1)
				if box, err = Open(dir, service, signer.sign); err != nil {
					t.Fatal(err)
				}
			}
			if !box.sendNext(context.Background()) {
				t.Fatal("the second attempt was not recorded")
			}
			if view := box.List("")[0]; view.State != "not_accepted" || view.Refused != RefusedNotEnrolled {
				t.Fatalf("the refusal shows %+v", view)
			}
			if err := box.Withdraw(context.Background(), item.ID); err != nil || box.List("")[0].State != "withdrawing" {
				t.Fatal("the withdrawal stayed local although FTW may hold the case", err)
			}
			if !box.sendNext(context.Background()) || deletes.Load() != 1 || len(box.List("")) != 0 {
				t.Fatal("FTW was not asked to delete the case")
			}
		})
	}
}

// A box FTW asks to wait keeps its case queued, and FTW holds nothing.
func TestBoxThatMustWaitKeepsTheCaseLocal(t *testing.T) {
	var deletes atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
		}
		w.Header().Set("Retry-After", "86400")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	box, err := Open(t.TempDir(), &Service{URL: server.URL, http: server.Client()}, newTestSigner(t).sign)
	if err != nil {
		t.Fatal(err)
	}
	item, err := box.Approve(testReport("New box"), "")
	if err != nil || !box.sendNext(context.Background()) {
		t.Fatal(err)
	}
	if view := box.List("")[0]; view.State != "queued" || box.state.Entries[0].NextTry.IsZero() {
		t.Fatalf("the case did not wait: %+v", view)
	}
	if err := box.Withdraw(context.Background(), item.ID); err != nil || len(box.List("")) != 0 || deletes.Load() != 0 {
		t.Fatal("a case FTW asked to wait needed the network to withdraw", err)
	}
}

func TestUnlinkedBoxWaitsForFTWCloud(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("an unsigned case reached FTW")
	}))
	defer server.Close()
	box, err := Open(t.TempDir(), &Service{URL: server.URL, http: server.Client()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box.Approve(testReport("No link"), ""); err != nil || !box.sendNext(context.Background()) {
		t.Fatal(err)
	}
	if view := box.List("")[0]; view.State != "not_accepted" || view.Refused != RefusedNotLinked {
		t.Fatalf("unlinked box shows %+v", view)
	}
}

// The outbox of an earlier release held typed reports and the automatic
// sharing choice. FTW Cloud dropped those reports, so the box does too.
func TestEarlierOutboxIsRemoved(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, legacyFile)
	if err := os.WriteFile(legacy, []byte(`{"entries":[],"auto_since":"2026-12-08T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, &Service{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("the earlier outbox and its sharing choice stayed")
	}
}

func TestWithdrawalPersistsAcrossAnUnacknowledgedSubmission(t *testing.T) {
	dir := t.TempDir()
	postArrived := make(chan string, 1)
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
	signer := newTestSigner(t)
	box, err := Open(dir, service, signer.sign)
	if err != nil {
		t.Fatal(err)
	}
	original, err := box.Approve(testReport("Withdrawn while sending"), "assistant-a")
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
	beforeReply, err := Open(dir, service, signer.sign)
	if err != nil {
		t.Fatal(err)
	}
	pending := beforeReply.state.Entries[0]
	if token != pending.Token || !pending.mayBeRemote() || !pending.Sending || pending.Receipt != nil || pending.Attempts != 0 {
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
	box, err = Open(dir, service, signer.sign)
	if err != nil {
		t.Fatal(err)
	}
	if box.List("")[0].State != "withdrawing" || !box.sendNext(context.Background()) || deletes.Load() != 1 {
		t.Fatal("a pending withdrawal failed to resume after reopening the outbox")
	}
	box, err = Open(dir, service, signer.sign)
	if err != nil {
		t.Fatal(err)
	}
	if box.List("")[0].State != "withdrawing" || box.state.Entries[0].NextTry.IsZero() {
		t.Fatal("the outbox lost a withdrawal when the service was unavailable")
	}
	box.state.Entries[0].NextTry = time.Now().Add(-time.Minute)
	if !box.sendNext(context.Background()) || deletes.Load() != 2 || len(box.List("")) != 0 {
		t.Fatal("the outbox did not finish withdrawing the case")
	}
}

// A full queue makes room only from cases that are done or never left.
func TestFullQueueKeepsCasesThatWaitForFTW(t *testing.T) {
	box, err := Open(t.TempDir(), &Service{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range caseLimit {
		if _, err := box.Approve(testReport("Case "+string(rune('a'+i))), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := box.Approve(testReport("One more"), ""); err != ErrQueueFull {
		t.Fatal("a waiting case was evicted", err)
	}
	box.state.Entries[3].Refused = RefusedClosed
	if _, err := box.Approve(testReport("One more"), ""); err != nil || len(box.List("")) != caseLimit {
		t.Fatal("a refused case did not make room", err)
	}
}
