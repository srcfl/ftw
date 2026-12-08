package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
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

type testReadModbus struct{ t *testing.T }

func (m testReadModbus) Read(addr, count uint16, kind int32) ([]uint16, error) {
	if addr != 123 || count != 1 || kind != drivers.ModbusHolding {
		m.t.Errorf("unexpected device read: %d %d %d", addr, count, kind)
	}
	return []uint16{731}, nil
}
func (m testReadModbus) WriteSingle(uint16, uint16) error {
	m.t.Error("draft wrote a register")
	return nil
}
func (m testReadModbus) WriteMulti(uint16, []uint16) error {
	m.t.Error("draft wrote registers")
	return nil
}
func (m testReadModbus) Close() error { return nil }

func TestDriverLabModbusReviewRunsTheApprovedLua(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux child limits")
	}
	s, cfg := setupTestServer(t)
	s.deps.Agents = newStubAgents("home")
	cfg.Drivers = []config.Driver{{Name: "meter", Modbus: &config.ModbusConfig{Host: "192.168.0.10"}}}
	s.deps.DriverModbusFactory = func(_ string, c *config.ModbusConfig) (drivers.ModbusCap, error) {
		if c.Host != "192.168.0.10" {
			t.Error("did not use the locally approved device")
		}
		return testReadModbus{t}, nil
	}
	const source = `
DRIVER = {
  id = "new_meter",
}
function driver_init()
  assert(host.modbus_write(999, 1))
end
function driver_poll()
  local data = assert(host.modbus_read(123, 1, "holding"))
  host.emit_metric("reading_w", data[1], "W")
end
`
	w, d := labAgentCall(t, s, "assistant-a", labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source}, protocol.ScopeSetupWrite)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	w, _ = labAgentCall(t, s, "assistant-a", labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256}, protocol.ScopeSetupWrite)
	if w.Code != 403 {
		t.Fatal(w.Body)
	}
	w, _ = labOwnerCall(t, s, labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Target: "meter", Followups: true})
	if w.Code != 202 {
		t.Fatal(w.Body)
	}
	for stop := time.Now().Add(5 * time.Second); time.Now().Before(stop); time.Sleep(10 * time.Millisecond) {
		w, result := labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: d.ID}, protocol.ScopeSetupWrite)
		if result.State == "testing" {
			continue
		}
		if result.State != "passed" || result.Probe == nil || result.Probe.Runtime != "ftw_lua" ||
			result.Probe.Input != "live_modbus" || result.Probe.DeviceReads != 1 ||
			len(result.Probe.Metrics) != 1 || result.Probe.Metrics[0].Value != 731 || strings.Contains(w.Body.String(), "192.168.") {
			t.Fatal(w.Body)
		}
		return
	}
	t.Fatal("hardware test did not finish")
}

func TestDriverLabHTTPReadsRequireTheExactApprovedURL(t *testing.T) {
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
			t.Fatalf("read a URL the owner did not approve: %s", denied)
		}
	}
	got := trialHTTPRead(context.Background(), client, approved, driverlab.DeviceRead{URL: approved[0]})
	if got.Failed || hits != 1 || !bytes.Contains(got.Body, []byte("731")) {
		t.Fatalf("HTTP read did not return the actual server response: %+v, %d", got, hits)
	}
}

func TestDriverLabTemporaryTrialReportsOnlyTheRunningDraft(t *testing.T) {
	s, bundled, _, _ := draftServer(t)
	tel := telemetry.NewStore()
	s.deps.Registry = drivers.NewRegistry(tel)
	s.deps.Tel = tel
	s.deps.Agents = newStubAgents("home")
	t.Cleanup(s.deps.Registry.ShutdownAll)
	const source = `
DRIVER = {
  id = "demo",
}
function driver_init() host.set_poll_interval(100) end
function driver_poll() host.emit_metric("trial_power", 923, "W") return 100 end
`
	w, d := labAgentCall(t, s, "assistant-a", labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source}, protocol.ScopeSetupWrite)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	body, err := json.Marshal(map[string]any{
		"lua": source, "minutes": 5, "assistant_draft_id": d.ID, "assistant_sha256": d.SHA256, "assistant_target": "demo-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := ingressRequest(http.MethodPost, "/api/drivers/demo/draft")
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	WithHomeAssistantIngress(s.Handler()).ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	stop := time.Now().Add(5 * time.Second)
	for time.Now().Before(stop) {
		w, result := labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: d.ID}, protocol.ScopeSetupWrite)
		if result.Temporary != nil && result.Temporary.State == "observed" {
			if len(result.Temporary.Metrics) != 1 || result.Temporary.Metrics[0].Value != 923 ||
				strings.Contains(w.Body.String(), "demo-1") {
				t.Fatal(w.Body)
			}
			s.expireDraft("demo.lua")
			w, result = labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: d.ID}, protocol.ScopeSetupWrite)
			if result.Temporary == nil || result.Temporary.State != "ended" || len(result.Temporary.Metrics) != 0 ||
				runningLua(s.deps.Cfg) != filepath.Join(bundled, "demo.lua") {
				t.Fatal(w.Body)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no fresh measurement from the temporary Lua source")
}

func TestAssistantTrialKeepsTheOriginalReadOnlyPolicy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pump.lua")
	base := filepath.Join(t.TempDir(), "pump.lua")
	code := "local version = 2\n"
	if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	records := filepath.Join(dir, draftDirName)
	if err := os.Mkdir(records, 0o700); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(draftRecord{
		Filename: "pump.lua", OriginalLua: base, TrialTarget: "heat-pump",
		TrialSHA: labDigest(code), ExpiresAtMS: time.Now().Add(time.Minute).UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(records, "pump.lua.json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
	original := &drivers.RuntimePolicy{ReadOnly: true, Permissions: map[string]bool{"http.get": true}}
	resolve := AssistantTrialPolicy(dir, func(d config.Driver) (*drivers.RuntimePolicy, error) {
		if d.Lua != base {
			t.Errorf("policy came from a different driver: %s", d.Lua)
		}
		return original, nil
	})
	got, err := resolve(config.Driver{Name: "heat-pump", Lua: path})
	if err != nil || got == nil || !got.ReadOnly || got.Permissions["http.put"] || !got.Permissions["http.get"] ||
		got.ArtifactSHA256 != labDigest(code) {
		t.Fatalf("unexpected trial policy: %+v, %v", got, err)
	}
	if _, err := resolve(config.Driver{Name: "other-pump", Lua: path}); err == nil {
		t.Fatal("a different device inherited the trial")
	}
	if err := os.WriteFile(path, []byte("different source"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(config.Driver{Name: "heat-pump", Lua: path}); err == nil {
		t.Fatal("unreviewed bytes inherited the trial")
	}
}

func TestDriverLabSavesNewSourceWithoutReplacingAnExistingDriver(t *testing.T) {
	s, _, user, cfg := draftServer(t)
	s.deps.Agents = newStubAgents("home")
	const source = `
DRIVER = {
  id = "my_local_meter",
  version = "1.0.0",
}
function driver_poll() return 5000 end
`
	w, d := labAgentCall(t, s, "assistant-a", labRequest{Action: "stage", SHA256: labDigest(source), Size: len(source), Chunk: source}, protocol.ScopeSetupWrite)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	save := labRequest{Action: "save_local", ID: d.ID, SHA256: d.SHA256}
	w, _ = labAgentCall(t, s, "assistant-a", save, protocol.ScopeSetupWrite)
	if w.Code != 400 {
		t.Fatal(w.Body)
	}
	w, _ = labOwnerCall(t, s, save)
	if w.Code != 201 {
		t.Fatal(w.Body)
	}
	saved, err := os.ReadFile(filepath.Join(user, "my_local_meter.lua"))
	if err != nil || string(saved) != source || len(cfg.Drivers) != 1 || cfg.Drivers[0].Name != "demo-1" {
		t.Fatalf("new source changed the running device: %+v, %v", cfg.Drivers, err)
	}
	w, _ = labOwnerCall(t, s, save)
	if w.Code != 409 {
		t.Fatal(w.Body)
	}
}
