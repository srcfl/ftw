package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/protocol"
)

func labDigest(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

func labAgentCall(t *testing.T, s *Server, owner string, req labRequest, scopes ...string) (*httptest.ResponseRecorder, labDraftView) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/setup/driver-lab", nil)
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{
		Kind: apiauth.KindAgent, Role: apiauth.RoleAgent, Subject: owner, Scopes: apiauth.NewScopeSet(scopes...),
	}))
	w := httptest.NewRecorder()
	s.ServeAgentSetup(w, r, protocol.MsgSetupEdit, protocol.SetupCall{DriverLab: body}, func() error { return nil })
	var reply struct{ Draft labDraftView }
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("driver lab reply %d: %s", w.Code, w.Body)
	}
	return w, reply.Draft
}

func labOwnerCall(t *testing.T, s *Server, req labRequest) (*httptest.ResponseRecorder, labDraftView) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r := ingressRequest(http.MethodPost, "/api/driver-lab/review")
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	WithHomeAssistantIngress(s.Handler()).ServeHTTP(w, r)
	var reply struct{ Draft labDraftView }
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("driver review reply %d: %s", w.Code, w.Body)
	}
	return w, reply.Draft
}

func TestDriverLabUploadBindsSourceAndAgent(t *testing.T) {
	s := New(&Deps{})
	const source = "-- temperatur\nreturn 1"
	req := labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source[:9]}
	w, _ := labAgentCall(t, s, "a", req, protocol.ScopeDiagRun)
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Body)
	}
	w, first := labAgentCall(t, s, "a", req, protocol.ScopeSetupWrite)
	if w.Code != 200 || first.State != "uploading" || first.Received != len(req.Chunk) || first.ID == "" {
		t.Fatal(w.Body)
	}
	w, repeated := labAgentCall(t, s, "a", req, protocol.ScopeSetupWrite)
	if w.Code != 200 || repeated.ID != first.ID || repeated.Received != first.Received {
		t.Fatal(w.Body)
	}
	w, _ = labAgentCall(t, s, "b", labRequest{Action: "status", ID: first.ID}, protocol.ScopeSetupWrite)
	if w.Code != http.StatusNotFound {
		t.Fatal(w.Body)
	}
	req.Offset, req.Chunk = len(req.Chunk), source[9:]
	w, final := labAgentCall(t, s, "a", req, protocol.ScopeSetupWrite)
	if w.Code != 200 || final.State != "ready" || final.Received != len(source) || final.Source != "" {
		t.Fatal(w.Body)
	}
	req.SHA256 = labDigest("different source")
	req.Offset, req.Chunk = 0, source
	w, _ = labAgentCall(t, s, "a", req, protocol.ScopeSetupWrite)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatal(w.Body)
	}
}

func TestDriverLabHTTPReplayReportsProofWithoutAuthorizingHandoff(t *testing.T) {
	s := New(&Deps{})
	s.deps.Agents = newStubAgents("home")
	source := "-- full driver source"
	digest := labDigest(source)
	s.driverLab.replayFixture = func(_ context.Context, gotSource, fixture string) (driverlab.ReplayResult, error) {
		if gotSource != source || fixture != driverlab.MyUplinkTemperatureFixture {
			t.Errorf("the worker received unexpected replay inputs")
		}
		return driverlab.ReplayResult{SampleConsumed: true, Metrics: []driverlab.ReplayMetric{
			{Name: "hp_indoor_temp_c", Value: -5, Unit: "°C"},
		}}, nil
	}
	w, draft := labAgentCall(t, s, "assistant-a", labRequest{Action: "stage", SHA256: digest, Size: len(source), Chunk: source}, protocol.ScopeSetupWrite)
	if w.Code != http.StatusOK || draft.State != "ready" {
		t.Fatal(w.Body)
	}
	req := labRequest{Action: "replay", ID: draft.ID, SHA256: digest, Fixture: driverlab.MyUplinkTemperatureFixture}
	if w, _ := labAgentCall(t, s, "assistant-b", req, protocol.ScopeSetupWrite); w.Code != http.StatusNotFound {
		t.Fatalf("another connection could run the draft: %s", w.Body)
	}
	invalid := req
	invalid.Target = "private device"
	if w, _ := labAgentCall(t, s, "assistant-a", invalid, protocol.ScopeSetupWrite); w.Code != http.StatusBadRequest {
		t.Fatalf("a fixture accepted live input: %s", w.Body)
	}
	if w, _ := labAgentCall(t, s, "assistant-a", req, protocol.ScopeSetupWrite); w.Code != http.StatusAccepted {
		t.Fatal(w.Body)
	}
	until := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		_, tested := labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: draft.ID}, protocol.ScopeSetupWrite)
		if tested.State == "passed" {
			proof := tested.FixtureResult
			if tested.Probe != nil || proof == nil || proof.Runtime != "ftw_lua" || proof.Input != "synthetic_http" ||
				proof.Result == nil || len(proof.Result.Metrics) != 1 {
				t.Fatalf("invalid proof: %+v", tested)
			}
			if w, _ := labOwnerCall(t, s, labRequest{Action: "handoff", ID: draft.ID, SHA256: digest}); w.Code != http.StatusConflict {
				t.Fatalf("a synthetic fixture authorized handing off a live driver: %s", w.Body)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the fixture did not finish")
}

type labTestBroker struct {
	mu      sync.Mutex
	topics  []string
	samples []drivers.MQTTMessage
}

func (b *labTestBroker) Subscribe(topic string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.topics = append(b.topics, topic)
	return nil
}
func (b *labTestBroker) Publish(string, []byte) error {
	panic("the driver lab tried to publish to MQTT")
}
func (b *labTestBroker) PopMessages() []drivers.MQTTMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	got := b.samples
	b.samples = nil
	return got
}
func (b *labTestBroker) Close() error { return nil }

func TestDriverLabOwnerApprovesExactMQTTTopicAndAssistantCanRepeat(t *testing.T) {
	s, cfg := setupTestServer(t)
	s.deps.Agents = newStubAgents("home")
	cfg.Drivers = []config.Driver{{Name: "garage", MQTT: &config.MQTTConfig{Host: "core-mosquitto", Port: 1883, Password: "broker-password"}}}
	const topic = "ftw/garage/state"
	var brokers []*labTestBroker
	var brokersMu sync.Mutex
	s.deps.DriverMQTTFactory = func(_ string, mqtt *config.MQTTConfig) (drivers.MQTTCap, error) {
		if mqtt.Host != "core-mosquitto" || mqtt.Password != "broker-password" {
			t.Error("test did not use the locally configured broker")
		}
		b := &labTestBroker{samples: []drivers.MQTTMessage{
			{Topic: topic, Payload: "retained", Retained: true},
			{Topic: "other-device", Payload: "other"},
			{Topic: topic, Payload: `{"power_w":420,"private":"not in the result"}`},
		}}
		brokersMu.Lock()
		defer brokersMu.Unlock()
		brokers = append(brokers, b)
		return b, nil
	}
	s.driverLab.replay = func(_ context.Context, source, gotTopic string, data []byte) (driverlab.ReplayResult, error) {
		if !strings.HasPrefix(source, "-- sample") || gotTopic != topic || string(data) != `{"power_w":420,"private":"not in the result"}` {
			t.Error("test replay received the wrong draft or an unapproved sample")
		}
		return driverlab.ReplayResult{SampleConsumed: true, Reading: &driverlab.ReplayReading{Kind: "ev", PowerW: 420}}, nil
	}
	stage := func(source string) labDraftView {
		t.Helper()
		w, d := labAgentCall(t, s, "agent:author", labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source}, protocol.ScopeSetupWrite)
		if w.Code != 200 || d.State != "ready" {
			t.Fatal(w.Body)
		}
		return d
	}
	wait := func(d labDraftView) labDraftView {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			w, result := labAgentCall(t, s, "agent:author", labRequest{Action: "status", ID: d.ID}, protocol.ScopeSetupWrite)
			if result.State == "passed" {
				if result.Probe == nil || result.Probe.Topic != "" || result.Probe.Target != "" || len(result.Probe.Readings) != 1 || result.Probe.Readings[0].PowerW != 420 || strings.Contains(w.Body.String(), "private") {
					t.Fatal(w.Body)
				}
				return result
			}
			if result.State == "failed" {
				t.Fatal(w.Body)
			}
		}
		t.Fatal("read probe did not finish")
		return labDraftView{}
	}
	d := stage("-- sample draft 1")
	w, _ := labAgentCall(t, s, "agent:author", labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256}, protocol.ScopeSetupWrite)
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Body)
	}
	w, _ = labOwnerCall(t, s, labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Target: "garage", Topic: "ftw/#"})
	if w.Code != http.StatusBadRequest {
		t.Fatal(w.Body)
	}
	w, _ = labOwnerCall(t, s, labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Target: "garage", Topic: topic, Followups: true})
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body)
	}
	wait(d)
	w, trusted := labOwnerCall(t, s, labRequest{Action: "handoff", ID: d.ID, SHA256: d.SHA256})
	if w.Code != 200 || trusted.Source != "-- sample draft 1" || trusted.Probe.Topic != topic {
		t.Fatal(w.Body)
	}
	next := stage("-- sample draft 2")
	w, _ = labAgentCall(t, s, "agent:author", labRequest{Action: "test", ID: next.ID, SHA256: next.SHA256}, protocol.ScopeSetupWrite)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body)
	}
	wait(next)
	w, _ = labOwnerCall(t, s, labRequest{Action: "revoke"})
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	w, _ = labAgentCall(t, s, "agent:author", labRequest{Action: "test", ID: next.ID, SHA256: next.SHA256}, protocol.ScopeSetupWrite)
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Body)
	}
	brokersMu.Lock()
	defer brokersMu.Unlock()
	if len(brokers) != 2 {
		t.Fatal("expected two granted broker connections")
	}
	for _, broker := range brokers {
		broker.mu.Lock()
		if len(broker.topics) != 1 || broker.topics[0] != topic {
			t.Error("broker subscription differed from the owner's chosen topic")
		}
		broker.mu.Unlock()
	}
}
