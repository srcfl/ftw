package api

// One door for every change to who has access (ADR 0014; Fredrik, 9
// December 2026). On a box with an owner and no house password, a page on
// the home network signs in first, with the claim code. The box itself and
// an app session pass. Reads, settings and control never meet the door, and
// a box that never had an owner keeps the 29 August rule: anyone at home may.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const ownedCode = "7K2PQ-9XM4D"

func ownedByAnAgent() *stubClaim {
	return &stubClaim{info: ClaimInfo{Code: ownedCode, Owner: "device", Reachable: true}}
}

// accessRoutes is every route the door guards. A change here is a change
// to who must sign in: say why in the commit.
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
	if session != "" {
		r.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: session})
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// signIn signs in from remote with the house password or the claim code.
func signIn(t *testing.T, s *Server, remote, secret string) string {
	t.Helper()
	w := doorCall(s, http.MethodPost, "/api/auth/login", remote, `{"password":"`+secret+`"}`, "")
	if w.Code != http.StatusOK {
		t.Fatalf("sign in with %q: %d %s", secret, w.Code, w.Body)
	}
	return lanSessionFromRecorder(t, w)
}

// askedToSignIn says the box asked for the house password or the claim
// code, in words for someone at home: no command for a terminal.
func askedToSignIn(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusUnauthorized && strings.Contains(w.Body.String(), "Sign in first") &&
		!strings.Contains(w.Body.String(), "ftw claim") &&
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

// throughTheDoor serves r through Authenticate and the door alone: a route
// it lets by answers 204.
func throughTheDoor(s *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	passed := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	Authenticate(s.signInDoor(passed), s.deps.MutationPolicy).ServeHTTP(w, r)
	return w
}

// A new route under these paths cannot forget the mark: a write changes who
// has access to the box or its data, and a backup holds the box's keys. Two routes carry other
// things too and ask in their handler: pairing, whose redemption stays open,
// and the settings save, which turns the app link off among ordinary
// settings.
func TestEveryRouteThatChangesAccessCarriesTheMark(t *testing.T) {
	s := New(&Deps{})
	askInTheHandler := map[string]bool{"POST /api/app-link/pairing": true, "POST /api/config": true}
	// It reads an offer back to the page and changes nothing.
	reads := map[string]bool{"POST /api/agents/offer": true}
	var marked []string
	for pattern, mark := range s.marks {
		method, path, _ := strings.Cut(pattern, " ")
		backup := strings.HasPrefix(path, "/api/backups")
		write := method != http.MethodGet && !reads[pattern] && !askInTheHandler[pattern]
		access := backup || write && slices.ContainsFunc([]string{"/api/auth/password", "/api/app-link/",
			"/api/cloud", "/api/agent", "/api/claim/", "/api/notifications/subscriptions", "/api/research/share"},
			func(p string) bool { return strings.HasPrefix(path, p) })
		if mark.access != access {
			t.Errorf("%s: marked %v, want %v", pattern, mark.access, access)
		}
		if mark.access {
			marked = append(marked, pattern)
		}
	}
	slices.Sort(marked)
	if !slices.Equal(marked, accessRoutes) {
		t.Errorf("marked routes:\n%s", strings.Join(marked, "\n"))
	}
}

// The door over every marked route, for every caller.
func TestTheDoorAsksTheHomeNetworkToSignIn(t *testing.T) {
	resetLANGuesses(t)
	// Setting a house password signs every browser out, so this box first.
	locked := newLANAuthServer(t)
	enableStoredLANAuth(t, locked)
	locked.deps.Claim = &stubClaim{info: ClaimInfo{Code: ownedCode, Owner: "password"}}
	password := signIn(t, locked, fromLAN, testHousePassword)
	owned := New(&Deps{Claim: ownedByAnAgent()})
	code := signIn(t, owned, fromLAN, ownedCode)
	free := New(&Deps{Claim: &stubClaim{info: ClaimInfo{Code: ownedCode, Waiting: true}}})
	const apiToken = "a-long-ftw-api-token"
	scripted := New(&Deps{Claim: ownedByAnAgent(), MutationPolicy: MutationPolicy{Token: apiToken}})

	with := func(r *http.Request, session string) *http.Request {
		r.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: session})
		return r
	}
	bearer := func(r *http.Request, token string) *http.Request {
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	proxied := func(r *http.Request) *http.Request {
		r.Header.Set("X-Forwarded-For", "192.168.1.66")
		return r
	}
	// The passthrough's request looks like loopback; its caller is the phone.
	app := func(pattern string) *http.Request {
		r := routeRequest(pattern, fromBox)
		return r.WithContext(sessionRequest(r.Method, r.URL.Path, "").Context())
	}
	for _, pattern := range accessRoutes {
		t.Run(pattern, func(t *testing.T) {
			for _, c := range []struct {
				name    string
				s       *Server
				r       *http.Request
				refused bool
			}{
				{"a guest", owned, routeRequest(pattern, fromLAN), true},
				{"a guest through a proxy on the box", owned, proxied(routeRequest(pattern, fromBox)), true},
				{"a guest with a made-up session", owned, with(routeRequest(pattern, fromLAN), "00"), true},
				{"signed in with the claim code", owned, with(routeRequest(pattern, fromLAN), code), false},
				{"the box itself", owned, routeRequest(pattern, fromBox), false},
				{"an owner's app session", owned, app(pattern), false},
				{"a script with FTW_API_TOKEN", scripted, bearer(routeRequest(pattern, fromLAN), apiToken), false},
				{"a script with a wrong token", scripted, bearer(routeRequest(pattern, fromLAN), "not-the-token"), true},
				{"a box that never had an owner", free, routeRequest(pattern, fromLAN), false},
				{"a guest, house password on", locked, routeRequest(pattern, fromLAN), true},
				{"signed in with the house password", locked, with(routeRequest(pattern, fromLAN), password), false},
			} {
				w := throughTheDoor(c.s, c.r)
				if refused := w.Code == http.StatusUnauthorized; refused != c.refused || !refused && w.Code != http.StatusNoContent {
					t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
				}
			}
		})
	}
}

// HA's REST sensors and LAN automations keep working on a box with an
// owner: every route without the mark lets a guest by.
func TestReadsSettingsAndControlNeverMeetTheDoor(t *testing.T) {
	s := New(&Deps{Claim: ownedByAnAgent()})
	for pattern, mark := range s.marks {
		if mark.access || !strings.Contains(pattern, " /api/") {
			continue
		}
		if w := throughTheDoor(s, routeRequest(pattern, fromLAN)); w.Code != http.StatusNoContent {
			t.Errorf("%s: %d %s", pattern, w.Code, w.Body)
		}
	}
}

// Pairing makes codes and redeems them on one route, and the settings save
// carries the app link switch among ordinary settings: both ask in their
// handler, with the same check.
func TestPairingAndTheAppLinkSwitchAskInTheirHandlers(t *testing.T) {
	resetLANGuesses(t)
	enroll := &stubEnroller{}
	s := New(&Deps{AppEnroll: enroll, Claim: ownedByAnAgent()})
	for _, body := range []string{`{"role":"owner"}`, `{"role":"viewer"}`, `{"role":"watch"}`, `{}`} {
		if w := doorCall(s, http.MethodPost, "/api/app-link/pairing", fromLAN, body, ""); !askedToSignIn(w) || enroll.minted+enroll.watch != 0 {
			t.Fatalf("a guest minted %s: %d %s", body, w.Code, w.Body)
		}
	}
	// Redeeming a code someone minted stays open: minting it needed sign-in.
	if w := doorCall(s, http.MethodPost, "/api/app-link/pairing", fromLAN, `{"kind":"claim","code":"K7M2-9QRT"}`, ""); w.Code == http.StatusUnauthorized {
		t.Fatalf("redeeming asked to sign in: %d %s", w.Code, w.Body)
	}
	session := signIn(t, s, fromLAN, ownedCode)
	if w := doorCall(s, http.MethodPost, "/api/app-link/pairing", fromLAN, `{"role":"owner"}`, session); w.Code != http.StatusOK || enroll.mintedRole != "owner" {
		t.Fatalf("owner pairing signed in: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodPost, "/api/app-link/pairing", fromBox, `{"role":"owner"}`, ""); w.Code != http.StatusOK {
		t.Fatalf("owner pairing on the box: %d %s", w.Code, w.Body)
	}

	srv, _, cfg := postConfigServer(t, nil)
	srv.deps.Claim = ownedByAnAgent()
	post := func(appLink, session string) *httptest.ResponseRecorder {
		body := strings.Replace(firstSiteMeterConfig, `"api": {"port": 8080},`,
			`"api": {"port": 8080}, "app_link": `+appLink+`,`, 1)
		return doorCall(srv, http.MethodPost, "/api/config", fromLAN, body, session)
	}
	if w := post(`{"enabled": true}`, ""); w.Code != http.StatusOK {
		t.Fatalf("a save that keeps the link on: %d %s", w.Code, w.Body)
	}
	for _, off := range []string{`{"enabled": false}`, `null`} {
		if w := post(off, ""); !askedToSignIn(w) || !cfg.AppLink.On() {
			t.Fatalf("a guest turned the app link off with %s: %d %s", off, w.Code, w.Body)
		}
	}
	if w := post(`{"enabled": false}`, signIn(t, srv, fromLAN, ownedCode)); w.Code != http.StatusOK || cfg.AppLink.On() {
		t.Fatalf("the owner, signed in: %d %s", w.Code, w.Body)
	}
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

// The takeover the third review found: on a box with an owner phone P, a
// viewer V and no house password, a guest removes P, then mints a viewer
// code, which stamps an owner because no owner phone is left. Every step
// now needs sign-in.
func TestAGuestCannotSwapTheOwnersPhone(t *testing.T) {
	resetLANGuesses(t)
	e := &rosterEnroller{devices: []AppDevice{{ID: "pppp1111", Role: "owner"}, {ID: "vvvv2222", Role: "viewer"}}}
	s := New(&Deps{AppEnroll: e, Claim: ownedByAnAgent()})

	if w := doorCall(s, http.MethodDelete, "/api/app-link/devices/pppp1111", fromLAN, "", ""); !askedToSignIn(w) || len(e.devices) != 2 {
		t.Fatalf("a guest removed the owner's phone: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodPost, "/api/app-link/pairing", fromLAN, `{"role":"viewer"}`, ""); !askedToSignIn(w) || e.minted != 0 {
		t.Fatalf("a guest minted a viewer code: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodPatch, "/api/app-link/devices/vvvv2222", fromLAN, `{"role":"viewer"}`, ""); !askedToSignIn(w) {
		t.Fatalf("a guest changed a role: %d %s", w.Code, w.Body)
	}

	// The owner, signed in with the code.
	session := signIn(t, s, fromLAN, ownedCode)
	if w := doorCall(s, http.MethodDelete, "/api/app-link/devices/pppp1111", fromLAN, "", session); w.Code != http.StatusOK || len(e.devices) != 1 {
		t.Fatalf("removal signed in: %d %s", w.Code, w.Body)
	}
	if !s.appLinkHasNoOwnerPhone() {
		t.Fatal("a viewer alone counts as an owner phone")
	}
	if w := doorCall(s, http.MethodPost, "/api/app-link/pairing", fromLAN, `{"role":"viewer"}`, session); w.Code != http.StatusOK || e.minted != 1 {
		t.Fatalf("viewer code signed in: %d %s", w.Code, w.Body)
	}
}

// A backup holds the app link's Noise secret and its rows.
func TestABackupNeedsSignInOnAnOwnedBox(t *testing.T) {
	resetLANGuesses(t)
	const id = "ftw-full-backup-20261209T080000Z.ftwbak"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, id), []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(&Deps{BackupDir: dir, Claim: ownedByAnAgent()})
	if w := doorCall(s, http.MethodGet, "/api/backups/"+id, fromLAN, "", ""); !askedToSignIn(w) || strings.Contains(w.Body.String(), "archive") {
		t.Fatalf("a guest downloaded a backup: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodGet, "/api/backups/"+id, fromLAN, "", signIn(t, s, fromLAN, ownedCode)); w.Body.String() != "archive" {
		t.Fatalf("download signed in: %d %s", w.Code, w.Body)
	}
	// What `ftw backup` does, on the box.
	if w := doorCall(s, http.MethodGet, "/api/backups", fromBox, "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), id) {
		t.Fatalf("list on the box: %d %s", w.Code, w.Body)
	}
}

// A code session reads the code, as the owner may, and ends when the code
// does. The code is no house password. Each sign-in leaves an audit line
// without the code.
func TestACodeSessionEndsWithTheCode(t *testing.T) {
	resetLANGuesses(t)
	logs := captureLogs(t)
	claim := ownedByAnAgent()
	s := New(&Deps{Claim: claim})
	if _, got := claimCall(s, http.MethodGet, "/api/claim", fromLAN, "", false); got.Code != "" {
		t.Fatal("a guest read the code")
	}
	session := signIn(t, s, fromLAN, ownedCode)
	if said := logs.String(); !strings.Contains(said, "audit: signed in with the claim code") ||
		!strings.Contains(said, "from=192.168.1.") || strings.Contains(said, ownedCode) {
		t.Fatalf("audit line: %q", said)
	}
	if w := doorCall(s, http.MethodGet, "/api/claim", fromLAN, "", session); !strings.Contains(w.Body.String(), ownedCode) {
		t.Fatalf("the owner, signed in: %d %s", w.Code, w.Body)
	}

	// `ftw claim reset` on the box makes a new code.
	if w := doorCall(s, http.MethodPost, "/api/claim/reset", fromBox, `{}`, ""); w.Code != http.StatusOK {
		t.Fatalf("reset on the box: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodPut, "/api/claim/link", fromLAN, `{"on":true}`, session); !askedToSignIn(w) || claim.info.Link {
		t.Fatalf("a session for the old code: %d %s", w.Code, w.Body)
	}
	if w := doorCall(s, http.MethodPost, "/api/auth/login", fromLAN, `{"password":"`+ownedCode+`"}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("the old code signed in: %d %s", w.Code, w.Body)
	}
	session = signIn(t, s, fromLAN, "abcde fghjk")
	if w := doorCall(s, http.MethodPut, "/api/claim/link", fromLAN, `{"on":true}`, session); w.Code != http.StatusOK || !claim.info.Link {
		t.Fatalf("the new code: %d %s", w.Code, w.Body)
	}
	if lanSessionValid(session) {
		t.Fatal("a code session counts as the house password")
	}

	// With a house password on, the code signs nobody in.
	locked := newLANAuthServer(t)
	enableStoredLANAuth(t, locked)
	locked.deps.Claim = ownedByAnAgent()
	if w := doorCall(locked, http.MethodPost, "/api/auth/login", fromLAN, `{"password":"`+ownedCode+`"}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("the code as a house password: %d %s", w.Code, w.Body)
	}
}

// Wrong codes have a limit for each address, at the house password's pace:
// one guest's guesses lock neither that password nor the owner's device.
// Past the bound, new addresses share one count.
func TestWrongClaimCodesHaveALimitForEachAddress(t *testing.T) {
	resetLANGuesses(t)
	now := time.Now()
	lanGuessNow = func() time.Time { return now }
	s := New(&Deps{Claim: ownedByAnAgent()})
	login := func(remote, code string) int {
		return doorCall(s, http.MethodPost, "/api/auth/login", remote, `{"password":"`+code+`"}`, "").Code
	}
	for range lanGuessLimit {
		login(fromLAN, "0000000000")
	}
	if got := login(fromLAN, ownedCode); got != http.StatusUnauthorized {
		t.Fatalf("the right code through the limit: %d", got)
	}
	if got := login("192.168.1.20:4321", ownedCode); got != http.StatusOK {
		t.Fatalf("the owner's device was locked out: %d", got)
	}
	if !admitLANSecret(func(p string) bool { return p == testHousePassword }, testHousePassword) {
		t.Fatal("wrong claim codes locked the house password")
	}
	now = now.Add(lanGuessCooldown + time.Second)
	if got := login(fromLAN, ownedCode); got != http.StatusOK {
		t.Fatalf("the right code after the pause: %d", got)
	}

	resetLANGuesses(t)
	wrong := func(string) bool { return false }
	for n := range claimGuessClients + 40 {
		client := fmt.Sprintf("10.0.%d.%d", n/250, n%250)
		for range lanGuessLimit {
			admitClaimCode(client, wrong, "x")
		}
	}
	claimGuessMu.Lock()
	kept := len(claimGuesses)
	claimGuessMu.Unlock()
	if kept > claimGuessClients+1 {
		t.Fatalf("the limiter kept %d clients", kept)
	}
	if admitClaimCode("10.9.9.9", func(string) bool { return true }, ownedCode) {
		t.Fatal("a new address past the bound got a fresh count")
	}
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
	// So a proxy on the box that sends Via still meets the door.
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	srv.deps.Claim = ownedByAnAgent()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password",
		strings.NewReader(`{"enabled":true,"password":"`+testHousePassword+`"}`))
	r.RemoteAddr = fromBox
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Via", "1.1 caddy")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if !askedToSignIn(w) || lanPasswordConfigured(srv.deps.State) {
		t.Fatalf("first password through a Via proxy: %d %s", w.Code, w.Body)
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

// The door reads the owner, then the store decides again under its lock: a
// claim that lands in between turns the guest's reset or link into a refusal.
func TestAClaimBetweenTheCheckAndTheResetWins(t *testing.T) {
	resetLANGuesses(t)
	reads := 0
	claim := &stubClaim{info: ClaimInfo{Code: ownedCode, Link: false, Reachable: true}}
	claim.owner = func() string {
		reads++
		if reads > 1 {
			return "device"
		}
		return ""
	}
	s := New(&Deps{Claim: claim})
	if w, _ := claimCall(s, http.MethodPost, "/api/claim/reset", fromLAN, `{}`, false); !askedToSignIn(w) || claim.reset != 0 {
		t.Fatalf("reset as the box became owned: %d %s", w.Code, w.Body)
	}
	reads = 0
	if w, _ := claimCall(s, http.MethodPut, "/api/claim/link", fromLAN, `{"on":true}`, false); !askedToSignIn(w) || claim.info.Link {
		t.Fatalf("link on as the box became owned: %d %s", w.Code, w.Body)
	}
}
