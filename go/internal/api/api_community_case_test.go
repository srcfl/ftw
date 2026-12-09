package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/communitycase"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/protocol"
)

const caseAgent = "agent:case-fixture"

type caseFixture struct {
	t       *testing.T
	s       *Server
	box     *communitycase.Box
	bundled string
	local   string
}

// newCaseFixture is a box with one released driver and one device, "meter",
// that runs a local copy of it.
func newCaseFixture(t *testing.T) *caseFixture {
	t.Helper()
	service, err := communitycase.NewService(communitycase.DefaultService)
	if err != nil {
		t.Fatal(err)
	}
	box, err := communitycase.Open(t.TempDir(), service, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	f := &caseFixture{t: t, box: box, bundled: filepath.Join(root, "drivers"), local: filepath.Join(root, "user-drivers")}
	f.write(f.bundled, "DRIVER = {\n  id = \"fixture-meter\",\n  version = \"1.0.0\",\n}\nreturn 0\n")
	f.write(f.local, "DRIVER = {\n  id = \"fixture-meter\",\n  version = \"1.0.1\",\n}\nreturn 1200\n")
	cfg := &config.Config{Drivers: []config.Driver{
		{Name: "meter", Lua: filepath.Join(f.local, "fixture_meter.lua")},
		{Name: "released", Lua: filepath.Join(f.bundled, "fixture_meter.lua")},
	}}
	f.s = New(&Deps{
		CommunityCases: box, Version: "v0.187.0-beta.1", CommunityRuntime: "native",
		Cfg: cfg, CfgMu: &sync.RWMutex{}, DriverDir: f.bundled,
	})
	return f
}

func (f *caseFixture) write(dir, source string) {
	f.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture_meter.lua"), []byte(source), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *caseFixture) agent(call protocol.SetupCommunityCase) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{
		Kind: apiauth.KindAgent, Subject: caseAgent, Role: apiauth.RoleAgent,
		Scopes: apiauth.NewScopeSet(protocol.ScopeSetupWrite, protocol.ScopeDiagRun),
	}))
	w := httptest.NewRecorder()
	f.s.ServeAgentSetup(w, r, protocol.MsgSetupEdit, protocol.SetupCall{CommunityCase: &call}, func() error { return nil })
	return w
}

func (f *caseFixture) owner(payload string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := ingressRequest(http.MethodPost, "/api/community/cases")
	r.Body = io.NopCloser(strings.NewReader(payload))
	r.ContentLength = int64(len(payload))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	WithHomeAssistantIngress(f.s.Handler()).ServeHTTP(w, r)
	return w
}

func caseCode(w *httptest.ResponseRecorder) string {
	var body struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body.Code
}

func driverCase(device string) protocol.SetupCommunityCase {
	return protocol.SetupCommunityCase{
		Action: "stage", Title: "Fixture meter reads zero", Summary: "The meter always read 0 W.",
		Evidence: "Replay of the vendor fixture now shows 1200 W.",
		Fix:      &protocol.SetupCommunityFix{Kind: protocol.CommunityFixDriver, Device: device},
	}
}

// The box reads the device's own Lua file and fills in the driver's id,
// versions and hashes; the assistant names only the device.
func TestDriverFixCaseComesFromTheConfiguredDevice(t *testing.T) {
	f := newCaseFixture(t)
	w := f.agent(driverCase("meter"))
	var staged struct {
		Draft communityDraft
		Sent  bool
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &staged) != nil || staged.Sent || len(f.box.List("")) != 0 {
		t.Fatal(w.Code, w.Body)
	}
	local, _ := os.ReadFile(filepath.Join(f.local, "fixture_meter.lua"))
	released, _ := os.ReadFile(filepath.Join(f.bundled, "fixture_meter.lua"))
	fix := staged.Draft.Report.Fix
	if fix.Kind != protocol.CommunityFixDriver || fix.DriverID != "fixture-meter" || fix.DriverVersion != "1.0.1" ||
		fix.BaseVersion != "1.0.0" || fix.BaseSHA256 != protocol.CommunityDigest(string(released)) ||
		fix.Source != string(local) || fix.SourceSHA256 != protocol.CommunityDigest(string(local)) {
		t.Fatalf("the box did not fill the driver facts: %+v", fix)
	}
	if box := staged.Draft.Report.Box; box.CoreVersion != "v0.187.0-beta.1" || box.Runtime != "native" {
		t.Fatalf("the box facts are missing: %+v", box)
	}
	if strings.Contains(w.Body.String(), `"meter"`) {
		t.Fatal("the device's local name reached the report")
	}
	if w := f.agent(driverCase("released")); w.Code != http.StatusConflict || caseCode(w) != "E_CASE_NO_CHANGE" {
		t.Fatal("an unchanged released driver was staged as a fix", w.Code, w.Body)
	}
	if w := f.agent(driverCase("nobody")); w.Code != http.StatusNotFound || caseCode(w) != "E_CASE_DEVICE_UNKNOWN" {
		t.Fatal(w.Code, w.Body)
	}
}

// A report carries the assistant's evidence and no code. Naming a device
// adds only its driver id and version, even for a released driver, so the
// report goes to device-drivers; without one it goes to FTW.
func TestReportCarriesNoCode(t *testing.T) {
	f := newCaseFixture(t)
	report := func(device string) protocol.SetupCommunityCase {
		return protocol.SetupCommunityCase{
			Action: "stage", Title: "Meter drops out at night", Summary: "Readings stop after 22:00.",
			Evidence: "The driver log shows timeouts every night from 22:03.",
			Fix:      &protocol.SetupCommunityFix{Kind: protocol.CommunityFixReport, Device: device},
		}
	}
	var staged struct{ Draft communityDraft }
	w := f.agent(report("released"))
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &staged) != nil {
		t.Fatal(w.Code, w.Body)
	}
	fix := staged.Draft.Report.Fix
	if fix != (protocol.CommunityFix{Kind: protocol.CommunityFixReport, DriverID: "fixture-meter", DriverVersion: "1.0.0"}) ||
		protocol.CommunityRepository(fix) != "srcfl/device-drivers" || strings.Contains(w.Body.String(), "return 0") {
		t.Fatalf("the report carries more than the driver's id and version: %+v", fix)
	}
	if w := f.agent(protocol.SetupCommunityCase{Action: "send", ID: staged.Draft.ID, Confirmed: true}); w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body)
	}
	if cases := f.box.List(caseAgent); len(cases) != 1 || cases[0].Kind != protocol.CommunityFixReport || cases[0].DriverID != "fixture-meter" {
		t.Fatalf("%+v", cases)
	}
	w = f.agent(report(""))
	var plain struct{ Draft communityDraft }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &plain) != nil ||
		plain.Draft.Report.Fix != (protocol.CommunityFix{Kind: protocol.CommunityFixReport}) ||
		protocol.CommunityRepository(plain.Draft.Report.Fix) != "srcfl/ftw" {
		t.Fatal(w.Code, w.Body)
	}
	if w := f.agent(report("nobody")); w.Code != http.StatusNotFound || caseCode(w) != "E_CASE_DEVICE_UNKNOWN" {
		t.Fatal(w.Code, w.Body)
	}
}

// A case leaves the box only with the user's confirmation.
func TestSendNeedsTheUsersConfirmation(t *testing.T) {
	f := newCaseFixture(t)
	var staged struct{ Draft communityDraft }
	if w := f.agent(driverCase("meter")); json.Unmarshal(w.Body.Bytes(), &staged) != nil || staged.Draft.ID == "" {
		t.Fatal(w.Code, w.Body)
	}
	w := f.agent(protocol.SetupCommunityCase{Action: "send", ID: staged.Draft.ID})
	if w.Code != http.StatusBadRequest || caseCode(w) != "E_CASE_NOT_CONFIRMED" || len(f.box.List("")) != 0 {
		t.Fatal("an unconfirmed case was queued", w.Code, w.Body)
	}
	w = f.agent(protocol.SetupCommunityCase{Action: "send", ID: staged.Draft.ID, Confirmed: true})
	if w.Code != http.StatusAccepted || len(f.box.List(caseAgent)) != 1 || len(f.box.List("agent:other")) != 0 {
		t.Fatal(w.Code, w.Body)
	}
	w = f.agent(protocol.SetupCommunityCase{Action: "send", ID: staged.Draft.ID, Confirmed: true})
	if w.Code != http.StatusNotFound || caseCode(w) != "E_CASE_DRAFT_MISSING" {
		t.Fatal("a sent draft could be sent again", w.Code, w.Body)
	}
	var status struct {
		Drafts []communityDraft
		Cases  []communitycase.View
	}
	w = f.agent(protocol.SetupCommunityCase{Action: "status"})
	if json.Unmarshal(w.Body.Bytes(), &status) != nil || len(status.Drafts) != 0 || len(status.Cases) != 1 ||
		status.Cases[0].DriverID != "fixture-meter" || status.Cases[0].State != "queued" {
		t.Fatal(w.Code, w.Body)
	}
}

// The owner sees open drafts in Settings and can send or withdraw them; an
// assistant cannot use the owner's route.
func TestOwnerSendsAndWithdrawsFromSettings(t *testing.T) {
	f := newCaseFixture(t)
	patch := "--- a/go/x.go\n+++ b/go/x.go\n@@ -1 +1 @@\n-a\n+b\n"
	w := f.agent(protocol.SetupCommunityCase{
		Action: "stage", Title: "Fix rounding", Summary: "Rounding lost a watt.", Evidence: "go test ./x passes.",
		Fix: &protocol.SetupCommunityFix{Kind: protocol.CommunityFixCore, BaseCommit: strings.Repeat("ab", 20), Patch: patch},
	})
	var staged struct{ Draft communityDraft }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &staged) != nil ||
		staged.Draft.Report.Fix.PatchSHA256 != protocol.CommunityDigest(patch) {
		t.Fatal(w.Code, w.Body)
	}
	var list struct {
		Drafts []communityDraft
		Cases  []communitycase.View
	}
	if w := f.owner(`{"action":"list"}`); json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Drafts) != 1 || list.Drafts[0].ID != staged.Draft.ID {
		t.Fatal(w.Code, w.Body)
	}
	if w := f.owner(`{"action":"send","id":"` + staged.Draft.ID + `"}`); w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body)
	}
	cases := f.box.List("")
	if len(cases) != 1 || cases[0].Kind != protocol.CommunityFixCore {
		t.Fatalf("%+v", cases)
	}
	if w := f.owner(`{"action":"withdraw","id":"` + cases[0].ID + `"}`); w.Code != http.StatusNoContent || len(f.box.List("")) != 0 {
		t.Fatal("a case that never left needed FTW to withdraw", w.Code, w.Body)
	}
	intruder := httptest.NewRequest(http.MethodPost, "/api/community/cases", bytes.NewBufferString(`{"action":"list"}`))
	intruder = intruder.WithContext(apiauth.WithCaller(intruder.Context(), apiauth.Caller{
		Kind: apiauth.KindAgent, Subject: caseAgent, Role: apiauth.RoleAgent,
		Scopes: apiauth.NewScopeSet(protocol.ScopeSetupWrite, protocol.ScopeDiagRun),
	}))
	intruder.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(rec, intruder)
	if rec.Code != http.StatusForbidden {
		t.Fatal("an assistant read the owner's list", rec.Code, rec.Body)
	}
}
