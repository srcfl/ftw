package api

// The claim code on the box's own page (ADR 0014). While the box waits for
// its owner, its welcome page and Settings → Access show the code the owner
// types when their assistant asks, with a switch for the claim link.
//
// Once the box has an owner, a change to who has access needs proof that
// the caller is that owner: the box itself (`ftw claim reset`), or a page
// signed in with the house password, or with the claim code while no
// password is set (signInDoor). A guest on the home network must not reset
// the claim, turn its link on or set the first house password, and then
// claim the box with their own FTW Cloud account. Only a caller with that
// proof reads the code of a box with an owner.
//
// Every route is local: an app session, a proxy or an agent never reaches
// them. With a house password set, Authenticate asks for sign-in here as on
// every other route.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// ClaimAdmin is the box's claim as its page sees it. by names the caller
// for the audit log: "box" or "lan:<address>".
type ClaimAdmin interface {
	// Claim is the claim now, its code included. The routes leave the code
	// out for a caller who may not read it.
	Claim() ClaimInfo
	// SetClaimLink turns the claim link on or off. Without proved it
	// answers ErrClaimOwned rather than turn it on for a box with an owner,
	// decided under the same lock as the change.
	SetClaimLink(by string, on, proved bool) (ClaimInfo, error)
	// ResetClaim removes every agent, clears the lock and makes a new code.
	// Without proved it answers ErrClaimOwned for a box with an owner,
	// decided under the lock that keeps a claim from landing meanwhile.
	ResetClaim(by string, proved bool) (ClaimInfo, error)
	// MatchClaimCode says typed is the box's claim code now.
	MatchClaimCode(typed string) bool
}

// ErrClaimOwned says the box has an owner, and the caller did not prove it
// is that owner.
var ErrClaimOwned = errors.New("api: the box has an owner")

// ClaimInfo is the claim as the page reads it.
type ClaimInfo struct {
	// Code is the claim code as XXXXX-XXXXX. A caller reads it while the
	// box has no owner, or once it has proved it is the owner.
	Code string `json:"code,omitempty"`
	// FromLabel says the code is the one on the box's label.
	FromLabel bool `json:"fromLabel"`
	// LabelRetired says the code on the box's label no longer works: a
	// reset made a new one.
	LabelRetired bool `json:"labelRetired,omitempty"`
	// Owner is "password" while a house password is set, "device" for any
	// other owner, else "".
	Owner string `json:"owner,omitempty"`
	// Link says the claim link is on: the box waits for its owner on FTW
	// Cloud.
	Link bool `json:"link"`
	// LockedUntilMs is when a lock from five wrong codes ends, or 0.
	LockedUntilMs int64 `json:"lockedUntilMs,omitempty"`
	// Waiting says a claim may reach the box now.
	Waiting bool `json:"waiting"`
	// Reachable says this box can take a claim at all: the app link is on
	// and the build names FTW Cloud.
	Reachable bool `json:"reachable"`
}

func (s *Server) claimRoutes() {
	s.handle("GET    /api/claim", Local, s.handleClaim)
	s.handle("PUT    /api/claim/link", Local, s.handleClaimLink, Access)
	s.handle("POST   /api/claim/reset", Local, s.handleClaimReset, Access)
}

// boxItself is a request from the box: loopback, no app session, no proxy
// header and a loopback Host, as the ftw command sends. A reverse proxy on
// the box cannot pass a request from the home network off as one from the
// box, and a page in a browser on the box cannot either, through a name
// rebound to 127.0.0.1. Nor can a .local or .home.arpa name: those name the
// box to the home network.
func boxItself(r *http.Request) bool {
	if !isLoopbackClient(r.RemoteAddr) || appLinkOverSession(r) || hasForwardingHeader(r.Header) {
		return false
	}
	auth, err := parseAuthority(r.Host)
	if err != nil {
		return false
	}
	switch auth.host {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// fromHomeNetwork is a direct request on the home network or from the box:
// a local client and a local Host, no app session. Anything else that
// reached a protected route showed the API token.
func fromHomeNetwork(r *http.Request) bool {
	auth, err := parseAuthority(r.Host)
	return err == nil && isLocalAuthority(auth) && isLocalClient(r.RemoteAddr) && !appLinkOverSession(r)
}

// claimCaller is who calls a claim route. proved says it is the owner: the
// box itself, or signed in.
type claimCaller struct {
	by     string
	proved bool
}

// claimGate admits the box itself and a client on the home network, and
// refuses a wrong house password.
func (s *Server) claimGate(w http.ResponseWriter, r *http.Request) (claimCaller, bool) {
	if s.deps == nil || s.deps.Claim == nil {
		writeAppLinkError(w, http.StatusNotFound, "this box has no claim code")
		return claimCaller{}, false
	}
	auth, err := parseAuthority(r.Host)
	if hasForwardingHeader(r.Header) || appLinkOverSession(r) || err != nil ||
		!isLocalAuthority(auth) || !isLocalClient(r.RemoteAddr) {
		writeAppLinkError(w, http.StatusForbidden, "the claim code is shown on your home network")
		return claimCaller{}, false
	}
	houseOK, checked := lanSecretFrom(r.Context())
	if checked && !houseOK {
		writeAppLinkError(w, http.StatusForbidden, "sign in with the house password")
		return claimCaller{}, false
	}
	if boxItself(r) {
		return claimCaller{by: "box", proved: true}, true
	}
	return claimCaller{by: "lan:" + remoteHost(r), proved: s.signedIn(r)}, true
}

// forCaller leaves the code out for a caller who may not read it.
func forCaller(info ClaimInfo, proved bool) ClaimInfo {
	if info.Owner != "" && !proved {
		info.Code = ""
	}
	return info
}

// claimProofScope is the one place that says which boxes ask the home
// network to sign in before any change to who has access (ADR 0014). Today
// that is every box with an owner and no house password: with the password
// on, Authenticate asks for it on every write. It may narrow later, for
// example to boxes taken through a Cloud claim. The identity store checks
// the owner again under its own lock before a claim reset or link, so a
// narrower rule must reach it too.
func (s *Server) claimProofScope() bool {
	return s.deps != nil && s.deps.Claim != nil && !s.lanAuthEnabled() && s.deps.Claim.Claim().Owner != ""
}

// signInDoor guards every route marked Access, and only those: reads,
// settings and control never meet it (the 29 August rule).
func (s *Server) signInDoor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := s.mux.Handler(r); s.marks[pattern].access && s.signInNeeded(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// signInNeeded refuses, and says so, a request from the home network that
// has not signed in, on a box in claimProofScope. The box itself passes, as
// does anything else: an app session or an API token caller has its own
// proof.
func (s *Server) signInNeeded(w http.ResponseWriter, r *http.Request) bool {
	if !s.claimProofScope() || !fromHomeNetwork(r) || boxItself(r) || s.signedIn(r) {
		return false
	}
	writeSignIn(w)
	return true
}

// writeSignIn asks the page to sign in. The realm is the house password's,
// so the page opens the one sign-in it has.
func writeSignIn(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="ftw-lan"`)
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in first: with the house password, " +
		"or with the claim code on the box's label (ftw claim on the box) if no password is set"})
}

// signedIn says the request proved the house password, or carries a session
// the claim code opened while that code is still the box's.
func (s *Server) signedIn(r *http.Request) bool {
	if ok, _ := lanSecretFrom(r.Context()); ok {
		return true
	}
	token, ok := lanSessionCookieValue(r)
	if !ok || s.deps == nil || s.deps.Claim == nil {
		return false
	}
	sess, ok := lanSessionLookup(token)
	return ok && sess.claim != "" && sess.claim == claimBinding(s.deps.Claim.Claim().Code)
}

// claimBinding ties a session to the claim code it was opened with: a new
// code (ftw claim reset) ends it. It holds no code a reader could type.
func claimBinding(code string) string {
	sum := sha256.Sum256([]byte("ftw-claim-session:" + code))
	return hex.EncodeToString(sum[:])
}

// readClaimBody reads a small JSON body into v. An empty body is no field.
func readClaimBody(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(v)
	if err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body: " + err.Error()})
		return false
	}
	return true
}

func (s *Server) handleClaim(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.claimGate(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, forCaller(s.deps.Claim.Claim(), caller.proved))
}

func (s *Server) handleClaimLink(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.claimGate(w, r)
	if !ok {
		return
	}
	var req struct {
		On *bool `json:"on"`
	}
	if !readClaimBody(w, r, &req) {
		return
	}
	if req.On == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `send {"on": true} or {"on": false}`})
		return
	}
	info, err := s.deps.Claim.SetClaimLink(caller.by, *req.On, caller.proved)
	if errors.Is(err, ErrClaimOwned) {
		writeSignIn(w)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, forCaller(info, caller.proved))
}

func (s *Server) handleClaimReset(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.claimGate(w, r)
	if !ok {
		return
	}
	info, err := s.deps.Claim.ResetClaim(caller.by, caller.proved)
	if errors.Is(err, ErrClaimOwned) {
		writeSignIn(w)
		return
	}
	if err != nil {
		agentError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, forCaller(info, caller.proved))
}
