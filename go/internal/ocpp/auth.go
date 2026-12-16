package ocpp

// Who may speak, as whom, and from where.
//
// Three gates sit in front of a charge point, and they answer different
// questions. Basic auth proves knowledge of a secret. The identity binding
// below proves the connection is entitled to the identity it claims. The
// quarantine in handlers.go decides whether an authenticated, entitled charger
// is part of this site at all.
//
// The library hands us two callbacks. SetBasicAuthHandler sees the credential
// but not the identity; SetCheckClientHandler sees the identity and the whole
// HTTP request — including the credential, the local address the connection
// landed on, and any client certificate. Everything that needs both therefore
// happens in checkClient, which the library calls immediately after basic auth
// and before the WebSocket upgrade.
//
// In front of both sits handshake.go, which sees each request first. It takes
// a password carried in the address for chargers that have no field for one,
// and it logs every refusal, because the library logs none.

import (
	"crypto/subtle"
	"crypto/x509"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// authorizer holds the credentials and the interface restriction for one
// listener. The zero value authorizes everything, which is what an OCPP
// section with no username configured asks for.
type authorizer struct {
	// sharedUser and sharedPass are the site-wide credential. Every charge
	// point without one of its own uses it.
	sharedUser string
	sharedPass string

	// perCharger maps a charge point identity to its own password. A
	// charger listed here must present that password AND connect under
	// that identity — see checkClient. This is what makes an adopted
	// charger un-impersonable by anything holding only the shared secret.
	// When mTLS is on, the password is an additional gate, not the only one.
	perCharger map[string]string

	// requireClientCert is set when a client CA is configured. The TLS
	// stack has already checked the CA; checkClient then requires the
	// certificate's CN or DNS SAN to be the identity in the URL.
	requireClientCert bool

	// bindIP is the address the operator asked the listener to serve on.
	// Nil, unspecified (0.0.0.0 / ::) means every interface.
	bindIP net.IP

	// refusals keeps a charger that retries every few seconds from
	// filling the log with the same refusal. Both listeners share it.
	refusals *refusalLog
}

// newAuthorizer builds the gate for a listener from config.
func newAuthorizer(cfg *Config) *authorizer {
	a := &authorizer{
		sharedUser: cfg.Username,
		sharedPass: cfg.Password,
		refusals:   newRefusalLog(),
	}
	if len(cfg.ChargerSecrets) > 0 {
		a.perCharger = make(map[string]string, len(cfg.ChargerSecrets))
		for id, pass := range cfg.ChargerSecrets {
			if id != "" && pass != "" {
				a.perCharger[id] = pass
			}
		}
	}
	if ip := net.ParseIP(cfg.Bind); ip != nil && !ip.IsUnspecified() {
		a.bindIP = ip
	}
	if cfg.TLS != nil && cfg.TLS.ClientCAFile != "" {
		a.requireClientCert = true
	}
	return a
}

// requiresCredential reports whether any credential is configured at all.
//
// The library treats a registered basic-auth handler as "credentials are
// mandatory" and answers 401 to a charger that sends none, so the handler must
// stay unregistered when nothing is configured — otherwise enabling OCPP with
// no username would lock out every charger instead of admitting them all.
func (a *authorizer) requiresCredential() bool {
	if a == nil {
		return false
	}
	return a.sharedUser != "" || a.sharedPass != "" || len(a.perCharger) > 0
}

// secretEqual compares in constant time so a wrong password cannot be found
// one character at a time.
func secretEqual(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// basicAuth is the first gate: does this connection know a secret we issued?
//
// It cannot yet tell whether the credential belongs to the identity being
// claimed — the library does not pass the URL here — so it accepts any
// credential we recognise and leaves the binding to checkClient. On OCPP the
// basic-auth username is the charge point identity, which is why a per-charger
// secret is looked up by username.
func (a *authorizer) basicAuth(user, pass string) bool {
	if a == nil {
		return true
	}
	if secret, ok := a.perCharger[user]; ok {
		return secretEqual(pass, secret)
	}
	if a.sharedUser == "" && a.sharedPass == "" {
		// No credential configured. Validation refuses this for an enabled
		// server, so it is reachable only in tests.
		return true
	}
	// Both halves compare in constant time. The username is as much of a
	// secret as the password on a listener the socket layer will not pin,
	// and comparing it with == would leak it one character at a time.
	userOK := secretEqual(user, a.sharedUser)
	passOK := secretEqual(pass, a.sharedPass)
	return userOK && passOK
}

// checkClient is the second gate, and the one that closes impersonation.
//
// A charge point picks its own identity — it is the last segment of the URL it
// dialled — so "it authenticated" has never proved which device it is.
//
// When a client CA is configured, the connection must present a certificate
// whose CN or DNS SAN is exactly that identity. The TLS stack already checked
// the CA; this is what stops any cert from that CA claiming any name.
//
// Where a charger has its own credential, this also requires the connection
// to present that exact credential under that exact identity: the shared
// password no longer buys an attacker an adopted charger's name, only a
// pending row. Nor does its own credential buy any other charger's name. A
// per-charger password is an additional gate, not a substitute for the
// certificate binding.
//
// It also enforces the configured bind address. The library builds its listen
// address from the port alone, so the socket itself is unavoidably on every
// interface; refusing the handshake here is what actually stops a charger from
// talking to us over one the operator did not offer. A port scan still sees an
// open port — this is an access control, not a smaller attack surface.
func (a *authorizer) checkClient(id string, r *http.Request) bool {
	if a == nil {
		return true
	}
	if !a.allowedLocalAddr(r) {
		a.refused(r, "it arrived on an address the server is not offered on",
			"charger", id, "bind", a.bindIP.String(), "arrived_on", localAddr(r))
		return false
	}
	if a.requireClientCert {
		if reason, attrs := clientCertRefusal(id, r); reason != "" {
			a.refused(r, reason, attrs...)
			return false
		}
	}
	user, pass, ok := r.BasicAuth()
	secret, hasOwn := a.perCharger[id]
	if !hasOwn {
		// Another charger's own password stands only for that charger, unless
		// it is also the shared one.
		if _, other := a.perCharger[user]; other && !secretEqual(pass, a.sharedPass) {
			a.refused(r, "it presented another charger's own password",
				"charger", id, "presented_user", user)
			return false
		}
		return true
	}
	if !ok || user != id || !secretEqual(pass, secret) {
		a.refused(r, "this charger has a password of its own and did not present it under its own name",
			"charger", id, "presented_user", user)
		return false
	}
	return true
}

// pathCredential checks a password a charger carried in its address instead
// of an HTTP Basic header, and returns the Basic credential it stands for.
//
// It follows basicAuth and checkClient exactly. A charger with a password of
// its own must carry that one, and then stands for its own name and password.
// Any other charger must carry the shared password, and then stands for the
// shared user and password. Another charger's password buys nothing: unlike a
// Basic header, the address names no user to look it up by.
func (a *authorizer) pathCredential(id, pass string) (user, password string, ok bool) {
	if a == nil {
		return "", "", false
	}
	if secret, own := a.perCharger[id]; own {
		if !secretEqual(pass, secret) {
			return "", "", false
		}
		return id, secret, true
	}
	if a.sharedPass == "" || !secretEqual(pass, a.sharedPass) {
		return "", "", false
	}
	return a.sharedUser, a.sharedPass, true
}

// isPassword reports whether s is any password this server knows. A charger
// name that is one would put the secret in the chargers list and the logs.
func (a *authorizer) isPassword(s string) bool {
	if a == nil || s == "" {
		return false
	}
	found := a.sharedPass != "" && secretEqual(s, a.sharedPass)
	for _, secret := range a.perCharger {
		if secretEqual(s, secret) {
			found = true
		}
	}
	return found
}

// noBasicPassword is the refusal a charger with no password field gets.
const noBasicPassword = "no password sent (HTTP Basic)"

// basicRefusal says why the library's basic-auth gate will refuse r, or ""
// when it will not. It asks basicAuth, the same function the library calls,
// so the log cannot disagree with the answer the charger gets.
func (a *authorizer) basicRefusal(r *http.Request) string {
	if !a.requiresCredential() {
		return ""
	}
	user, pass, ok := r.BasicAuth()
	switch {
	case !ok && r.Header.Get("Authorization") == "":
		return noBasicPassword
	case !ok:
		return "the Authorization header is not HTTP Basic"
	case !a.basicAuth(user, pass):
		return "wrong user name or password (HTTP Basic)"
	}
	return ""
}

// refused logs one refused handshake, at most once a minute per remote
// address. Callers pass reasons and attributes that never hold a secret.
func (a *authorizer) refused(r *http.Request, reason string, attrs ...any) {
	remote := ""
	if r != nil {
		remote = r.RemoteAddr
	}
	var repeats int
	if a != nil {
		var ok bool
		if repeats, ok = a.refusals.allow(remote); !ok {
			return
		}
	}
	args := append([]any{"remote", remote, "reason", reason}, attrs...)
	if repeats > 0 {
		args = append(args, "refused_since_last_line", repeats)
	}
	slog.Warn("ocpp: charger connection refused", args...)
}

// refusalLogEvery is how often one remote address may log a refusal. A
// misconfigured charger retries every few seconds for as long as it runs;
// one line a minute says what is wrong without burying everything else.
const refusalLogEvery = time.Minute

// refusalLogLimit bounds how many addresses are remembered at once. Past it,
// during a flood of new addresses, refusals go unlogged until old ones age out.
const refusalLogLimit = 1024

type refusalLog struct {
	mu   sync.Mutex
	now  func() time.Time
	seen map[string]*refusalCount
}

type refusalCount struct {
	at         time.Time
	suppressed int
}

func newRefusalLog() *refusalLog {
	return &refusalLog{now: time.Now, seen: map[string]*refusalCount{}}
}

// allow reports whether a refusal from remote may be logged now, and how many
// were held back since that address last logged one. The port is ignored: a
// charger dials from a new one on every attempt.
func (l *refusalLog) allow(remote string) (repeats int, ok bool) {
	if l == nil {
		return 0, true
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	c := l.seen[host]
	if c != nil && now.Sub(c.at) < refusalLogEvery {
		c.suppressed++
		return 0, false
	}
	if c != nil {
		repeats = c.suppressed
	} else if len(l.seen) >= refusalLogLimit {
		for h, old := range l.seen {
			if now.Sub(old.at) >= refusalLogEvery {
				delete(l.seen, h)
			}
		}
		if len(l.seen) >= refusalLogLimit {
			return 0, false
		}
	}
	l.seen[host] = &refusalCount{at: now}
	return repeats, true
}

// clientCertRefusal says why the verified leaf certificate does not identify
// this charge point, or "" when it does. The TLS handshake has already
// required a cert from the configured CA; matching CN or DNS SAN is what binds
// that cert to the URL.
func clientCertRefusal(id string, r *http.Request) (string, []any) {
	if r == nil || r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return "it presented no client certificate", []any{"charger", id}
	}
	cert := r.TLS.PeerCertificates[0]
	if certNames(cert, id) {
		return "", nil
	}
	return "its client certificate does not name the charger it claimed",
		[]any{"charger", id, "cert_cn", cert.Subject.CommonName}
}

// certNames reports whether the certificate's CN or a DNS SAN is exactly id.
func certNames(cert *x509.Certificate, id string) bool {
	if cert == nil || id == "" {
		return false
	}
	if cert.Subject.CommonName == id {
		return true
	}
	for _, name := range cert.DNSNames {
		if name == id {
			return true
		}
	}
	return false
}

// allowedLocalAddr reports whether the connection landed on the interface the
// operator asked for. Always true when no specific bind address is set.
func (a *authorizer) allowedLocalAddr(r *http.Request) bool {
	if a.bindIP == nil {
		return true
	}
	addr := localAddr(r)
	if addr == "" {
		// No local address on the request context means we cannot tell, and
		// refusing every connection is worse than the status quo ante.
		return true
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return true
	}
	// Equal treats an IPv4-mapped IPv6 address as the IPv4 it maps to, which
	// is how a dual-stack listener reports an IPv4 connection.
	return a.bindIP.Equal(ip)
}

// localAddr is the address on this host that the connection arrived at, which
// net/http puts on every request's context.
func localAddr(r *http.Request) string {
	if r == nil {
		return ""
	}
	v := r.Context().Value(http.LocalAddrContextKey)
	addr, ok := v.(net.Addr)
	if !ok || addr == nil {
		return ""
	}
	return addr.String()
}
