package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func readOnlyDriver(source string) string {
	return strings.Replace(source, `  protocols = { "modbus" },`, "  read_only = true,\n  protocols = { \"modbus\" },", 1)
}

// During a trial FTW holds a draft for a read-only driver to read-only. A
// kept local file is held to nothing, so only the owner may keep it.
func TestAssistantCannotKeepATrialOnAReadOnlyDriver(t *testing.T) {
	s, bundled, user, _ := loopServer(t)
	original := readOnlyDriver(loopDriver("1.0.0", "original", false))
	if err := os.WriteFile(filepath.Join(bundled, "demo.lua"), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	fix := readOnlyDriver(loopDriver("1.0.1", "fix", true))
	d := labStage(t, s, "assistant-a", fix)
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	waitTrial(t, s, "assistant-a", d.ID, func(r labReply) bool { return r.Trial.State == "observed" })
	w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true})
	if w.Code != 422 || reply.Code != labUnsupported || !strings.Contains(reply.Error, "owner decides") {
		t.Fatal(w.Body)
	}
	if _, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "status", ID: d.ID}); reply.Trial.State != "observed" {
		t.Fatalf("a refused keep ended the trial: %s", reply.Raw)
	}
	if w, _ := labOwnerCall(t, s, labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if raw, err := os.ReadFile(filepath.Join(user, "demo.lua")); err != nil || string(raw) != fix {
		t.Fatalf("owner keep: %v", err)
	}
}

// A fix to a local driver file kept before may be kept again when that file
// could write, and not when it could only read. This uses the trial policy
// production wires in, which reads the saved copy of a local original.
func TestAssistantCanKeepAFixToAWritableLocalDriver(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		s, _, user, cfg := loopServer(t)
		s.deps.Registry.RuntimePolicyResolver = AssistantTrialPolicy(user, func(config.Driver) (*drivers.RuntimePolicy, error) { return nil, nil })
		original, fix := loopDriver("1.0.0", "original", false), loopDriver("1.0.1", "fix", true)
		if readOnly {
			original, fix = readOnlyDriver(original), readOnlyDriver(fix)
		}
		local := filepath.Join(user, "demo.lua")
		if err := os.WriteFile(local, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.Drivers[0].Lua = local
		d := labStage(t, s, "assistant-a", fix)
		if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 200 {
			t.Fatal(w.Body)
		}
		waitTrial(t, s, "assistant-a", d.ID, func(r labReply) bool { return r.Trial.State == "observed" })
		w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "keep", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true})
		if readOnly {
			if w.Code != 422 || reply.Code != labUnsupported {
				t.Fatalf("read-only local driver: %s", w.Body)
			}
			continue
		}
		if w.Code != 200 {
			t.Fatalf("writable local driver: %s", w.Body)
		}
		if raw, err := os.ReadFile(local); err != nil || string(raw) != fix {
			t.Fatalf("kept file: %v", err)
		}
	}
}

// A signed driver runs under a runtime policy, which is read-only. A policy
// that cannot be read counts as one.
func TestARuntimePolicyMakesTheOriginalReadOnly(t *testing.T) {
	s, bundled, _, cfg := loopServer(t)
	target := cfg.Drivers[0]
	running := draftRecord{OriginalLua: filepath.Join(bundled, "demo.lua")}
	if s.labRestricted(target, running) {
		t.Fatal("a writable bundled driver counted as read-only")
	}
	for name, resolver := range map[string]func(config.Driver) (*drivers.RuntimePolicy, error){
		"policy": func(d config.Driver) (*drivers.RuntimePolicy, error) {
			if d.Lua != running.OriginalLua {
				t.Errorf("policy asked for %s", d.Lua)
			}
			return &drivers.RuntimePolicy{ReadOnly: true}, nil
		},
		"error": func(config.Driver) (*drivers.RuntimePolicy, error) { return nil, errors.New("bad signature") },
	} {
		s.deps.Registry.RuntimePolicyResolver = resolver
		if !s.labRestricted(target, running) {
			t.Errorf("%s: an assistant could keep a driver held to read-only", name)
		}
	}
}

// The catalog reads DRIVER with regular expressions; the VM runs it. A
// source where the two could differ never reaches a device or a file.
func TestATrialAndASaveRefuseADecoyDriverTable(t *testing.T) {
	s, bundled, _, _ := loopServer(t)
	if err := os.WriteFile(filepath.Join(bundled, "demo.lua"), []byte(readOnlyDriver(loopDriver("1.0.0", "original", false))), 0o644); err != nil {
		t.Fatal(err)
	}
	writable := loopDriver("1.0.1", "writable", true)
	decoy := writable + "--[[\n" + readOnlyDriver(loopDriver("1.0.1", "decoy", false)) + "]]\n"
	d := labStage(t, s, "assistant-a", decoy)
	w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true})
	if w.Code != 422 || reply.Code != labInvalid || !strings.Contains(reply.Error, "DRIVER") {
		t.Fatal(w.Body)
	}
	changes := readOnlyDriver(loopDriver("1.0.1", "changes", true)) + "function driver_command() DRIVER.read_only = false end\n"
	d = labStage(t, s, "assistant-a", changes)
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 422 || reply.Code != labInvalid {
		t.Fatal(w.Body)
	}
	saved := "DRIVER = {\n  id = \"new_meter\",\n  version = \"1.0.0\",\n}\n--[[\nDRIVER = {\n  id = \"new_meter\",\n  read_only = true,\n}\n]]\n"
	d = labStage(t, s, "assistant-a", saved)
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "save", ID: d.ID, SHA256: d.SHA256, Confirmed: true}); w.Code != 422 || reply.Code != labInvalid {
		t.Fatal(w.Body)
	}
}

func TestATrialMayNotWidenControlsSensorsOrHostAPI(t *testing.T) {
	min := 0.0
	max := 10.0
	control := drivers.CatalogControl{ID: "offset", Input: drivers.CatalogControlInput{Type: "number", Min: &min, Max: &max}}
	current := drivers.CatalogEntry{HostAPIMin: 1, HostAPIMax: 2, Controls: []drivers.CatalogControl{control},
		Sensors: []drivers.CatalogSensor{{Metric: "flow_c", Asset: "space_heating"}}, Replaces: []string{"old"}}
	if err := validateTrialDeclarations(current, current); err != nil {
		t.Fatal(err)
	}
	wider := 20.0
	for name, change := range map[string]func(*drivers.CatalogEntry){
		"changed control": func(e *drivers.CatalogEntry) {
			changed := control
			changed.Input.Max = &wider
			e.Controls = []drivers.CatalogControl{changed}
		},
		"new control": func(e *drivers.CatalogEntry) { e.Controls = append(e.Controls, drivers.CatalogControl{ID: "mode"}) },
		"new sensor": func(e *drivers.CatalogEntry) {
			e.Sensors = append(e.Sensors, drivers.CatalogSensor{Metric: "x", Asset: "dhw"})
		},
		"telemetry wake": func(e *drivers.CatalogEntry) { e.TelemetryWake = true },
		"replaces":       func(e *drivers.CatalogEntry) { e.Replaces = []string{"other"} },
		"host api max":   func(e *drivers.CatalogEntry) { e.HostAPIMax = 3 },
		"host api min":   func(e *drivers.CatalogEntry) { e.HostAPIMin = 0 },
	} {
		candidate := current
		candidate.Controls = append([]drivers.CatalogControl(nil), current.Controls...)
		candidate.Sensors = append([]drivers.CatalogSensor(nil), current.Sensors...)
		change(&candidate)
		if validateTrialDeclarations(candidate, current) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A trial runs with the device's real config. Its logs, last error and
// metric names reach the assistant without the config's secrets, even when
// the draft drops the declaration that marks one.
func TestTrialEvidenceHidesTheDevicesSecrets(t *testing.T) {
	s, bundled, _, cfg := loopServer(t)
	original := strings.Replace(loopDriver("1.0.0", "original", false), `  protocols = { "modbus" },`,
		"  protocols = { \"modbus\" },\n  config_secrets = { \"pin\" },", 1)
	if err := os.WriteFile(filepath.Join(bundled, "demo.lua"), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.Drivers[0].Config = map[string]any{"password": "hunter2-secret", "pin": "pin-xyzzy", "label": "garage"}
	draft := "DRIVER = {\n  id = \"demo\",\n  version = \"1.0.1\",\n  protocols = { \"modbus\" },\n}\n" +
		"local cfg\nlocal failed = false\n" +
		"function driver_init(config)\n  cfg = config\n  host.set_poll_interval(100)\n" +
		"  host.log(\"info\", \"signing in \" .. config.label .. \" with \" .. config.password .. \" and \" .. config.pin)\nend\n" +
		"function driver_poll()\n  if not failed then\n    failed = true\n    error(\"refused \" .. cfg.password)\n  end\n" +
		"  local r = assert(host.modbus_read(123, 1, \"holding\"))\n  host.emit_metric(\"reading_w\", r[1], \"W\")\n  host.emit_metric(\"pin_\" .. cfg.pin, 1, \"\")\n  return 100\nend\n"
	d := labStage(t, s, "assistant-a", draft)
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	reply := waitTrial(t, s, "assistant-a", d.ID, func(r labReply) bool {
		return r.Trial.State == "observed" && r.Trial.LastError != "" && strings.Contains(r.Raw, "signing in")
	})
	if strings.Contains(reply.Raw, "hunter2") || strings.Contains(reply.Raw, "xyzzy") || !strings.Contains(reply.Raw, "garage") ||
		!strings.Contains(reply.Trial.LastError, "refused ***") || len(reply.Trial.Metrics) != 1 {
		t.Fatal(reply.Raw)
	}
}

func TestATrialNeedsADriverFileRevertCanFind(t *testing.T) {
	s, bundled, user, cfg := loopServer(t)
	// A stale config that still points at the bundled copy while a local
	// override shadows it: revert would put back the override, not this.
	raw, _ := os.ReadFile(filepath.Join(bundled, "demo.lua"))
	if err := os.WriteFile(filepath.Join(user, "demo.lua"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	d := labStage(t, s, "assistant-a", loopDriver("1.0.1", "fix", true))
	w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true})
	if w.Code != 422 || reply.Code != labUnsupported || runningLua(cfg) != filepath.Join(bundled, "demo.lua") {
		t.Fatal(w.Body)
	}
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "custom.lua"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.Drivers[0].Lua = filepath.Join(elsewhere, "custom.lua")
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 422 || reply.Code != labUnsupported {
		t.Fatal(w.Body)
	}
}

func writeDraftRecord(t *testing.T, s *Server, record draftRecord) {
	t.Helper()
	raw, _ := json.Marshal(record)
	if err := os.MkdirAll(s.draftDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	_, _, path := s.draftPaths(record.Filename)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A stray saved copy from an earlier draft never replaces a file that had
// no override.
func TestRevertRestoresOnlyWhatTheDraftSaved(t *testing.T) {
	s, _, _, _ := draftServer(t)
	live, original, record := s.draftPaths("demo.lua")
	writeDraftRecord(t, s, draftRecord{Filename: "demo.lua", HadOriginal: false})
	if err := os.WriteFile(live, []byte(draftLua), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("-- stale override\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reverted, err := s.revertDraft("demo.lua"); !reverted || err != nil {
		t.Fatal(reverted, err)
	}
	if fileExists(live) || fileExists(record) || fileExists(original) {
		t.Fatal("revert restored a stale copy or left the draft")
	}
}

// A restore that fails keeps the record, so the next revert or restart tries
// again instead of forgetting the draft.
func TestAFailedRestoreKeepsTheDraftRecord(t *testing.T) {
	s, _, _, _ := draftServer(t)
	live, original, record := s.draftPaths("demo.lua")
	writeDraftRecord(t, s, draftRecord{Filename: "demo.lua", HadOriginal: true})
	if err := os.WriteFile(original, []byte("-- operator override\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory in the file's place makes the rename fail, also as root.
	if err := os.MkdirAll(filepath.Join(live, "blocker"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := s.revertDraft("demo.lua"); err == nil {
		t.Fatal("a failed restore reported success")
	}
	if !fileExists(record) || !fileExists(original) {
		t.Fatal("a failed restore dropped the record or the saved original")
	}
	if err := os.RemoveAll(live); err != nil {
		t.Fatal(err)
	}
	if reverted, err := s.revertDraft("demo.lua"); !reverted || err != nil {
		t.Fatal(reverted, err)
	}
	if raw, err := os.ReadFile(live); err != nil || string(raw) != "-- operator override\n" || fileExists(record) {
		t.Fatalf("retry: %v", err)
	}
}

func TestMQTTTestTopicsStayOnTheDevicesOwn(t *testing.T) {
	device := func(values map[string]any) config.Driver { return config.Driver{Config: values} }
	for _, tc := range []struct {
		config  map[string]any
		topic   string
		allowed bool
	}{
		{map[string]any{"state_topic": "ftw/garage/state"}, "ftw/garage/state", true},
		{map[string]any{"state_topic": "ftw/garage/state"}, "ftw/garage/state/extra", false},
		{map[string]any{"state_topic": "ftw/garage/state"}, "ftw/other", false},
		{map[string]any{"state_topic": "ftw"}, "ftw/other-device/state", false},
		{map[string]any{"base_topic": "panasonic_heat_pump"}, "panasonic_heat_pump/main/Heat_Power", true},
		{map[string]any{"topic_prefix": "teslamate/cars/1/"}, "teslamate/cars/1/battery_level", true},
		{map[string]any{"base_topic": "panasonic_heat_pump"}, "panasonic_heat_pumpx/main", false},
		{map[string]any{"power_topic": "meter/+/power"}, "meter/a/power", true},
		{map[string]any{"power_topic": "meter/#"}, "meter/a/b", true},
		{map[string]any{"power_topic": "#"}, "anything", false},
		{map[string]any{"power_topic": "+/power"}, "other/power", false},
		{map[string]any{"name": "ftw/garage/state"}, "ftw/garage/state", false},
	} {
		if got := labTopicAllowed(device(tc.config), tc.topic); got != tc.allowed {
			t.Errorf("%v %s: %v", tc.config, tc.topic, got)
		}
	}
}

func TestHTTPTestURLsUseTheConfiguredPort(t *testing.T) {
	target := config.Driver{Config: map[string]any{"url": "http://192.168.1.20:8080/api"},
		Capabilities: config.Capabilities{HTTP: &config.HTTPCapability{AllowedHosts: []string{"192.168.1.20"}}}}
	if _, err := approvedTrialURLs(target, []string{"http://192.168.1.20:8080/power"}); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []string{"http://192.168.1.20/power", "http://192.168.1.20:22/", "https://192.168.1.20/power"} {
		if _, err := approvedTrialURLs(target, []string{denied}); err == nil {
			t.Errorf("%s: accepted", denied)
		}
	}
	// A host without a port means the scheme's own port, or the one the
	// driver documents, never any port.
	target.Config = map[string]any{"host": "192.168.1.20"}
	for _, allowed := range []string{"http://192.168.1.20/power", "http://192.168.1.20:80/power", "https://192.168.1.20/power"} {
		if _, err := approvedTrialURLs(target, []string{allowed}); err != nil {
			t.Errorf("%s: %v", allowed, err)
		}
	}
	for _, denied := range []string{"http://192.168.1.20:8443/power", "http://192.168.1.20:22/", "https://192.168.1.20:80/"} {
		if _, err := approvedTrialURLs(target, []string{denied}); err == nil {
			t.Errorf("%s: accepted without a configured port", denied)
		}
	}
	lua := filepath.Join(t.TempDir(), "box.lua")
	if err := os.WriteFile(lua, []byte("DRIVER = {\n  id = \"box\",\n  connection_defaults = { port = 8443 },\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target.Lua = lua
	if _, err := approvedTrialURLs(target, []string{"https://192.168.1.20:8443/power"}); err != nil {
		t.Fatal("the driver's documented port was refused:", err)
	}
	if _, err := approvedTrialURLs(target, []string{"http://192.168.1.20:8080/power"}); err == nil {
		t.Fatal("an undocumented port was accepted")
	}
}

// A local file shadows a bundled or channel file of the same name, so a new
// driver may not take one, whatever ID that file declares.
func TestASavedDriverMayNotShadowAnotherFile(t *testing.T) {
	s, bundled, user, _ := draftServer(t)
	writeSourceDriver(t, bundled, "meter_x.lua", "another_id", "1.0.0", "function driver_poll() return 1000 end\n")
	source := "DRIVER = {\n  id = \"meter_x\",\n  version = \"1.0.0\",\n}\nfunction driver_poll() return 5000 end\n"
	d := labStage(t, s, "a", source)
	w, reply := labAgentCall(t, s, "a", labRequest{Action: "save", ID: d.ID, SHA256: d.SHA256, Confirmed: true})
	if w.Code != 409 || reply.Code != labInvalid || fileExists(filepath.Join(user, "meter_x.lua")) {
		t.Fatal(w.Body)
	}
}

func shortDraftRetry(t *testing.T) {
	previous := draftRetry
	draftRetry = 20 * time.Millisecond
	t.Cleanup(func() { draftRetry = previous })
}

// waitGone waits for a retry to remove path, then for that retry to finish.
func waitGone(t *testing.T, s *Server, path string) {
	t.Helper()
	for stop := time.Now().Add(3 * time.Second); time.Now().Before(stop); time.Sleep(10 * time.Millisecond) {
		if !fileExists(path) {
			s.driverUpdateMu.Lock()
			s.driverUpdateMu.Unlock()
			return
		}
	}
	t.Fatalf("%s is still there", path)
}

func armed(s *Server, filename string) bool {
	s.drafts.mu.Lock()
	defer s.drafts.mu.Unlock()
	_, ok := s.drafts.timers[filename]
	return ok
}

// A revert that fails marks the trial ended, so it cannot be replaced or run
// on after a restart, and tries again until the file is back.
func TestAFailedRevertEndsTheTrialAndTriesAgain(t *testing.T) {
	shortDraftRetry(t)
	s, _, _, _ := loopServer(t)
	d := labStage(t, s, "assistant-a", loopDriver("1.0.1", "fix", true))
	if w, _ := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: d.ID, SHA256: d.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 200 {
		t.Fatal(w.Body)
	}
	live, _, record := s.draftPaths("demo.lua")
	// A full folder in the draft's place cannot be removed, also as root.
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(live, "blocker"), 0o750); err != nil {
		t.Fatal(err)
	}
	w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "revert", Device: "demo-1"})
	if w.Code != 502 || !strings.Contains(reply.Error, "tries again every minute") {
		t.Fatal(w.Body)
	}
	running, ok := readDraftRecord(record)
	if !ok || running.ExpiresAtMS > time.Now().UnixMilli() {
		t.Fatalf("the record does not say the trial ended: %+v", running)
	}
	other := labStage(t, s, "assistant-a", loopDriver("1.0.2", "other", true))
	if w, reply := labAgentCall(t, s, "assistant-a", labRequest{Action: "trial", ID: other.ID, SHA256: other.SHA256, Device: "demo-1", Confirmed: true}); w.Code != 409 || reply.Code != labBusy {
		t.Fatal("an ended trial was replaced:", w.Body.String())
	}
	if err := os.RemoveAll(live); err != nil {
		t.Fatal(err)
	}
	waitGone(t, s, record)
}

// The owner's Revert now retries the same way.
func TestTheOwnersFailedRevertTriesAgain(t *testing.T) {
	shortDraftRetry(t)
	srv, _, _, _ := draftServer(t)
	if code, body := postDraft(t, srv, "demo", `{"lua":`+quote(draftLua)+`,"minutes":5}`); code != 200 {
		t.Fatal(code, body)
	}
	live, _, record := srv.draftPaths("demo.lua")
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(live, "blocker"), 0o750); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/drivers/demo/draft/revert", nil)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, r)
	if rr.Code != 502 || !fileExists(record) || !armed(srv, "demo.lua") {
		t.Fatal(rr.Code, rr.Body.String())
	}
	if err := os.RemoveAll(live); err != nil {
		t.Fatal(err)
	}
	waitGone(t, srv, record)
}

// When the saved copy of the owner's own file is gone, removing the live
// file would lose their driver for good. The trial stays for the owner.
func TestALostOriginalLeavesTheTrialForTheOwner(t *testing.T) {
	shortDraftRetry(t)
	s, _, _, _ := draftServer(t)
	live, original, record := s.draftPaths("demo.lua")
	writeDraftRecord(t, s, draftRecord{Filename: "demo.lua", HadOriginal: true, ExpiresAtMS: time.Now().Add(time.Minute).UnixMilli()})
	if err := os.WriteFile(live, []byte(draftLua), 0o644); err != nil {
		t.Fatal(err)
	}
	err := s.endDraft(context.Background(), "demo.lua")
	if !errors.Is(err, errDraftNeedsOwner) || !strings.Contains(err.Error(), "your own demo.lua is missing") {
		t.Fatal(err)
	}
	if raw, readErr := os.ReadFile(live); readErr != nil || string(raw) != draftLua || !fileExists(record) || fileExists(original) {
		t.Fatal("the live file or the record went", readErr)
	}
	if armed(s, "demo.lua") {
		t.Fatal("a draft only the owner can settle was retried")
	}
}

// Start-up undoes a draft by its record's name, so a record that cannot be
// read still puts a saved original back. Without one, the draft waits for
// the owner. A revert that fails at start tries again.
func TestStartUpUndoesDraftsWithBrokenRecordsAndRetries(t *testing.T) {
	shortDraftRetry(t)
	s, _, _, _ := draftServer(t)
	live, original, record := s.draftPaths("demo.lua")
	if err := os.MkdirAll(s.draftDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(live, draftLua)
	write(original, "-- operator override\n")
	write(record, "{broken")
	s.RevertDraftsOnStart()
	if raw, err := os.ReadFile(live); err != nil || string(raw) != "-- operator override\n" || fileExists(record) || fileExists(original) {
		t.Fatal("a broken record kept the draft", err)
	}

	write(live, draftLua)
	write(record, "{broken")
	s.RevertDraftsOnStart()
	if raw, _ := os.ReadFile(live); string(raw) != draftLua || !fileExists(record) || armed(s, "demo.lua") {
		t.Fatal("a broken record without a saved copy was not left for the owner")
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}

	writeDraftRecord(t, s, draftRecord{Filename: "demo.lua", HadOriginal: true})
	write(original, "-- operator override\n")
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(live, "blocker"), 0o750); err != nil {
		t.Fatal(err)
	}
	s.RevertDraftsOnStart()
	if !fileExists(record) || !armed(s, "demo.lua") {
		t.Fatal("a failed start-up revert was not retried")
	}
	if err := os.RemoveAll(live); err != nil {
		t.Fatal(err)
	}
	waitGone(t, s, record)
	if raw, err := os.ReadFile(live); err != nil || string(raw) != "-- operator override\n" {
		t.Fatal("the retry did not put the override back", err)
	}
}

// Records and saved originals are written whole or not at all.
func TestDraftRecordsAreWrittenInOneStep(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.lua.json")
	for _, expires := range []int64{1, 2} {
		if err := writeDraftRecordFile(path, draftRecord{Filename: "demo.lua", ExpiresAtMS: expires}); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	running, ok := readDraftRecord(path)
	if len(entries) != 1 || !ok || running.ExpiresAtMS != 2 {
		t.Fatal(entries, running)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("record mode", info.Mode(), err)
	}
}

// Secrets nested in maps and lists are masked, and so is the start of one a
// cut split.
func TestNestedSecretsAndCutLinesAreMasked(t *testing.T) {
	s, _, _, cfg := loopServer(t)
	target := cfg.Drivers[0]
	target.Config = map[string]any{
		"auth":     map[string]any{"password": "nested-pass-1"},
		"accounts": []any{map[string]any{"token": "list-token-22"}},
		"api_keys": []any{"key-in-list-333"},
		"label":    "garage",
	}
	secrets := s.labSecretValues(target)
	for _, want := range []string{"nested-pass-1", "list-token-22", "key-in-list-333"} {
		if !slices.Contains(secrets, want) {
			t.Errorf("%s is not masked: %v", want, secrets)
		}
	}
	if slices.Contains(secrets, "garage") {
		t.Fatal("a plain value counted as secret")
	}
	cut := driverlab.Clip(strings.Repeat("x", driverlab.MaxLogBytes-5)+"nested-pass-1", driverlab.MaxLogBytes)
	if got := maskLabCut(cut, driverlab.MaxLogBytes, secrets); strings.Contains(got, "nest") || !strings.HasSuffix(got, "***") {
		t.Fatalf("the start of a cut secret survived: %q", got)
	}
	if got := maskLabCut("short line ends in n", driverlab.MaxLogBytes, secrets); got != "short line ends in n" {
		t.Fatalf("an uncut line lost its end: %q", got)
	}
	// The trial's own lines are masked before they are cut.
	s.deps.LogRing.Append(telemetry.LogEntry{TS: time.Now(), Level: "INFO", Driver: "demo-1", Msg: strings.Repeat("y", 195) + "nested-pass-1"})
	lines, _ := s.labDriverLogs("demo-1", time.Now().Add(-time.Minute), secrets)
	if len(lines) != 1 || strings.Contains(lines[0].Message, "nest") {
		t.Fatalf("trial log: %+v", lines)
	}
}
