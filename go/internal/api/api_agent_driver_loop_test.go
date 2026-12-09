package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// loopServer is draftServer with a Modbus device, live telemetry and a log
// ring, so a trial is judged on what the device's VM really reports.
func loopServer(t *testing.T) (*Server, string, string, *config.Config) {
	t.Helper()
	s, bundled, user, cfg := draftServer(t)
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	reg.ModbusFactory = func(string, *config.ModbusConfig) (drivers.ModbusCap, error) { return labModbus{t: t}, nil }
	t.Cleanup(reg.ShutdownAll)
	s.deps.Registry, s.deps.Tel = reg, tel
	s.deps.DriverModbusFactory = reg.ModbusFactory
	s.deps.Agents = newStubAgents("home")
	s.deps.LogRing = telemetry.NewLogRing()
	previous := slog.Default()
	slog.SetDefault(slog.New(telemetry.NewLogHandler(slog.NewTextHandler(io.Discard, nil), s.deps.LogRing)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	cfg.Drivers[0].Modbus = &config.ModbusConfig{Host: "192.168.0.10", Port: 502}
	return s, bundled, user, cfg
}

func loopDriver(version, initLog string, emit bool) string {
	poll := "function driver_poll()\n  return 100\nend\n"
	if emit {
		poll = "function driver_poll()\n  local r = assert(host.modbus_read(123, 1, \"holding\"))\n" +
			"  host.emit_metric(\"reading_w\", r[1], \"W\")\n  return 100\nend\n"
	}
	return "DRIVER = {\n  id = \"demo\",\n  version = \"" + version + "\",\n  protocols = { \"modbus\" },\n}\n" +
		"function driver_init()\n  host.set_poll_interval(100)\n  host.log(\"info\", \"" + initLog + "\")\nend\n" + poll
}

func waitTrial(t *testing.T, s *Server, owner, id string, done func(labReply) bool) labReply {
	t.Helper()
	var reply labReply
	for stop := time.Now().Add(5 * time.Second); time.Now().Before(stop); time.Sleep(20 * time.Millisecond) {
		_, reply = labAgentCall(t, s, owner, labRequest{Action: "status", ID: id})
		if reply.Trial != nil && done(reply) {
			return reply
		}
	}
	t.Fatalf("trial never reached the expected state: %s", reply.Raw)
	return reply
}

// The whole loop through the setup entry Cloud uses: read the running
// source, stage a fix, test it, run it on the device, watch it, keep it.
func TestAssistantClosesTheDriverLoop(t *testing.T) {
	s, bundled, user, cfg := loopServer(t)

	w, current := labAgentCall(t, s, "assistant-a", labRequest{Action: "source", Device: "demo-1"})
	if w.Code != 200 || current.Version != "1.0.0" || current.Origin != "bundled" {
		t.Fatal(w.Body)
	}
	fix := loopDriver("1.0.0-fix", "demo: assistant fix loaded", true)
	d := labStage(t, s, "assistant-a", fix)

	w, tested := labAgentCall(t, s, "assistant-a", labRequest{Action: "test", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true})
	if runtime.GOOS == "linux" {
		if w.Code != 200 || tested.Test == nil || !tested.Test.Passed || tested.Test.DeviceReads == 0 ||
			tested.Test.Metrics[0].Value != 731 || !strings.Contains(w.Body.String(), "assistant fix loaded") ||
			strings.Contains(w.Body.String(), "192.168.") {
			t.Fatal(w.Body)
		}
	} else if w.Code != http.StatusUnprocessableEntity || tested.Code != labUnsupported {
		t.Fatal(w.Body)
	}

	// Keep needs evidence; a trial that has not started has none.
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 404 || reply.Code != labNotFound {
		t.Fatal(w.Body)
	}
	w, started := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Minutes: 5, Confirmed: true})
	if w.Code != 200 || started.Trial == nil || started.Trial.Device != "demo-1" ||
		started.Trial.ExpiresMS-started.Trial.StartedMS < (5*time.Minute-time.Second).Milliseconds() {
		t.Fatal(w.Body)
	}
	observed := waitTrial(t, s, "assistant-a", d.ID, func(r labReply) bool {
		return r.Trial.State == "observed" && strings.Contains(r.Raw, "demo: assistant fix loaded")
	})
	if len(observed.Trial.Metrics) != 1 || observed.Trial.Metrics[0].Value != 731 || strings.Contains(observed.Raw, "192.168.") {
		t.Fatal(observed.Raw)
	}
	if w, source := labAgentCall(t, s, "assistant-a", labRequest{Action: "source", Device: "demo-1"}); w.Code != 200 ||
		source.SHA256 != d.SHA256 || !strings.Contains(source.Raw, `"trial_running":true`) {
		t.Fatal(w.Body)
	}

	w, kept := labAgentCall(t, s, "assistant-a", labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true})
	if w.Code != 200 || kept.Trial == nil || kept.Trial.State != "kept" {
		t.Fatal(w.Body)
	}
	// A kept file outlives the trial clock and a restart.
	s.expireDraft("demo.lua")
	s.RevertDraftsOnStart()
	if raw, err := os.ReadFile(filepath.Join(user, "demo.lua")); err != nil || string(raw) != fix ||
		runningLua(cfg) != filepath.Join(user, "demo.lua") || fileExists(filepath.Join(user, draftDirName, "demo.lua.json")) {
		t.Fatalf("the kept driver did not stay: %v", err)
	}
	saved := config.UserDriversDirOverride
	config.UserDriversDirOverride = user
	defer func() { config.UserDriversDirOverride = saved }()
	reloaded := &config.Config{Drivers: []config.Driver{{Name: "demo-1", Lua: "drivers/demo.lua"}}}
	reloaded.ResolveDriverPaths(bundled)
	if reloaded.Drivers[0].Lua != filepath.Join(user, "demo.lua") {
		t.Fatalf("a restart would load %s", reloaded.Drivers[0].Lua)
	}
	w, now := labAgentCall(t, s, "assistant-a", labRequest{Action: "source", Device: "demo-1"})
	if w.Code != 200 || now.Version != "1.0.0-fix" || now.Origin != "local" || strings.Contains(now.Raw, `"trial_running":true`) {
		t.Fatal(w.Body)
	}
}

func TestAssistantTrialEndsOnRevertAndExpiry(t *testing.T) {
	s, bundled, _, cfg := loopServer(t)
	original := filepath.Join(bundled, "demo.lua")
	d := labStage(t, s, "assistant-a", loopDriver("1.0.1", "first", true))
	trial := labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}
	if w, _ := labAgentCall(t, s, "assistant-a", trial); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w, reply := labAgentCall(t, s, "assistant-b", labRequest{Action: "revert", Device: "demo-1", Confirmed: true}); w.Code != 404 || reply.Code != labNotFound {
		t.Fatalf("another assistant ended the trial: %s", w.Body)
	}
	other := labStage(t, s, "assistant-b", loopDriver("1.0.2", "other", true))
	if w, reply := labAgentCall(t, s, "assistant-b", labRequest{Action: "trial", ID: other.ID, SHA256: other.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 409 || reply.Code != labBusy {
		t.Fatalf("a second assistant replaced the trial: %s", w.Body)
	}
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "discard", ID: d.ID}); w.Code != 409 {
		t.Fatalf("discarded a draft whose trial runs: %s", w.Body)
	}
	w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "revert", Device: "demo-1", Confirmed: true})
	if w.Code != 200 || runningLua(cfg) != original {
		t.Fatal(w.Body)
	}
	if _, reply = labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: d.ID}); reply.Trial == nil || reply.Trial.State != "ended" || len(reply.Trial.Logs) != 0 {
		t.Fatal(reply.Raw)
	}

	if w, _ := labAgentCall(t, s, "assistant-a", trial); w.Code != 200 {
		t.Fatal(w.Body)
	}
	s.expireDraft("demo.lua")
	if _, reply = labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: d.ID}); reply.Trial.State != "ended" || runningLua(cfg) != original {
		t.Fatal(reply.Raw)
	}
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code == 200 || reply.Code == "" {
		t.Fatalf("kept an ended trial: %s", w.Body)
	}
}

func TestAssistantReplacesItsOwnTrialInOneStep(t *testing.T) {
	s, bundled, user, cfg := loopServer(t)
	first := labStage(t, s, "assistant-a", loopDriver("1.0.1", "first", true))
	second := labStage(t, s, "assistant-a", loopDriver("1.0.2", "second", true))
	third := labStage(t, s, "assistant-a", loopDriver("1.0.3", "third", true))
	trial := func(d labReply, minutes int) (*httptest.ResponseRecorder, labReply) {
		return labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Minutes: minutes, Confirmed: true})
	}
	w, started := trial(first, 5)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	firstExpiry := started.Trial.ExpiresMS
	// The same draft again would only restart its clock.
	if w, reply := trial(first, 60); w.Code != 409 || reply.Code != labBusy {
		t.Fatalf("re-trial of the running draft: %s", w.Body)
	}
	// A shorter replacement ends sooner.
	w, replaced := trial(second, 2)
	if w.Code != 200 || replaced.Trial.ExpiresMS >= firstExpiry {
		t.Fatal(w.Body)
	}
	// The first trial's timer may already wait for the lock; it must not end
	// the trial that replaced it.
	s.expireDraftArmed("demo.lua", firstExpiry)
	waitTrial(t, s, "assistant-a", second.ID, func(r labReply) bool { return r.Trial.State == "observed" })
	if _, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: first.ID}); reply.Trial.State != "ended" {
		t.Fatalf("the replaced trial still claims the device: %s", reply.Raw)
	}
	// A replacement never moves the deadline later.
	if w, reply := trial(third, 60); w.Code != 200 || reply.Trial.ExpiresMS != replaced.Trial.ExpiresMS {
		t.Fatalf("a replacement extended the trial: %s", w.Body)
	}
	// Reverting goes back to the driver from before every trial, and needs
	// no confirmation.
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "revert", Device: "demo-1"}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if runningLua(cfg) != filepath.Join(bundled, "demo.lua") || fileExists(filepath.Join(user, "demo.lua")) {
		t.Fatal("a replaced trial became the original")
	}
	// A draft may not grant itself more than the driver it replaces.
	wider := labStage(t, s, "assistant-a", strings.Replace(loopDriver("1.0.3", "wide", true), `protocols = { "modbus" }`, `protocols = { "modbus", "mqtt" }`, 1))
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: wider.ID, SHA256: wider.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 422 || reply.Code != labInvalid {
		t.Fatal(w.Body)
	}
}

func TestAssistantKeepNeedsReadingsButTheOwnerDecides(t *testing.T) {
	s, _, user, _ := loopServer(t)
	quiet := loopDriver("1.0.1", "quiet", false)
	d := labStage(t, s, "assistant-a", quiet)
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	waitTrial(t, s, "assistant-a", d.ID, func(r labReply) bool { return r.Trial.State == "running" })
	keep := labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}
	if w, reply := labAgentCall(t, s, "assistant-a", keep); w.Code != 409 || reply.Code != labTrialNotObserved {
		t.Fatal(w.Body)
	}
	// The list carries no source; the owner reads it when they open one.
	w, list := labOwnerCall(t, s, labRequest{Action: "list"})
	if w.Code != 200 || len(list.Drafts) != 1 || list.Drafts[0].Source != "" || list.Drafts[0].Assistant != "assistant-a" ||
		list.Drafts[0].Trial == nil || list.Drafts[0].Trial.State != "running" {
		t.Fatal(w.Body)
	}
	var opened struct {
		Source string `json:"source"`
	}
	if w, _ := labOwnerCall(t, s, labRequest{Action: "source", ID: d.ID, SHA256: d.SHA256}); w.Code != 200 ||
		json.Unmarshal(w.Body.Bytes(), &opened) != nil || opened.Source != quiet {
		t.Fatal(w.Body)
	}
	if w, _ := labOwnerCall(t, s, labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if raw, err := os.ReadFile(filepath.Join(user, "demo.lua")); err != nil || string(raw) != quiet {
		t.Fatalf("owner keep: %v", err)
	}
}

// A normal draft over a running trial would save the trial as the original,
// and reverting it would make the trial permanent.
func TestADraftCannotStartOverARunningTrial(t *testing.T) {
	s, bundled, user, cfg := loopServer(t)
	d := labStage(t, s, "assistant-a", loopDriver("1.0.1", "trial", true))
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if code, body := postDraft(t, s, "demo", `{"lua":`+quote(draftLua)+`}`); code != 409 || !strings.Contains(toString(body["error"]), "Revert or keep") {
		t.Fatalf("draft over a trial: %d %v", code, body)
	}
	if code, body := postDraftAction(t, s, "demo", "revert"); code != 200 {
		t.Fatalf("revert: %d %v", code, body)
	}
	if runningLua(cfg) != filepath.Join(bundled, "demo.lua") || fileExists(filepath.Join(user, "demo.lua")) {
		t.Fatal("the trial survived its revert")
	}
	// The editor's Keep works for an assistant trial too.
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if code, body := postDraftAction(t, s, "demo", "keep"); code != 200 {
		t.Fatalf("keep: %d %v", code, body)
	}
	if !fileExists(filepath.Join(user, "demo.lua")) || fileExists(filepath.Join(user, draftDirName, "demo.lua.json")) {
		t.Fatal("owner keep did not make the trial permanent")
	}
}
