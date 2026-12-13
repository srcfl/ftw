package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/protocol"
)

const phoneLinkHome = "fjzyr67buzpyncqmjliwgezvde"

// emptyEnrolment is a new box with no phone, linked to FTW Cloud as home.
// home "" is a box without a Cloud home.
func emptyEnrolment(t *testing.T, home string) *realEnroller {
	t.Helper()
	id, err := appenroll.LoadOrCreate(filepath.Join(t.TempDir(), "app.key"))
	if err != nil {
		t.Fatal(err)
	}
	id.SetHome(func() string { return home })
	return &realEnroller{id: id}
}

func phoneLinkCall(t *testing.T, s *Server, scopes ...string) (int, map[string]any) {
	t.Helper()
	return phoneLinkCallAs(t, s, apiauth.RoleAgent, scopes...)
}

func phoneLinkCallAs(t *testing.T, s *Server, role string, scopes ...string) (int, map[string]any) {
	t.Helper()
	if len(scopes) == 0 {
		scopes = []string{protocol.ScopeSetupWrite}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/setup/draft", nil)
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{Kind: apiauth.KindAgent, Role: role, Subject: "agent:test", Scopes: apiauth.NewScopeSet(scopes...)}))
	w := httptest.NewRecorder()
	s.ServeAgentSetup(w, r, protocol.MsgSetupEdit, protocol.SetupCall{PhoneLink: true}, allow)
	var answer map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return w.Code, answer
}

// phoneLinkCode is the pairing code in a v3 link for phoneLinkHome.
func phoneLinkCode(t *testing.T, link string) []byte {
	t.Helper()
	before, fragment, _ := strings.Cut(link, "#")
	parts := strings.Split(fragment, ".")
	if before != appenroll.PayloadOrigin+appenroll.PayloadPath || len(parts) != 6 || parts[0] != appenroll.PayloadVersionHome {
		t.Fatalf("not a v3 link: %q", link)
	}
	home, _ := base64.RawURLEncoding.DecodeString(parts[5])
	code, err := base64.RawURLEncoding.DecodeString(parts[2])
	if string(home) != phoneLinkHome || err != nil {
		t.Fatalf("link %q names home %q: %v", link, home, err)
	}
	return code
}

func listedDevices(t *testing.T, s *Server) []AppDevice {
	t.Helper()
	w := httptest.NewRecorder()
	s.handleAppLinkDevices(w, localRequest(http.MethodGet, "/api/app-link/devices", ""))
	var body struct {
		Devices []AppDevice `json:"devices"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("devices: %d %s", w.Code, w.Body.String())
	}
	return body.Devices
}

// An assistant with the setup right gets a v3 owner link that lives five
// minutes. The phone that opens it is an owner listed as added by the
// assistant, and the link does not work a second time.
func TestAnAssistantGetsAPhoneLinkForTheFirstPhone(t *testing.T) {
	e := emptyEnrolment(t, phoneLinkHome)
	s := New(&Deps{AppEnroll: e})
	before := time.Now()
	status, answer := phoneLinkCall(t, s)
	if status != http.StatusOK {
		t.Fatalf("%d %v", status, answer)
	}
	link, _ := answer["url"].(string)
	code := phoneLinkCode(t, link)
	expires := time.UnixMilli(int64(answer["expires_at_ms"].(float64)))
	if d := expires.Sub(before); d < 5*time.Minute-time.Second || d > 5*time.Minute+time.Second {
		t.Fatalf("the link lives %s", d)
	}
	if len(answer) != 2 {
		t.Fatalf("the answer carries more than the link and its end: %v", answer)
	}

	grant, err := e.id.Authorise(appKey(7), code)
	if err != nil || grant.Role != apiauth.RoleOwner {
		t.Fatalf("redeemed as %+v: %v", grant, err)
	}
	if _, err := e.id.Authorise(appKey(8), code); err == nil {
		t.Fatal("the link worked a second time")
	}
	devices := listedDevices(t, s)
	if len(devices) != 1 || devices[0].Via != appenroll.ViaAssistant || devices[0].Role != apiauth.RoleOwner {
		t.Fatalf("devices %+v", devices)
	}
}

// Once any phone is paired the box makes no link, and says where the next
// phone comes from.
func TestAPhoneLinkIsRefusedOnceAPhoneIsPaired(t *testing.T) {
	e := newEnrolment(t)
	e.id.SetHome(func() string { return phoneLinkHome })
	s := New(&Deps{AppEnroll: e})
	status, answer := phoneLinkCall(t, s)
	if status != http.StatusConflict || answer["code"] != appproto.ErrPrecondition || answer["reason"] != "phone_paired" {
		t.Fatalf("%d %v", status, answer)
	}
	words, _ := answer["error"].(string)
	if !strings.Contains(words, "FTW app") || !strings.Contains(words, "box's page") {
		t.Fatalf("the refusal does not say where the next phone comes from: %q", words)
	}
}

// Without a Cloud home the link would be v2, which the iPhone refuses.
func TestAPhoneLinkIsRefusedWithoutACloudHome(t *testing.T) {
	s := New(&Deps{AppEnroll: emptyEnrolment(t, "")})
	status, answer := phoneLinkCall(t, s)
	if status != http.StatusServiceUnavailable || answer["code"] != appproto.ErrUnavailable || answer["reason"] != "cloud_home" {
		t.Fatalf("%d %v", status, answer)
	}
}

// The link comes with the setup right, and only to an assistant: support
// access and a read grant get none, and a box with the app link off says so.
func TestAPhoneLinkNeedsAnAssistantWithTheSetupRight(t *testing.T) {
	e := emptyEnrolment(t, phoneLinkHome)
	s := New(&Deps{AppEnroll: e})
	if status, answer := phoneLinkCall(t, s, protocol.ScopeDiagRun); status != http.StatusForbidden {
		t.Fatalf("a read grant: %d %v", status, answer)
	}
	if status, answer := phoneLinkCallAs(t, s, apiauth.RoleSupport, protocol.ScopeSetupWrite); status != http.StatusForbidden {
		t.Fatalf("support: %d %v", status, answer)
	}
	if _, _, ok := e.id.PendingCode(); ok {
		t.Fatal("a refused call minted a code")
	}
	off := New(&Deps{})
	if status, answer := phoneLinkCall(t, off); status != http.StatusServiceUnavailable || answer["reason"] != "app_link" {
		t.Fatalf("app link off: %d %v", status, answer)
	}
}

// One slot: a QR code made on the box's page after the link replaces it, and
// the phone that uses the page's code is listed as added there.
func TestThePagesNextCodeReplacesAPhoneLink(t *testing.T) {
	e := emptyEnrolment(t, phoneLinkHome)
	s := New(&Deps{AppEnroll: e})
	_, answer := phoneLinkCall(t, s)
	code := phoneLinkCode(t, answer["url"].(string))

	w := httptest.NewRecorder()
	s.handleAppLinkPairing(w, pairingRequest("127.0.0.1", "127.0.0.1:1234", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("page code: %d %s", w.Code, w.Body.String())
	}
	if _, err := e.id.Authorise(appKey(7), code); err == nil {
		t.Fatal("the link outlived the page's next code")
	}
	var page appLinkPairing
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if _, err := e.id.Authorise(appKey(8), phoneLinkCode(t, page.URL)); err != nil {
		t.Fatal(err)
	}
	if devices := listedDevices(t, s); len(devices) != 1 || devices[0].Via != appenroll.ViaPage {
		t.Fatalf("devices %+v", devices)
	}
}

// A code made on the page says page; an invitation made in the app says app.
func TestACodeSaysWhichDoorItCameFrom(t *testing.T) {
	enroll := &stubEnroller{}
	s := New(&Deps{AppEnroll: enroll})
	w := httptest.NewRecorder()
	s.handleAppLinkPairing(w, pairingRequestRole("192.168.1.1", "192.168.1.5:1234", nil, "viewer"))
	if w.Code != http.StatusOK || enroll.mintedVia != appenroll.ViaPage {
		t.Fatalf("page: %d via %q", w.Code, enroll.mintedVia)
	}
	w = httptest.NewRecorder()
	s.handleAppLinkPairing(w, localRequest(http.MethodPost, "/api/app-link/pairing", `{"role":"viewer","kind":"spoken"}`))
	if w.Code != http.StatusOK || enroll.mintedVia != appenroll.ViaPage {
		t.Fatalf("box code: %d via %q", w.Code, enroll.mintedVia)
	}
	w = httptest.NewRecorder()
	s.handleAppLinkPairing(w, sessionRequest(http.MethodPost, "/api/app-link/pairing", `{"role":"viewer"}`))
	if w.Code != http.StatusOK || enroll.mintedVia != appenroll.ViaApp {
		t.Fatalf("app: %d via %q", w.Code, enroll.mintedVia)
	}
}
