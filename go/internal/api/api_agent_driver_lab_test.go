package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == driverlab.HardwareArgument {
		if err := driverlab.RunHardwareWorker(os.Stdin, os.Stdout); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func labDigest(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

type labReply struct {
	labDraftView
	Code    string         `json:"code"`
	Error   string         `json:"error"`
	Drafts  []labDraftView `json:"drafts"`
	Version string         `json:"version"`
	Origin  string         `json:"origin"`
	Raw     string         `json:"-"`
}

func labAgentCallWith(t *testing.T, s *Server, owner string, req labRequest, authorize func() error, scopes ...string) (*httptest.ResponseRecorder, labReply) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(scopes) == 0 {
		scopes = []string{protocol.ScopeSetupWrite}
	}
	r := httptest.NewRequest(http.MethodPost, "/api/setup/driver-lab", nil)
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{
		Kind: apiauth.KindAgent, Role: apiauth.RoleAgent, Subject: owner, Scopes: apiauth.NewScopeSet(scopes...),
	}))
	w := httptest.NewRecorder()
	s.ServeAgentSetup(w, r, protocol.MsgSetupEdit, protocol.SetupCall{DriverLab: body}, authorize)
	var reply labReply
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("driver lab reply %d: %s", w.Code, w.Body)
	}
	reply.Raw = w.Body.String()
	return w, reply
}

func labAgentCall(t *testing.T, s *Server, owner string, req labRequest, scopes ...string) (*httptest.ResponseRecorder, labReply) {
	t.Helper()
	return labAgentCallWith(t, s, owner, req, func() error { return nil }, scopes...)
}

func labOwnerCall(t *testing.T, s *Server, req labRequest) (*httptest.ResponseRecorder, labReply) {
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
	var reply labReply
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("driver review reply %d: %s", w.Code, w.Body)
	}
	reply.Raw = w.Body.String()
	return w, reply
}

func labStage(t *testing.T, s *Server, owner, source string) labReply {
	t.Helper()
	w, d := labAgentCall(t, s, owner, labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source})
	if w.Code != 200 || d.State != "ready" {
		t.Fatalf("stage: %d %s", w.Code, w.Body)
	}
	return d
}

func TestDriverLabUploadBindsSourceAndAgent(t *testing.T) {
	s := New(&Deps{})
	const source = "-- temperatur\nreturn 1"
	req := labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source[:9]}
	w, _ := labAgentCall(t, s, "a", req, protocol.ScopeDiagRun)
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Body)
	}
	w, first := labAgentCall(t, s, "a", req)
	if w.Code != 200 || first.State != "uploading" || first.Received != len(req.Chunk) || first.ID == "" {
		t.Fatal(w.Body)
	}
	w, repeated := labAgentCall(t, s, "a", req)
	if w.Code != 200 || repeated.ID != first.ID || repeated.Received != first.Received {
		t.Fatal(w.Body)
	}
	w, reply := labAgentCall(t, s, "b", labRequest{Action: "status", ID: first.ID})
	if w.Code != http.StatusNotFound || reply.Code != labNotFound {
		t.Fatal(w.Body)
	}
	req.Offset, req.Chunk = len(req.Chunk), source[9:]
	w, final := labAgentCall(t, s, "a", req)
	if w.Code != 200 || final.State != "ready" || final.Received != len(source) || final.Source != "" {
		t.Fatal(w.Body)
	}
	req.SHA256 = labDigest("different source")
	req.Offset, req.Chunk = 0, source
	w, reply = labAgentCall(t, s, "a", req)
	if w.Code != http.StatusUnprocessableEntity || reply.Code != labInvalid {
		t.Fatal(w.Body)
	}
	w, list := labAgentCall(t, s, "a", labRequest{Action: "status"})
	if w.Code != 200 || len(list.Drafts) != 1 || list.Drafts[0].ID != first.ID {
		t.Fatal(w.Body)
	}
}

func TestDriverLabChecksFieldsAndConfirmation(t *testing.T) {
	s := New(&Deps{})
	d := labStage(t, s, "a", "-- draft\n")
	for _, tc := range []struct {
		req  labRequest
		code string
	}{
		{labRequest{Action: "replay", ID: d.ID, SHA256: d.SHA256}, labInvalid},
		{labRequest{Action: "status", ID: d.ID, Device: "meter"}, labInvalid},
		{labRequest{Action: "source"}, labInvalid},
		{labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256}, labInvalid},
		{labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Device: "meter", Minutes: 5, Confirmed: true}, labInvalid},
		{labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "meter", Minutes: 61, Confirmed: true}, labInvalid},
		{labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Device: "meter"}, labNeedsConfirm},
		{labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "meter"}, labNeedsConfirm},
		{labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256, Device: "meter"}, labNeedsConfirm},
		// Revert only puts the previous driver back and needs no yes.
		{labRequest{Action: "revert", Device: "meter"}, labNotFound},
		{labRequest{Action: "save", ID: d.ID, SHA256: d.SHA256}, labNeedsConfirm},
		{labRequest{Action: "trial", ID: d.ID, SHA256: labDigest("other"), Device: "meter", Confirmed: true}, labNotFound},
	} {
		w, reply := labAgentCall(t, s, "a", tc.req)
		if w.Code < 400 || reply.Code != tc.code {
			t.Errorf("%s: %d %s", tc.req.Action, w.Code, w.Body)
		}
	}
	w, reply := labAgentCallWith(t, s, "a", labRequest{Action: "status"}, func() error { return errors.New("revoked") })
	if w.Code != http.StatusForbidden {
		t.Fatalf("revoked grant: %d %s %s", w.Code, w.Body, reply.Code)
	}
	w, _ = labAgentCall(t, s, "a", labRequest{Action: "discard", ID: d.ID})
	if w.Code != 200 || len(s.driverLab.drafts) != 0 {
		t.Fatal(w.Body)
	}
}

func TestDriverLabSlotsBelongToEachAssistant(t *testing.T) {
	s := New(&Deps{})
	upload := func(owner, source string) (*httptest.ResponseRecorder, labReply) {
		return labAgentCall(t, s, owner, labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source[:1]})
	}
	var first labReply
	for i := range labAssistantSlots {
		w, d := upload("a", fmt.Sprintf("-- stuck %d\n", i))
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
		if i == 0 {
			first = d
		}
		s.driverLab.drafts[d.ID].updated = time.Now().Add(time.Duration(i-10) * time.Minute)
	}
	// A fifth upload replaces the oldest stuck one.
	if w, _ := upload("a", "-- fifth\n"); w.Code != 200 || s.driverLab.drafts[first.ID] != nil {
		t.Fatalf("oldest stuck upload stayed: %d %s", w.Code, w.Body)
	}
	if w, _ := upload("b", "-- other assistant\n"); w.Code != 200 {
		t.Fatalf("one assistant's drafts blocked another: %s", w.Body)
	}
	for _, d := range s.driverLab.drafts {
		if d.owner == "a" {
			d.State = "ready"
		}
	}
	if w, reply := upload("a", "-- sixth\n"); w.Code != http.StatusConflict || reply.Code != labBusy {
		t.Fatalf("ready drafts were evicted: %d %s", w.Code, w.Body)
	}
}

func TestDriverLabPruneKeepsADraftWhoseTrialRuns(t *testing.T) {
	l := newDriverLab()
	old := time.Now().Add(-2 * labLifetime)
	l.drafts["running"] = &labDraft{labDraftView: labDraftView{ID: "running", State: "ready"}, updated: old,
		trial: &labTrial{device: "meter", started: old, expires: time.Now().Add(time.Minute)}}
	l.drafts["ended"] = &labDraft{labDraftView: labDraftView{ID: "ended", State: "ready"}, updated: old,
		trial: &labTrial{device: "meter", started: old, expires: time.Now().Add(-time.Minute)}}
	l.drafts["testing"] = &labDraft{labDraftView: labDraftView{ID: "testing", State: "testing"}, updated: old}
	l.prune(time.Now())
	if l.drafts["running"] == nil || l.drafts["testing"] == nil || l.drafts["ended"] != nil {
		t.Fatalf("prune: %v", l.drafts)
	}
}

func TestDriverLabSourceIsTheFileTheDeviceRuns(t *testing.T) {
	s, bundled, _, _ := draftServer(t)
	w, reply := labAgentCall(t, s, "a", labRequest{Action: "source", Device: "demo-1"})
	raw, _ := os.ReadFile(filepath.Join(bundled, "demo.lua"))
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 200 || reply.Version != "1.0.0" || reply.Origin != "bundled" || reply.SHA256 != labDigest(string(raw)) ||
		body["source"] != string(raw) || body["driver_id"] != "demo" || body["trial_running"] != false {
		t.Fatal(w.Body)
	}
	if w, reply := labAgentCall(t, s, "a", labRequest{Action: "source", Device: "missing"}); w.Code != 404 || reply.Code != labNotFound {
		t.Fatal(w.Body)
	}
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

func TestDriverLabMQTTTestUsesOneFreshMessageOnTheDevicesTopic(t *testing.T) {
	s, cfg := setupTestServer(t)
	cfg.Drivers = []config.Driver{{Name: "garage", MQTT: &config.MQTTConfig{Host: "core-mosquitto", Port: 1883, Password: "broker-password"},
		Config: map[string]any{"state_topic": "ftw/garage/state", "password": "broker-password"}}}
	const topic = "ftw/garage/state"
	const payload = `{"power_w":420}`
	broker := &labTestBroker{samples: []drivers.MQTTMessage{
		{Topic: topic, Payload: "retained", Retained: true},
		{Topic: "other-device", Payload: "other"},
		{Topic: topic, Payload: payload},
	}}
	s.deps.DriverMQTTFactory = func(_ string, mqtt *config.MQTTConfig) (drivers.MQTTCap, error) {
		if mqtt.Host != "core-mosquitto" || mqtt.Password != "broker-password" {
			t.Error("test did not use the device's broker")
		}
		return broker, nil
	}
	s.driverLab.supported = true
	s.driverLab.hardware = func(ctx context.Context, in driverlab.HardwareInput, read func(context.Context, driverlab.DeviceRead) driverlab.DeviceAnswer) (driverlab.HardwareResult, error) {
		if in.Protocol != "mqtt" || in.Topic != topic || in.Config["password"] != nil || in.Config["state_topic"] != topic {
			t.Errorf("worker input: %+v", in)
		}
		if answer := read(ctx, driverlab.DeviceRead{Topic: "other-device"}); !answer.Failed {
			t.Error("the worker read another topic")
		}
		answer := read(ctx, driverlab.DeviceRead{Topic: topic})
		if string(answer.Body) != payload {
			t.Errorf("worker got %q", answer.Body)
		}
		return driverlab.HardwareResult{Reads: 1, Readings: []driverlab.Reading{{Kind: "ev", PowerW: 420}},
			Metrics: []driverlab.Metric{{Name: "power_w", Value: 420}, {Name: "broker-password", Value: 1}, {Name: "bad\nname", Value: 2}},
			Logs:    []driverlab.LogLine{{Level: "info", Message: `token {"password":"hunter2"}`}, {Level: "info", Message: "signed in with broker-password"}},
			Error:   "last try used broker-password"}, nil
	}
	d := labStage(t, s, "a", "-- mqtt draft\n")
	test := labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Device: "garage", Topic: "zigbee2mqtt/front-door", Confirmed: true}
	if w, reply := labAgentCall(t, s, "a", test); w.Code != 400 || reply.Code != labInvalid {
		t.Fatalf("read another device's topic: %d %s", w.Code, w.Body)
	}
	test.Topic = "ftw/#"
	if w, _ := labAgentCall(t, s, "a", test); w.Code != 400 {
		t.Fatal(w.Body)
	}
	test.Topic = topic
	w, reply := labAgentCall(t, s, "a", test)
	if w.Code != 200 || reply.Test == nil || !reply.Test.Passed || reply.Test.Protocol != "mqtt" || len(reply.Test.Readings) != 1 ||
		reply.Test.Readings[0].PowerW != 420 || strings.Contains(w.Body.String(), "hunter2") || reply.State != "ready" ||
		strings.Contains(w.Body.String(), "broker-password") || strings.Contains(w.Body.String(), "bad\\nname") ||
		len(reply.Test.Metrics) != 1 || !strings.Contains(w.Body.String(), "signed in with ***") {
		t.Fatal(w.Body)
	}
	if len(broker.topics) != 1 || broker.topics[0] != topic {
		t.Fatalf("subscribed to %v", broker.topics)
	}
	// No fresh message: the test reports it rather than failing the call.
	wait := labMQTTWait
	labMQTTWait = 200 * time.Millisecond
	defer func() { labMQTTWait = wait }()
	w, reply = labAgentCall(t, s, "a", test)
	if w.Code != 200 || reply.Test == nil || reply.Test.Passed || reply.Test.Problem != "no_message" {
		t.Fatal(w.Body)
	}
}

func TestDriverLabHTTPReadsStayOnTheDevicesHosts(t *testing.T) {
	hits := 0
	device := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Method != "GET" || r.URL.Path != "/power" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"power":731}`)
	}))
	defer device.Close()
	client := device.Client()
	approved := []string{device.URL + "/power"}
	for _, denied := range []string{device.URL + "/mode", device.URL + "/power?other=1"} {
		if answer := trialHTTPRead(context.Background(), client, approved, driverlab.DeviceRead{URL: denied}); !answer.Failed {
			t.Fatalf("read a URL the assistant did not name: %s", denied)
		}
	}
	got := trialHTTPRead(context.Background(), client, approved, driverlab.DeviceRead{URL: approved[0]})
	if got.Failed || hits != 1 || !bytes.Contains(got.Body, []byte("731")) {
		t.Fatalf("HTTP read did not return the actual server response: %+v, %d", got, hits)
	}

	s, cfg := setupTestServer(t)
	cfg.Drivers = []config.Driver{{Name: "inverter", Config: map[string]any{"host": "192.168.1.20"},
		Capabilities: config.Capabilities{HTTP: &config.HTTPCapability{AllowedHosts: []string{"192.168.1.20"}}}}}
	s.driverLab.supported = true
	d := labStage(t, s, "a", "-- http draft\n")
	for _, urls := range [][]string{nil, {"http://192.168.1.21/power"}, {"http://user:pw@192.168.1.20/power"}} {
		w, reply := labAgentCall(t, s, "a", labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Device: "inverter", ReadURLs: urls, Confirmed: true})
		if w.Code != 400 || reply.Code != labInvalid {
			t.Fatalf("%v: %d %s", urls, w.Code, w.Body)
		}
	}
}

func TestDriverLabSavesANewDriverWithoutTouchingADevice(t *testing.T) {
	s, _, user, cfg := draftServer(t)
	const source = `
DRIVER = {
  id = "my_local_meter",
  version = "1.0.0",
}
function driver_poll() return 5000 end
`
	d := labStage(t, s, "a", source)
	save := labRequest{Action: "save", ID: d.ID, SHA256: d.SHA256, Confirmed: true}
	w, _ := labAgentCall(t, s, "a", save)
	if w.Code != 201 {
		t.Fatal(w.Body)
	}
	saved, err := os.ReadFile(filepath.Join(user, "my_local_meter.lua"))
	if err != nil || string(saved) != source || len(cfg.Drivers) != 1 || runningLua(cfg) == filepath.Join(user, "my_local_meter.lua") {
		t.Fatalf("new source changed the running device: %+v, %v", cfg.Drivers, err)
	}
	if w, reply := labAgentCall(t, s, "a", save); w.Code != 409 || reply.Code != labInvalid {
		t.Fatal(w.Body)
	}
	existing := labStage(t, s, "a", draftLua)
	if w, _ := labAgentCall(t, s, "a", labRequest{Action: "save", ID: existing.ID, SHA256: existing.SHA256, Confirmed: true}); w.Code != 409 {
		t.Fatalf("saved over an existing driver ID: %s", w.Body)
	}
}

func TestDriverLabRealWorkerReportsLuaErrors(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux child limits")
	}
	s, cfg := setupTestServer(t)
	cfg.Drivers = []config.Driver{{Name: "meter", Modbus: &config.ModbusConfig{Host: "192.168.0.10"}}}
	s.deps.DriverModbusFactory = func(string, *config.ModbusConfig) (drivers.ModbusCap, error) {
		return labModbus{t: t}, nil
	}
	source := "function driver_init()\n  host.log(\"info\", \"Authorization: Bearer abc.def\")\nend\n" +
		"function driver_poll()\n  local r = host.modbus_read(123, 1, \"holding\")\n  error(\"bad scale \" .. r[1])\nend\n"
	d := labStage(t, s, "a", source)
	w, reply := labAgentCall(t, s, "a", labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Device: "meter", Confirmed: true})
	if w.Code != 200 || reply.Test == nil || reply.Test.Passed || reply.Test.Problem != "poll" || reply.Test.Line != 6 ||
		!strings.Contains(reply.Test.Error, "bad scale 731") || reply.Test.DeviceReads != 1 || len(reply.Test.Logs) != 1 ||
		strings.Contains(w.Body.String(), "abc.def") {
		t.Fatal(w.Body)
	}
}

// labModbus answers 731 at register 123 and refuses every write.
type labModbus struct{ t *testing.T }

func (m labModbus) Read(addr, count uint16, kind int32) ([]uint16, error) {
	if addr != 123 || count != 1 || kind != drivers.ModbusHolding {
		return nil, errors.New("no such register")
	}
	return []uint16{731}, nil
}
func (m labModbus) WriteSingle(uint16, uint16) error {
	m.t.Error("draft wrote a register")
	return errors.New("refused")
}
func (m labModbus) WriteMulti(uint16, []uint16) error {
	m.t.Error("draft wrote registers")
	return errors.New("refused")
}
func (m labModbus) Close() error { return nil }

func TestDriverLabWorkerFailureSaysWhatHappened(t *testing.T) {
	s, cfg := setupTestServer(t)
	cfg.Drivers = []config.Driver{{Name: "garage", MQTT: &config.MQTTConfig{Host: "core-mosquitto", Port: 1883},
		Config: map[string]any{"state_topic": "ftw/garage/state"}}}
	s.deps.DriverMQTTFactory = func(string, *config.MQTTConfig) (drivers.MQTTCap, error) {
		return &labTestBroker{samples: []drivers.MQTTMessage{{Topic: "ftw/garage/state", Payload: "{}"}}}, nil
	}
	s.driverLab.supported = true
	d := labStage(t, s, "a", "-- mqtt draft\n")
	test := labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Device: "garage", Topic: "ftw/garage/state", Confirmed: true}
	for _, c := range []struct {
		err    error
		status int
		says   string
	}{
		{context.DeadlineExceeded, http.StatusGatewayTimeout, "did not finish within"},
		{errors.New("hardware test ended without a complete result: worker signal: killed"), http.StatusBadGateway, "stopped before it gave a result"},
	} {
		s.driverLab.hardware = func(context.Context, driverlab.HardwareInput, func(context.Context, driverlab.DeviceRead) driverlab.DeviceAnswer) (driverlab.HardwareResult, error) {
			return driverlab.HardwareResult{}, c.err
		}
		w, reply := labAgentCall(t, s, "a", test)
		if w.Code != c.status || reply.Code != labFailed || !strings.Contains(w.Body.String(), c.says) || !strings.Contains(w.Body.String(), "Try once more") {
			t.Fatalf("%v: %d %s", c.err, w.Code, w.Body)
		}
	}
}
