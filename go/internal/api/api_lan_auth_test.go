package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/state"
)

const testHousePassword = "house-pass-ok"

func resetLANSessions() {
	lanSessionMu.Lock()
	lanSessions = map[string]lanSession{}
	lanSessionNow = time.Now
	lanSessionMu.Unlock()
}

func resetLANGuesses(t *testing.T) {
	t.Helper()
	clearGuesses()
	t.Cleanup(clearGuesses)
}

// clearGuesses clears both guess limiters, the house password's and the
// claim code's, and every LAN session.
func clearGuesses() {
	lanGuessMu.Lock()
	lanGuessFailures = 0
	lanGuessLockedUntil = time.Time{}
	lanGuessNow = time.Now
	lanGuessMu.Unlock()
	claimGuessMu.Lock()
	clear(claimGuesses)
	claimGuessMu.Unlock()
	resetLANSessions()
}

func mustIssueLANSession(t *testing.T) string {
	t.Helper()
	token, err := issueLANSession("")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func lanSessionFromRecorder(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	for _, c := range rr.Result().Cookies() {
		if c.Name == lanSessionCookieName && c.Value != "" {
			return c.Value
		}
	}
	t.Fatalf("missing %s cookie: %q", lanSessionCookieName, rr.Header().Get("Set-Cookie"))
	return ""
}

func enableStoredLANAuth(t *testing.T, srv *Server) {
	t.Helper()
	body := `{"password":"` + testHousePassword + `","enabled":true}`
	post := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password", strings.NewReader(body))
	post.RemoteAddr = "127.0.0.1:43210"
	post.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, post)
	if rr.Code != http.StatusOK {
		t.Fatalf("enable status = %d, body=%s", rr.Code, rr.Body.String())
	}
}

func postLANAuthJSON(srv *Server, method, url, remote, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.RemoteAddr = remote
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

func lanAuthPolicy(secret string) MutationPolicy {
	return MutationPolicy{
		LANAuthEnabled: func() bool { return true },
		VerifyLANSecret: func(got string) bool {
			return got == secret
		},
	}
}

func lanAuthRequest(method, url, remote, auth string) *http.Request {
	req := httptest.NewRequest(method, url, nil)
	req.RemoteAddr = remote
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	return req
}

func serveLANAuth(policy MutationPolicy, req *http.Request, peek func(*http.Request)) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	Authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if peek != nil {
			peek(r)
		}
		w.WriteHeader(http.StatusNoContent)
	}), policy).ServeHTTP(rr, req)
	return rr
}

func TestLANAuthProtectedConfigRequiresBearer(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "")
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (body=%s)", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != `Bearer realm="ftw-lan"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	if !strings.Contains(rr.Body.String(), "valid LAN password required") {
		t.Fatalf("body = %s", rr.Body.String())
	}
}

func TestLANAuthProtectedConfigAcceptsHouseBearer(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	var caller apiauth.Caller
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer "+testHousePassword)
	rr := serveLANAuth(policy, req, func(r *http.Request) {
		caller, _ = apiauth.FromRequest(r)
	})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
	if caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner {
		t.Fatalf("caller = %+v, want LAN owner", caller)
	}
	if !caller.Scopes.Has("ftw.dispatch.write") {
		t.Fatal("owner lost unrestricted scopes")
	}
}

func TestLANAuthProtectedConfigRejectsWrongBearer(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer wrong-password")
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthUnprotectedReadIsViewer(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	var caller apiauth.Caller
	var called bool
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/status", "192.168.1.10:43210", "")
	rr := serveLANAuth(policy, req, func(r *http.Request) {
		called = true
		caller, _ = apiauth.FromRequest(r)
	})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
	if !called {
		t.Fatal("unprotected handler was not called")
	}
	if caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleViewer {
		t.Fatalf("caller = %+v, want LAN viewer", caller)
	}
	if caller.Scopes.Has("ftw.dispatch.write") {
		t.Fatal("viewer was handed owner scopes")
	}
	if !caller.Scopes.Has("ftw.live.read") {
		t.Fatal("viewer lost its live-read scope")
	}
}

func TestLANAuthLoopbackSkipsHousePassword(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	var caller apiauth.Caller
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "127.0.0.1:43210", "")
	rr := serveLANAuth(policy, req, func(r *http.Request) {
		caller, _ = apiauth.FromRequest(r)
	})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
	if caller.Role != apiauth.RoleOwner {
		t.Fatalf("loopback caller = %+v, want owner", caller)
	}

	req = lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "[::1]:43210", "")
	rr = serveLANAuth(policy, req, func(r *http.Request) {
		caller, _ = apiauth.FromRequest(r)
	})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("::1 status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
	if caller.Role != apiauth.RoleOwner {
		t.Fatalf("::1 caller = %+v, want owner", caller)
	}
}

func TestLANAuthDoesNotReplaceAppCaller(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	app := apiauth.Caller{
		Subject: "app:phone1",
		Kind:    apiauth.KindApp,
		Role:    apiauth.RoleOwner,
		Scopes:  apiauth.NewScopeSet(apiauth.RoleScopes[apiauth.RoleOwner]...),
	}
	var got apiauth.Caller
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "")
	req = req.WithContext(apiauth.WithCaller(req.Context(), app))
	rr := serveLANAuth(policy, req, func(r *http.Request) {
		got, _ = apiauth.FromRequest(r)
	})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
	if got.Kind != apiauth.KindApp || got.Subject != app.Subject {
		t.Fatalf("caller = %+v, want the app session", got)
	}
}

func TestLANAuthOffKeepsOpenLAN(t *testing.T) {
	resetLANGuesses(t)
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "")
	rr := serveLANAuth(MutationPolicy{}, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestPrivateLANAddressIsNotLoopback(t *testing.T) {
	if isLoopbackClient("192.168.1.10:43210") {
		t.Fatal("192.168.1.10 treated as loopback")
	}
	if isLoopbackClient("10.0.0.5:80") {
		t.Fatal("10.0.0.5 treated as loopback")
	}
	if isLoopbackClient("172.16.1.1:80") {
		t.Fatal("172.16.1.1 treated as loopback")
	}
	if !isLoopbackClient("127.0.0.1:43210") {
		t.Fatal("127.0.0.1 is loopback")
	}
	if !isLoopbackClient("[::1]:43210") {
		t.Fatal("::1 is loopback")
	}
}

func TestLANAuthGuessLockout(t *testing.T) {
	resetLANGuesses(t)
	now := time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)
	lanGuessNow = func() time.Time { return now }
	policy := lanAuthPolicy(testHousePassword)

	for i := 0; i < lanGuessLimit; i++ {
		req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer wrong")
		rr := serveLANAuth(policy, req, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d status = %d, want 401", i+1, rr.Code)
		}
	}
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer "+testHousePassword)
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("locked correct password status = %d, want 401", rr.Code)
	}

	now = now.Add(lanGuessCooldown + time.Second)
	rr = serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("after cooldown status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthStatusIsReadableWithoutPassword(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/auth/status", "192.168.1.10:43210", "")
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthLoginLogoutAreExempt(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	for _, path := range []string{"/api/auth/login", "/api/auth/logout"} {
		req := httptest.NewRequest(http.MethodPost, "http://ftw.local:8080"+path, strings.NewReader(`{}`))
		req.RemoteAddr = "192.168.1.10:43210"
		req.Header.Set("Content-Type", "application/json")
		rr := serveLANAuth(policy, req, nil)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("%s status = %d, want 204 (body=%s)", path, rr.Code, rr.Body.String())
		}
	}
}

func TestLANAuthDoesNotOverrideRemoteToken(t *testing.T) {
	resetLANGuesses(t)
	policy := MutationPolicy{
		RequireTokenForRemote: true,
		Token:                 testMutationToken,
		LANAuthEnabled:        func() bool { return true },
		VerifyLANSecret:       func(string) bool { return false },
	}
	req := httptest.NewRequest(http.MethodGet, "https://ftw.example.com/api/config", nil)
	req.RemoteAddr = "203.0.113.10:43210"
	req.Header.Set("Origin", "https://ftw.example.com")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Authorization", "Bearer "+testMutationToken)
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("public host + API token status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthAcceptsAPIToken(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	policy.Token = testMutationToken
	var caller apiauth.Caller
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer "+testMutationToken)
	rr := serveLANAuth(policy, req, func(r *http.Request) {
		caller, _ = apiauth.FromRequest(r)
	})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
	if caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner {
		t.Fatalf("caller = %+v, want LAN owner", caller)
	}

	req = httptest.NewRequest(http.MethodPost, "http://ftw.local:8080/api/restart", strings.NewReader(`{}`))
	req.RemoteAddr = "192.168.1.10:43210"
	req.Header.Set("Authorization", "Bearer "+testMutationToken)
	req.Header.Set("Content-Type", "application/json")
	rr = serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("mutation status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthAcceptsAPITokenWhenHousePasswordDoesNotMatch(t *testing.T) {
	resetLANGuesses(t)
	policy := MutationPolicy{
		Token:          testMutationToken,
		LANAuthEnabled: func() bool { return true },
		VerifyLANSecret: func(string) bool {
			t.Fatal("API token hashed as house password")
			return false
		},
	}
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer "+testMutationToken)
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthWrongAPITokenDoesNotLockOwnerCookie(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	policy.Token = testMutationToken
	cookie := mustIssueLANSession(t)

	for i := 0; i < lanGuessLimit; i++ {
		req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer wrong-api-token")
		rr := serveLANAuth(policy, req, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("wrong token %d status = %d, want 401", i+1, rr.Code)
		}
	}

	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "")
	req.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: cookie})
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("owner cookie after wrong API token status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}

	req = lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer "+testHousePassword)
	rr = serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("house password after wrong API token status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthNilVerifyIsOff(t *testing.T) {
	resetLANGuesses(t)
	policy := MutationPolicy{LANAuthEnabled: func() bool { return true }}
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer "+testHousePassword)
	rr := serveLANAuth(policy, req, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 when VerifyLANSecret is nil", rr.Code)
	}
}

func newLANAuthServer(t *testing.T) *Server {
	t.Helper()
	return newLANAuthServerAt(t, filepath.Join(t.TempDir(), "state.db"))
}

func newLANAuthServerAt(t *testing.T, statePath string) *Server {
	t.Helper()
	st, err := state.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &config.Config{API: config.API{Port: 8080}, Site: config.Site{SmoothingAlpha: .3}, Fuse: config.Fuse{MaxAmps: 16, Phases: 3, Voltage: 230}}
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err = config.InitializeStorage(cfgPath, statePath, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(&Deps{
		State:      st,
		Cfg:        cfg,
		CfgMu:      &sync.RWMutex{},
		ConfigPath: cfgPath,
		SaveConfig: func(path string, cfg *config.Config) error { return config.SaveStored(st, path, cfg) },
		WebDir:     t.TempDir(),
		MutationPolicy: MutationPolicy{
			LANAuthEnabled: func() bool {
				return cfg.API.LANAuth
			},
			VerifyLANSecret: func(secret string) bool {
				return VerifyStoredLANSecret(st, secret)
			},
		},
	})
	return srv
}

func TestAuthPasswordEnableAndStatus(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/auth/status", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("initial status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var status struct {
		LANAuth    bool `json:"lan_auth"`
		Configured bool `json:"configured"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.LANAuth || status.Configured {
		t.Fatalf("initial status = %+v, want both false", status)
	}

	empty := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password", strings.NewReader(`{"password":"","enabled":true}`))
	empty.RemoteAddr = "127.0.0.1:43210"
	empty.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, empty)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("empty enable status = %d, want 400 (body=%s)", rr.Code, rr.Body.String())
	}

	long := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password",
		strings.NewReader(`{"password":"`+strings.Repeat("x", maxLANPasswordLen+1)+`","enabled":true}`))
	long.RemoteAddr = "127.0.0.1:43210"
	long.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, long)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("over-long enable status = %d, want 400 (body=%s)", rr.Code, rr.Body.String())
	}

	// The first password may come from a LAN device: while the lock is off
	// it is already an owner. Choosing it signs that browser in.
	body := `{"password":"` + testHousePassword + `","enabled":true}`
	lanEnable := httptest.NewRequest(http.MethodPost, "http://ftw.local:8080/api/auth/password", strings.NewReader(body))
	lanEnable.RemoteAddr = "192.168.1.10:43210"
	lanEnable.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, lanEnable)
	if rr.Code != http.StatusOK {
		t.Fatalf("first LAN enable status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"signed_in":true`) {
		t.Fatalf("first LAN enable should sign the browser in: %s", rr.Body.String())
	}
	cookie := lanSessionFromRecorder(t, rr)
	signedIn := httptest.NewRequest(http.MethodGet, "http://ftw.local:8080/api/config", nil)
	signedIn.RemoteAddr = "192.168.1.10:43210"
	signedIn.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: cookie})
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, signedIn)
	if rr.Code != http.StatusOK {
		t.Fatalf("signed-in config read = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/auth/status", nil)
	req.RemoteAddr = "192.168.1.10:43210"
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("enabled status = %d, body=%s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.LANAuth || !status.Configured {
		t.Fatalf("enabled status = %+v, want both true", status)
	}

	blocked := httptest.NewRequest(http.MethodPost, "http://ftw.local:8080/api/auth/password", strings.NewReader(`{"enabled":false}`))
	blocked.RemoteAddr = "192.168.1.10:43210"
	blocked.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, blocked)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("LAN disable without secret status = %d, want 401 (body=%s)", rr.Code, rr.Body.String())
	}

	encoded, ok := srv.deps.State.LoadConfig(lanAuthPasswordKey)
	if !ok || !strings.Contains(encoded, "$argon2id$") {
		t.Fatalf("stored hash = %q, want argon2id encoding", encoded)
	}
}

// Where the request comes from does not decide who may set the first
// password: a LAN device, a published Docker port and the box itself all
// may, and each is signed in. Afterwards the password is what counts.
func TestTheFirstHousePasswordFromAnyAddress(t *testing.T) {
	for _, remote := range []string{"192.168.1.10:43210", "172.17.0.1:43210", "127.0.0.1:43210", "[::1]:43210"} {
		t.Run(remote, func(t *testing.T) {
			resetLANGuesses(t)
			srv := newLANAuthServer(t)
			body := `{"password":"` + testHousePassword + `","enabled":true}`
			rr := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/password", remote, body)
			if rr.Code != http.StatusOK {
				t.Fatalf("first enable = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
			}
			if token := lanSessionFromRecorder(t, rr); !lanSessionValid(token) {
				t.Fatal("the browser that chose the password is not signed in")
			}

			// Someone else on the network cannot change it without it.
			again := `{"password":"another-house-pass","enabled":true}`
			rr = postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/password", "192.168.1.77:5000", again)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("second device changing it = %d, want 401 (body=%s)", rr.Code, rr.Body.String())
			}
			if !VerifyStoredLANSecret(srv.deps.State, testHousePassword) {
				t.Fatal("the first password was replaced")
			}
		})
	}
}

// Two first enables race: Authenticate let both in while the lock was off,
// and the write lock serialises them. The second proved nothing once the
// lock is on, so it may not replace the first browser's password.
func TestASecondFirstEnableCannotReplaceTheFirst(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	first := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/password", "192.168.1.10:43210",
		`{"password":"`+testHousePassword+`","enabled":true}`)
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d (body=%s)", first.Code, first.Body.String())
	}
	// The second request as the handler sees it after Authenticate ran with
	// the lock still off: a LAN owner with no proof on its context.
	for _, body := range []string{`{"password":"visitor-pass","enabled":true}`, `{"enabled":false}`} {
		late := httptest.NewRequest(http.MethodPost, "http://ftw.local:8080/api/auth/password", strings.NewReader(body))
		late.RemoteAddr = "192.168.1.77:5000"
		late.Header.Set("Content-Type", "application/json")
		late = late.WithContext(apiauth.WithCaller(late.Context(), localCaller(late)))
		rr := httptest.NewRecorder()
		srv.handleAuthPassword(rr, late)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s after the lock came on = %d, want 401 (body=%s)", body, rr.Code, rr.Body.String())
		}
	}
	if !VerifyStoredLANSecret(srv.deps.State, testHousePassword) || !srv.deps.Cfg.API.LANAuth {
		t.Fatal("the late request changed the lock")
	}
}

// The box itself may replace a password it never proved, as it may change
// any setting, but that does not sign it in. Signed in, it stays signed in.
func TestTheBoxItselfChangingThePasswordEarnsNoSignIn(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	enableStoredLANAuth(t, srv)
	rr := postLANAuthJSON(srv, http.MethodPost, "http://127.0.0.1:8080/api/auth/password", "127.0.0.1:43210",
		`{"password":"replaced-on-the-box","enabled":true}`)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), `"signed_in":true`) {
		t.Fatalf("unproved change on the box = %d %s, want 200 without a sign-in", rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == lanSessionCookieName && c.Value != "" {
			t.Fatal("an unproved change set a session cookie")
		}
	}

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password",
		strings.NewReader(`{"password":"changed-while-signed-in","enabled":true}`))
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer replaced-on-the-box")
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"signed_in":true`) {
		t.Fatalf("proved change on the box = %d %s, want a sign-in", rr.Code, rr.Body.String())
	}
}

// The browser on the box itself signs in with the cookie, and that cookie
// lets it widen an assistant's access.
func TestACookieOnTheBoxItselfCanWiden(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	srv.deps.Agents = newStubAgents("")
	rr := postLANAuthJSON(srv, http.MethodPost, "http://127.0.0.1:8080/api/auth/password", "127.0.0.1:43210",
		`{"password":"`+testHousePassword+`","enabled":true}`)
	token := lanSessionFromRecorder(t, rr)
	list := func(cookie string) bool {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/agents", nil)
		req.RemoteAddr = "127.0.0.1:43210"
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: cookie})
		}
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		var got struct {
			Box AgentFacts `json:"box"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &got)
		return got.Box.Widen
	}
	if !list(token) {
		t.Fatal("the box's own browser, signed in, cannot widen")
	}
	if list("") {
		t.Fatal("the box itself widens without signing in")
	}
}

// An app session reaches the box looking like loopback. Its own key proves
// it; a house password in its headers is never read.
func TestAnAppSessionNeverPresentsTheHousePassword(t *testing.T) {
	resetLANGuesses(t)
	req := sessionRequest(http.MethodGet, "/api/agents", "")
	req.Header.Set("Authorization", "Bearer "+testHousePassword)
	ok, after := resolveLANSecret(req, lanAuthPolicy(testHousePassword))
	if _, checked := lanSecretFrom(after.Context()); ok || checked {
		t.Fatalf("a session's header was read as the house password: ok %v checked %v", ok, checked)
	}
}

// How long the password is, is the owner's choice: the page warns about a
// short one, and the box takes it.
func TestAShortHousePasswordIsTheOwnersChoice(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	rr := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/password", "192.168.1.10:43210", `{"password":"1234","enabled":true}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("short password = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if !VerifyStoredLANSecret(srv.deps.State, "1234") {
		t.Fatal("the short password does not sign in")
	}
	if _, err := HashInitialLANPassword("1234"); err != nil {
		t.Fatalf("a new box refused a short password: %v", err)
	}
	if _, err := HashInitialLANPassword(""); err == nil {
		t.Fatal("a new box took an empty password")
	}
}

// Turning the lock off, as ftw password reset does from the box, signs
// nobody in and ends every session.
func TestTurningTheHousePasswordOffSignsNobodyIn(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	body := `{"password":"` + testHousePassword + `","enabled":true}`
	rr := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/password", "192.168.1.10:43210", body)
	token := lanSessionFromRecorder(t, rr)
	rr = postLANAuthJSON(srv, http.MethodPost, "http://127.0.0.1:8080/api/auth/password", "127.0.0.1:43210", `{"enabled":false}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("disable = %d (body=%s)", rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == lanSessionCookieName && c.Value != "" {
			t.Fatal("turning the lock off set a session cookie")
		}
	}
	if lanSessionValid(token) {
		t.Fatal("a session outlived turning the lock off")
	}
}

func TestPostConfigCannotEnableLANAuth(t *testing.T) {
	srv, _, cfg := postConfigServer(t, nil)
	body := strings.Replace(firstSiteMeterConfig, `"api": {"port": 8080}`, `"api": {"port": 8080, "lan_auth": true}`, 1)
	if code := postConfig(t, srv, body); code != 200 {
		t.Fatalf("POST /api/config = %d, want 200", code)
	}
	if cfg.API.LANAuth {
		t.Fatal("config POST turned lan_auth on; only /api/auth/password may do that")
	}
}

func TestGetConfigDoesNotContainLANPasswordHash(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	body := `{"password":"` + testHousePassword + `","enabled":true}`
	post := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password", strings.NewReader(body))
	post.RemoteAddr = "127.0.0.1:43210"
	post.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, post)
	if rr.Code != http.StatusOK {
		t.Fatalf("enable status = %d, body=%s", rr.Code, rr.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("config status = %d, body=%s", rr.Code, rr.Body.String())
	}
	raw := rr.Body.String()
	if strings.Contains(raw, "$argon2id$") || strings.Contains(raw, testHousePassword) {
		t.Fatalf("config leaked the house secret: %s", raw)
	}
	if !strings.Contains(raw, `"lan_auth":true`) {
		t.Fatalf("config missing lan_auth flag: %s", raw)
	}

	onDisk, err := os.ReadFile(srv.deps.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "$argon2id$") || strings.Contains(string(onDisk), testHousePassword) {
		t.Fatalf("config.yaml leaked the house secret: %s", onDisk)
	}
}

// The app passthrough builds its requests with a loopback RemoteAddr. An
// owner's session, even with a step-up, is not the box, so it cannot be the
// one that first turns the house password on.
func TestAuthPasswordFirstEnableRefusedOverAppSession(t *testing.T) {
	resetLANGuesses(t)
	lan := newLANAuthServer(t)
	rig := newAppSession(t, apiauth.RoleOwner, func(d *Deps) {
		d.State = lan.deps.State
		d.Cfg = lan.deps.Cfg
		d.CfgMu = lan.deps.CfgMu
		d.ConfigPath = lan.deps.ConfigPath
		d.SaveConfig = lan.deps.SaveConfig
		d.MutationPolicy = lan.deps.MutationPolicy
	})

	body := []byte(`{"password":"` + testHousePassword + `","enabled":true}`)
	status, code, raw := rig.call(t, 1, appproto.APIReq{
		Method: appproto.APIPost, Path: "/api/auth/password", Body: body, StepUp: true,
	})
	if status != http.StatusForbidden {
		t.Fatalf("session first enable = %d %q (body=%s), want 403", status, code, raw)
	}
	if lan.deps.Cfg.API.LANAuth || lanPasswordConfigured(lan.deps.State) {
		t.Fatal("an app session turned the house password on")
	}

	// The box itself still can.
	enableStoredLANAuth(t, lan)
}

func TestAuthPasswordDisableClearsHash(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	body := `{"password":"` + testHousePassword + `","enabled":true}`
	post := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password", strings.NewReader(body))
	post.RemoteAddr = "127.0.0.1:43210"
	post.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, post)
	if rr.Code != http.StatusOK {
		t.Fatalf("enable status = %d, body=%s", rr.Code, rr.Body.String())
	}

	disable := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/auth/password", strings.NewReader(`{"enabled":false}`))
	disable.RemoteAddr = "127.0.0.1:43210"
	disable.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, disable)
	if rr.Code != http.StatusOK {
		t.Fatalf("disable status = %d, body=%s", rr.Code, rr.Body.String())
	}
	if lanPasswordConfigured(srv.deps.State) {
		t.Fatal("hash still stored after disable")
	}
	if srv.deps.Cfg.API.LANAuth {
		t.Fatal("lan_auth still set after disable")
	}
}

func TestLANPasswordHashRoundTrip(t *testing.T) {
	encoded, err := hashLANPassword(testHousePassword)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$") {
		t.Fatalf("encoded = %q", encoded)
	}
	if !verifyLANPassword(encoded, testHousePassword) {
		t.Fatal("correct password rejected")
	}
	if verifyLANPassword(encoded, "wrong-password") {
		t.Fatal("wrong password accepted")
	}
}

func TestLANAuthProtectedConfigAcceptsSessionCookie(t *testing.T) {
	resetLANGuesses(t)
	token := mustIssueLANSession(t)
	var caller apiauth.Caller
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "")
	req.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: token})
	rr := serveLANAuth(lanAuthPolicy(testHousePassword), req, func(r *http.Request) {
		caller, _ = apiauth.FromRequest(r)
	})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", rr.Code, rr.Body.String())
	}
	if caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner {
		t.Fatalf("caller = %+v, want LAN owner", caller)
	}
}

func TestLANAuthProtectedConfigRejectsUnknownCookie(t *testing.T) {
	resetLANGuesses(t)
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "")
	req.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"})
	rr := serveLANAuth(lanAuthPolicy(testHousePassword), req, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestLANAuthBearerWinsOverSessionCookie(t *testing.T) {
	resetLANGuesses(t)
	token := mustIssueLANSession(t)
	req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080/api/config", "192.168.1.10:43210", "Bearer wrong-password")
	req.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: token})
	rr := serveLANAuth(lanAuthPolicy(testHousePassword), req, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 when Bearer is present and wrong (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestAuthLoginSetsCookieAndConfigSucceeds(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	enableStoredLANAuth(t, srv)

	rr := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/login", "192.168.1.10:43210",
		`{"password":"`+testHousePassword+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"status":"ok"`) {
		t.Fatalf("login body = %s", rr.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rr.Result().Cookies() {
		if c.Name == lanSessionCookieName {
			cookie = c
			break
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatalf("missing session cookie: %q", rr.Header().Get("Set-Cookie"))
	}
	if !cookie.HttpOnly {
		t.Fatal("session cookie is not HttpOnly")
	}
	if cookie.Path != "/" {
		t.Fatalf("cookie Path = %q, want /", cookie.Path)
	}
	if cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie SameSite = %v, want Strict", cookie.SameSite)
	}
	if cookie.Secure {
		t.Fatal("session cookie must not set Secure (LAN is http)")
	}
	if cookie.MaxAge != int(lanSessionTTL/time.Second) {
		t.Fatalf("cookie MaxAge = %d, want %d", cookie.MaxAge, int(lanSessionTTL/time.Second))
	}
	raw := rr.Header().Get("Set-Cookie")
	if strings.Contains(strings.ToLower(raw), "secure") {
		t.Fatalf("Set-Cookie advertised Secure: %q", raw)
	}

	req := httptest.NewRequest(http.MethodGet, "http://ftw.local:8080/api/config", nil)
	req.RemoteAddr = "192.168.1.10:43210"
	req.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: cookie.Value})
	got := httptest.NewRecorder()
	srv.Handler().ServeHTTP(got, req)
	if got.Code != http.StatusOK {
		t.Fatalf("config with session cookie status = %d, want 200 (body=%s)", got.Code, got.Body.String())
	}
	if !strings.Contains(got.Body.String(), `"lan_auth":true`) {
		t.Fatalf("config body = %s", got.Body.String())
	}
}

func TestAuthLoginWrongPasswordNoCookie(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	enableStoredLANAuth(t, srv)

	rr := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/login", "192.168.1.10:43210",
		`{"password":"wrong-password"}`)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("login status = %d, want 401 (body=%s)", rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == lanSessionCookieName && c.Value != "" {
			t.Fatalf("wrong password set a session cookie: %+v", c)
		}
	}
}

func TestAuthLoginRejectedWhenDisabled(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	rr := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/login", "192.168.1.10:43210",
		`{"password":"`+testHousePassword+`"}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("login while off status = %d, want 400 (body=%s)", rr.Code, rr.Body.String())
	}
}

func TestAuthLogoutThenConfigUnauthorized(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	enableStoredLANAuth(t, srv)

	login := postLANAuthJSON(srv, http.MethodPost, "http://ftw.local:8080/api/auth/login", "192.168.1.10:43210",
		`{"password":"`+testHousePassword+`"}`)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d, body=%s", login.Code, login.Body.String())
	}
	token := lanSessionFromRecorder(t, login)

	logout := httptest.NewRequest(http.MethodPost, "http://ftw.local:8080/api/auth/logout", strings.NewReader(`{}`))
	logout.RemoteAddr = "192.168.1.10:43210"
	logout.Header.Set("Content-Type", "application/json")
	logout.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: token})
	out := httptest.NewRecorder()
	srv.Handler().ServeHTTP(out, logout)
	if out.Code != http.StatusOK {
		t.Fatalf("logout status = %d, want 200 (body=%s)", out.Code, out.Body.String())
	}
	cleared := false
	for _, c := range out.Result().Cookies() {
		if c.Name == lanSessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared && !strings.Contains(out.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("logout did not clear cookie: %q", out.Header().Get("Set-Cookie"))
	}

	req := httptest.NewRequest(http.MethodGet, "http://ftw.local:8080/api/config", nil)
	req.RemoteAddr = "192.168.1.10:43210"
	req.AddCookie(&http.Cookie{Name: lanSessionCookieName, Value: token})
	got := httptest.NewRecorder()
	srv.Handler().ServeHTTP(got, req)
	if got.Code != http.StatusUnauthorized {
		t.Fatalf("config after logout status = %d, want 401 (body=%s)", got.Code, got.Body.String())
	}
}
