package api

// Who may change who has access, on the home network. With no house
// password the visitor is the owner, on a box with an owner too: no sign-in
// and no claim code (Fredrik, 25 October 2026 and 19 December 2026). With a
// house password, the page signs in with it, as on every write. No
// assistant writes these routes.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const ownedCode = "7K2PQ-9XM4D"

func ownedByAnAgent() *stubClaim {
	return &stubClaim{info: ClaimInfo{Code: ownedCode, Owner: "device", Reachable: true}}
}

// accessRoutes is every route that changes who has access to the box or its
// data. An assistant may not write them (agentWrite).
var accessRoutes = []string{
	"DELETE /api/agent-invites/{id}",
	"DELETE /api/agents/{id}",
	"DELETE /api/app-link/devices/{id}",
	"DELETE /api/backups/{id}",
	"DELETE /api/cloud",
	"DELETE /api/cloud/grant",
	"DELETE /api/cloud/stats",
	"DELETE /api/notifications/subscriptions/{id}",
	"GET /api/backups",
	"GET /api/backups/{id}",
	"PATCH /api/app-link/devices/{id}",
	"POST /api/agent-invites",
	"POST /api/agent-requests/{reqId}",
	"POST /api/agents",
	"POST /api/agents/approval-key",
	"POST /api/agents/clock-reset",
	"POST /api/agents/{id}/widen",
	"POST /api/auth/password",
	"POST /api/backups",
	"POST /api/backups/{id}/verify",
	"POST /api/claim/reset",
	"POST /api/cloud/grant",
	"POST /api/cloud/stats",
	"POST /api/notifications/subscriptions",
	"POST /api/research/share",
	"PUT /api/claim/link",
}

// doorCall sends a request from remote, signed in with session if one is
// given.
func doorCall(s *Server, method, path, remote, body, session string) *httptest.ResponseRecorder {
	host := "http://192.168.1.1:8080"
	if strings.HasPrefix(remote, "127.") {
		host = "http://127.0.0.1:8080"
	}
	r := httptest.NewRequest(method, host+path, strings.NewReader(body))
	r.RemoteAddr = remote
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodPost && path == "/api/config" {
		r.Header.Set("If-Match", configETag(s.deps.Cfg.Revision))
	}
	if session != "" {
		r.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: session})
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// signIn signs in from remote with the house password.
func signIn(t *testing.T, s *Server, remote, secret string) string {
	t.Helper()
	w := doorCall(s, http.MethodPost, "/api/auth/login", remote, `{"password":"`+secret+`"}`, "")
	if w.Code != http.StatusOK {
		t.Fatalf("sign in with %q: %d %s", secret, w.Code, w.Body)
	}
	return lanSessionFromRecorder(t, w)
}

// askedToSignIn says the box asked for the house password.
func askedToSignIn(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusUnauthorized &&
		strings.Contains(w.Header().Get("WWW-Authenticate"), `realm="ftw-lan"`)
}

// routeRequest is a request for pattern from remote, a JSON body on a write.
func routeRequest(pattern, remote string) *http.Request {
	method, path, _ := strings.Cut(pattern, " ")
	path = regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, "x1")
	host := "http://192.168.1.1:8080"
	if strings.HasPrefix(remote, "127.") {
		host = "http://127.0.0.1:8080"
	}
	r := httptest.NewRequest(method, host+path, nil)
	if method != http.MethodGet {
		r = httptest.NewRequest(method, host+path, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
	}
	r.RemoteAddr = remote
	return r
}

// A new route under these paths cannot forget the mark, which keeps every
// assistant off it. Two routes carry other things too: pairing, whose
// redemption stays open, and the settings save.
func TestEveryRouteThatChangesAccessCarriesTheMark(t *testing.T) {
	s := New(&Deps{})
	other := map[string]bool{"POST /api/app-link/pairing": true, "POST /api/config": true}
	// It reads an offer back to the page and changes nothing.
	reads := map[string]bool{"POST /api/agents/offer": true}
	var marked []string
	for pattern, mark := range s.marks {
		method, path, _ := strings.Cut(pattern, " ")
		backup := strings.HasPrefix(path, "/api/backups")
		write := method != http.MethodGet && !reads[pattern] && !other[pattern]
		access := backup || write && slices.ContainsFunc([]string{"/api/auth/password", "/api/app-link/",
			"/api/cloud", "/api/agent", "/api/claim/", "/api/notifications/subscriptions", "/api/research/share"},
			func(p string) bool { return strings.HasPrefix(path, p) })
		if mark.access != access {
			t.Errorf("%s: marked %v, want %v", pattern, mark.access, access)
		}
		if mark.access {
			marked = append(marked, pattern)
		}
		if mark.access {
			if open, _ := agentWrite(pattern, mark); open {
				t.Errorf("%s: an assistant may write it", pattern)
			}
		}
	}
	slices.Sort(marked)
	if !slices.Equal(marked, accessRoutes) {
		t.Errorf("marked routes:\n%s", strings.Join(marked, "\n"))
	}
}

// Viktor's box (19 December 2026): an assistant set it up, so it has an
// owner and no house password, and it has no label. Every route the page
// uses to change access works from home without a sign-in or a code.
func TestNoHousePasswordAsksNoSignInOnAnOwnedBox(t *testing.T) {
	resetLANGuesses(t)
	const id = "ftw-full-backup-20261209T080000Z.ftwbak"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, id), []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &rosterEnroller{devices: []AppDevice{{ID: "pppp1111", Role: "owner"}, {ID: "vvvv2222", Role: "viewer"}}}
	claim := ownedByAnAgent()
	s := New(&Deps{AppEnroll: e, Claim: claim, BackupDir: dir})

	every := New(&Deps{Claim: ownedByAnAgent(), BackupDir: dir})
	for _, pattern := range accessRoutes {
		w := httptest.NewRecorder()
		every.Handler().ServeHTTP(w, routeRequest(pattern, fromLAN))
		if askedToSignIn(w) {
			t.Errorf("%s asked to sign in: %d %s", pattern, w.Code, w.Body)
		}
	}
	// Research sharing, where Viktor met the wall. This box has no sharer.
	if w := doorCall(s, http.MethodPost, "/api/research/share", fromLAN, `{"sharing":true}`, ""); w.Code == http.StatusUnauthorized {
		t.Fatalf("research share asked to sign in: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodGet, "/api/backups/"+id, fromLAN, "", ""); w.Body.String() != "archive" {
		t.Fatalf("backup download: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodPost, "/api/app-link/pairing", fromLAN, `{"role":"owner"}`, ""); w.Code != http.StatusOK || e.mintedRole != "owner" {
		t.Fatalf("owner pairing: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodDelete, "/api/app-link/devices/vvvv2222", fromLAN, "", ""); w.Code != http.StatusOK || len(e.devices) != 1 {
		t.Fatalf("phone removal: %d %s", w.Code, w.Body)
	}
	// The owner reads the code, and may start over.
	if _, got := claimCall(s, http.MethodGet, "/api/claim", fromLAN, "", false); got.Code != ownedCode {
		t.Fatalf("the owner did not read the code: %+v", got)
	}
	if w, _ := claimCall(s, http.MethodPut, "/api/claim/link", fromLAN, `{"on":true}`, false); w.Code != http.StatusOK || !claim.info.Link {
		t.Fatalf("claim link: %d %s", w.Code, w.Body)
	}
	if w, got := claimCall(s, http.MethodPost, "/api/claim/reset", fromLAN, `{}`, false); w.Code != http.StatusOK || claim.reset != 1 || got.Code == "" {
		t.Fatalf("claim reset: %d %s", w.Code, w.Body)
	}
	// There is nothing to sign in with: no claim code signs anybody in.
	if w := doorCall(s, http.MethodPost, "/api/auth/login", fromLAN, `{"password":"`+ownedCode+`"}`, ""); w.Code == http.StatusOK {
		t.Fatalf("a claim code signed in: %d %s", w.Code, w.Body)
	}

	// The settings save that turns the app link off.
	srv, _, cfg := postConfigServer(t, nil)
	srv.deps.Claim = ownedByAnAgent()
	body := strings.Replace(firstSiteMeterConfig, `"api": {"port": 8080},`,
		`"api": {"port": 8080}, "app_link": {"enabled": false},`, 1)
	if w := doorCall(srv, http.MethodPost, "/api/config", fromLAN, body, ""); w.Code != http.StatusOK || cfg.AppLink.On() {
		t.Fatalf("app link off: %d %s", w.Code, w.Body)
	}
}

// With a house password set, it is asked as before, on an owned box too.
func TestAHousePasswordIsStillAsked(t *testing.T) {
	resetLANGuesses(t)
	locked := newLANAuthServer(t)
	enableStoredLANAuth(t, locked)
	locked.deps.Claim = &stubClaim{info: ClaimInfo{Code: ownedCode, Owner: "password"}}
	password := signIn(t, locked, fromLAN, testHousePassword)
	for _, pattern := range accessRoutes {
		if w := throughAuth(locked, routeRequest(pattern, fromLAN)); !askedToSignIn(w) {
			t.Errorf("%s from a guest: %d %s", pattern, w.Code, w.Body)
		}
		r := routeRequest(pattern, fromLAN)
		r.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: password})
		if w := throughAuth(locked, r); w.Code != http.StatusNoContent {
			t.Errorf("%s signed in: %d %s", pattern, w.Code, w.Body)
		}
	}
	if w := doorCall(locked, http.MethodPost, "/api/research/share", fromLAN, `{"sharing":true}`, ""); !askedToSignIn(w) {
		t.Fatalf("research share from a guest: %d %s", w.Code, w.Body)
	}
	// The claim code is no house password.
	if w := doorCall(locked, http.MethodPost, "/api/auth/login", fromLAN, `{"password":"`+ownedCode+`"}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("the code as a house password: %d %s", w.Code, w.Body)
	}
}

// throughAuth serves r through Authenticate alone: a route it lets by
// answers 204.
func throughAuth(s *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	passed := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	Authenticate(passed, s.deps.MutationPolicy).ServeHTTP(w, r)
	return w
}

func TestABoxThatNeverHadAnOwnerStillPairsAnOwnerFromHome(t *testing.T) {
	enroll := &stubEnroller{}
	s := New(&Deps{AppEnroll: enroll, Claim: &stubClaim{info: ClaimInfo{Code: ownedCode, Waiting: true}}})
	if w, _ := claimCall(s, http.MethodPost, "/api/app-link/pairing", fromLAN, `{"role":"owner"}`, false); w.Code != http.StatusOK {
		t.Fatalf("owner pairing on a box with no owner: %d %s", w.Code, w.Body)
	}
}

// rosterEnroller keeps a real list of phones, so removing one shows.
type rosterEnroller struct {
	stubEnroller
	devices []AppDevice
}

func (e *rosterEnroller) Devices() []AppDevice { return append([]AppDevice(nil), e.devices...) }
func (e *rosterEnroller) AuthorisedCount() int { return len(e.devices) }
func (e *rosterEnroller) RevokeDevice(id string, atTheBox bool) error {
	for n, d := range e.devices {
		if d.ID == id {
			e.devices = append(e.devices[:n], e.devices[n+1:]...)
			e.revoked++
			return nil
		}
	}
	return ErrUnknownAppDevice
}

// The box itself is loopback with a local Host and no proxy header of any
// kind the common proxies add.
func TestTheBoxItselfIsNoProxyAndNoStrangeHost(t *testing.T) {
	box := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/claim", nil)
		r.RemoteAddr = fromBox
		return r
	}
	if !boxItself(box()) {
		t.Fatal("the box is not itself")
	}
	for _, host := range []string{"localhost:8080", "localhost", "127.0.0.1", "[::1]:8080", "[::1]"} {
		r := box()
		r.Host = host
		if !boxItself(r) {
			t.Errorf("Host %s", host)
		}
	}
	// A .local or .home.arpa name names the box to the home network.
	for _, host := range []string{"ftw.local", "ftw.local:8080", "box.home.arpa", "127.0.0.2:8080"} {
		r := box()
		r.Host = host
		if boxItself(r) {
			t.Errorf("Host %s passed as the box", host)
		}
	}
	// A page in a browser on the box, through a name rebound to 127.0.0.1.
	rebound := box()
	rebound.Host = "evil.example:8080"
	if boxItself(rebound) {
		t.Fatal("a rebound name passed as the box")
	}
	for _, header := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP", "Via",
		"True-Client-IP", "CF-Connecting-IP", "Tailscale-User-Login", "Tailscale-User-Name"} {
		r := box()
		r.Header.Set(header, "x")
		if boxItself(r) {
			t.Errorf("%s passed as the box", header)
		}
	}
}

// With the house password on, a reverse proxy on the box passes on requests
// from the home network: they sign in like any other.
func TestAProxyOnTheBoxSignsInLikeTheHomeNetwork(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	direct := lanAuthRequest(http.MethodPost, "http://127.0.0.1:8080/api/config", fromBox, "")
	if rr := serveLANAuth(policy, direct, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("the box itself: %d", rr.Code)
	}
	for _, header := range []string{"X-Forwarded-For", "Via"} {
		proxied := lanAuthRequest(http.MethodPost, "http://127.0.0.1:8080/api/config", fromBox, "")
		proxied.Header.Set(header, "192.168.1.66")
		if rr := serveLANAuth(policy, proxied, nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("through a proxy with %s: %d", header, rr.Code)
		}
	}
}
