package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/protocol"
)

// stubClaim is a claim whose owner owner names, or info.Owner without it.
type stubClaim struct {
	info  ClaimInfo
	owner func() string
	by    []string
	reset int
}

func (c *stubClaim) Claim() ClaimInfo {
	info := c.info
	if c.owner != nil {
		info.Owner = c.owner()
	}
	return info
}

// SetClaimLink and ResetClaim refuse an owned box without proof, as the
// identity does under its lock.
func (c *stubClaim) SetClaimLink(by string, on, proved bool) (ClaimInfo, error) {
	if on && !proved && c.Claim().Owner != "" {
		return c.Claim(), appenroll.ErrClaimOwned
	}
	c.by = append(c.by, by)
	c.info.Link, c.info.Waiting = on, on
	return c.Claim(), nil
}

func (c *stubClaim) ResetClaim(by string, proved bool) (ClaimInfo, error) {
	if !proved && c.Claim().Owner != "" {
		return c.Claim(), appenroll.ErrClaimOwned
	}
	c.by = append(c.by, by)
	c.reset++
	c.info.Code, c.info.FromLabel, c.info.LabelRetired = "ABCDE-FGHJK", false, true
	return c.Claim(), nil
}

func (c *stubClaim) MatchClaimCode(typed string) bool {
	got, err := protocol.NormalizeBoxClaimCode(typed)
	want, _ := protocol.NormalizeBoxClaimCode(c.info.Code)
	return err == nil && got == want
}

func serveClaim(s *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestClaimRoutesShowSwitchAndReset(t *testing.T) {
	claim := &stubClaim{info: ClaimInfo{Code: "7K2PQ-9XM4D", FromLabel: true, Link: true, Waiting: true, Reachable: true}}
	s := New(&Deps{Claim: claim})

	w := serveClaim(s, localRequest(http.MethodGet, "/api/claim", ""))
	var got ClaimInfo
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Code != "7K2PQ-9XM4D" || !got.Waiting {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("the code may be cached")
	}

	off := localRequest(http.MethodPut, "/api/claim/link", `{"on":false}`)
	off.Header.Set("Content-Type", "application/json")
	w = serveClaim(s, off)
	if w.Code != http.StatusOK || claim.info.Link || claim.by[0] != "lan:192.168.1.5" {
		t.Fatalf("link off: %d %s %v", w.Code, w.Body, claim.by)
	}
	empty := localRequest(http.MethodPut, "/api/claim/link", `{}`)
	empty.Header.Set("Content-Type", "application/json")
	if w := serveClaim(s, empty); w.Code != http.StatusBadRequest {
		t.Fatalf("no answer: %d", w.Code)
	}

	r := localRequest(http.MethodPost, "/api/claim/reset", "")
	r.Host, r.RemoteAddr = "localhost:8080", "127.0.0.1:5555"
	if w := serveClaim(s, r); w.Code != http.StatusOK || claim.reset != 1 || claim.by[1] != "box" {
		t.Fatalf("reset from the box: %d %v", w.Code, claim.by)
	}
}

// The code is for the home network: never through an app session, a proxy
// or an address outside the house.
func TestClaimRoutesAreLocal(t *testing.T) {
	s := New(&Deps{Claim: &stubClaim{info: ClaimInfo{Code: "7K2PQ-9XM4D"}}})
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/claim"},
		{http.MethodPut, "/api/claim/link"},
		{http.MethodPost, "/api/claim/reset"},
	} {
		if facts := s.Route(httptest.NewRequest(c.method, c.path, nil)); facts.Tier != apiauth.TierLocal {
			t.Errorf("%s %s is %q", c.method, c.path, facts.Tier)
		}
	}
	session := sessionRequest(http.MethodGet, "/api/claim", "")
	if w := serveClaim(s, session); w.Code != http.StatusForbidden {
		t.Fatalf("over a session: %d", w.Code)
	}
	proxied := localRequest(http.MethodGet, "/api/claim", "")
	proxied.Header.Set("X-Forwarded-For", "203.0.113.9")
	if w := serveClaim(s, proxied); w.Code != http.StatusForbidden {
		t.Fatalf("through a proxy: %d", w.Code)
	}
	outside := localRequest(http.MethodGet, "/api/claim", "")
	outside.RemoteAddr = "203.0.113.9:4444"
	if w := serveClaim(s, outside); w.Code != http.StatusForbidden {
		t.Fatalf("from outside: %d", w.Code)
	}
	if w := serveClaim(New(&Deps{}), localRequest(http.MethodGet, "/api/claim", "")); w.Code != http.StatusNotFound {
		t.Fatalf("no claim: %d", w.Code)
	}
}

// With a house password a LAN client signs in first, as on every route.
func TestClaimRoutesNeedSignInWithLANAuthOn(t *testing.T) {
	resetLANGuesses(t)
	policy := lanAuthPolicy(testHousePassword)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/claim"},
		{http.MethodPut, "/api/claim/link"},
		{http.MethodPost, "/api/claim/reset"},
	} {
		if rr := serveLANAuth(policy, lanAuthRequest(c.method, "http://ftw.local:8080"+c.path, "192.168.1.5:1234", ""), nil); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without sign-in: %d", c.method, c.path, rr.Code)
		}
	}
}

// claimCall sends a JSON request from remote, through a proxy when proxied.
func claimCall(s *Server, method, path, remote, body string, proxied bool) (*httptest.ResponseRecorder, ClaimInfo) {
	host := "http://192.168.1.1:8080"
	if strings.HasPrefix(remote, "127.") {
		host = "http://127.0.0.1:8080"
	}
	r := httptest.NewRequest(method, host+path, strings.NewReader(body))
	r.RemoteAddr = remote
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if proxied {
		r.Header.Set("X-Forwarded-For", "192.168.1.66")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var info ClaimInfo
	_ = json.Unmarshal(w.Body.Bytes(), &info)
	return w, info
}

const (
	fromLAN = "192.168.1.66:4321"
	fromBox = "127.0.0.1:5555"
)

// A guest must not set the first house password on a box an assistant
// owns, then reset the claim with it. The owner signs in with the code.
func TestFirstHousePasswordOnAnOwnedBoxNeedsSignIn(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	srv.deps.Claim = ownedByAnAgent()
	choose := `{"enabled":true,"password":"` + testHousePassword + `"}`
	if w := doorCall(srv, http.MethodPost, "/api/auth/password", fromLAN, choose, ""); !askedToSignIn(w) || lanPasswordConfigured(srv.deps.State) {
		t.Fatalf("first password from a guest: %d %s", w.Code, w.Body)
	}
	session := signIn(t, srv, fromLAN, ownedCode)
	w := doorCall(srv, http.MethodPost, "/api/auth/password", fromLAN, choose, session)
	if w.Code != http.StatusOK || !lanPasswordConfigured(srv.deps.State) {
		t.Fatalf("first password signed in with the code: %d %s", w.Code, w.Body)
	}
	// The browser goes on with a house password session; the code's ended.
	if lanSessionValid(session) || !lanSessionValid(lanSessionFromRecorder(t, w)) {
		t.Fatal("the code session outlived the house password")
	}

	// A box with no owner takes its first password from anyone at home.
	free := newLANAuthServer(t)
	free.deps.Claim = &stubClaim{info: ClaimInfo{Code: ownedCode}}
	if w := doorCall(free, http.MethodPost, "/api/auth/password", fromLAN, choose, ""); w.Code != http.StatusOK {
		t.Fatalf("first password on a box with no owner: %d %s", w.Code, w.Body)
	}
}

// The box image's last way in (ftw-box-reset.service): on the box,
// `ftw password reset` then `ftw claim reset` work on a box with an owner
// and a house password, and the answer carries the new code. From the home
// network, without proof, neither does.
func TestTheBoxResetsPasswordAndClaimOverLoopback(t *testing.T) {
	resetLANGuesses(t)
	srv := newLANAuthServer(t)
	// A phone stays paired: the box keeps an owner through both resets.
	claim := &stubClaim{info: ClaimInfo{Code: "7K2PQ-9XM4D", FromLabel: true, Reachable: true}}
	claim.owner = func() string {
		if lanPasswordConfigured(srv.deps.State) {
			return "password"
		}
		return "device"
	}
	srv.deps.Claim = claim
	if w, _ := claimCall(srv, http.MethodPost, "/api/auth/password", fromBox, `{"enabled":true,"password":"`+testHousePassword+`"}`, false); w.Code != http.StatusOK {
		t.Fatalf("set the password: %d %s", w.Code, w.Body)
	}

	// From the home network without the password: both refused, by
	// Authenticate while the password is on.
	if w, _ := claimCall(srv, http.MethodPost, "/api/auth/password", fromLAN, `{"enabled":false}`, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("password reset from the home network: %d %s", w.Code, w.Body)
	}
	if w, _ := claimCall(srv, http.MethodPost, "/api/claim/reset", fromLAN, `{}`, false); w.Code != http.StatusUnauthorized || claim.reset != 0 {
		t.Fatalf("claim reset from the home network: %d %s", w.Code, w.Body)
	}
	// A proxy on the box does not make a request the box's own.
	if w, _ := claimCall(srv, http.MethodPost, "/api/auth/password", fromBox, `{"enabled":false}`, true); w.Code != http.StatusUnauthorized {
		t.Fatalf("password reset through a proxy on the box: %d %s", w.Code, w.Body)
	}

	// On the box: ftw password reset.
	if w, _ := claimCall(srv, http.MethodPost, "/api/auth/password", fromBox, `{"enabled":false}`, false); w.Code != http.StatusOK || lanPasswordConfigured(srv.deps.State) {
		t.Fatalf("password reset on the box: %d %s", w.Code, w.Body)
	}
	// The box still has an owner; from the home network, without sign-in,
	// the claim reset and a new first password stay refused.
	if w, _ := claimCall(srv, http.MethodPost, "/api/claim/reset", fromLAN, `{}`, false); !askedToSignIn(w) || claim.reset != 0 {
		t.Fatalf("claim reset from the home network, password gone: %d %s", w.Code, w.Body)
	}
	if w, _ := claimCall(srv, http.MethodPost, "/api/auth/password", fromLAN, `{"enabled":true,"password":"guest"}`, false); !askedToSignIn(w) {
		t.Fatalf("guest's first password: %d %s", w.Code, w.Body)
	}
	if w, _ := claimCall(srv, http.MethodPost, "/api/claim/reset", fromBox, `{}`, true); !askedToSignIn(w) || claim.reset != 0 {
		t.Fatalf("claim reset through a proxy on the box: %d %s", w.Code, w.Body)
	}

	// On the box: ftw claim reset. The answer carries the new code.
	w, got := claimCall(srv, http.MethodPost, "/api/claim/reset", fromBox, `{}`, false)
	if w.Code != http.StatusOK || claim.reset != 1 || got.Code != "ABCDE-FGHJK" || got.Owner != "device" {
		t.Fatalf("claim reset on the box: %d %s", w.Code, w.Body)
	}
}

// No agent reads the claim, even if a later change lists the route.
func TestNoAgentReadsTheClaim(t *testing.T) {
	agentLocalReads["/api/claim"] = true
	t.Cleanup(func() { delete(agentLocalReads, "/api/claim") })
	for _, tier := range []apiauth.Tier{apiauth.TierLocal, apiauth.TierRead} {
		if agentReadMark("GET /api/claim", routeMark{tier: tier}) {
			t.Fatalf("an agent reads the claim at tier %q", tier)
		}
	}
	if !agentReadMark("GET /api/config", routeMark{tier: apiauth.TierLocal}) {
		t.Fatal("the guard took a listed read too")
	}
}
