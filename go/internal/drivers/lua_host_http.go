//go:build !ftw_modbus_only

package drivers

// The Lua host's HTTP and WebSocket capabilities. A build with the
// ftw_modbus_only tag leaves them out (lua_host_http_lean.go), and with
// them net/http and crypto/tls.

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	net_http "net/http"
	net_url "net/url"
	"strings"
	"time"

	lua "github.com/yuin/gopher-lua"

	"github.com/srcfl/ftw/go/internal/mdnsresolve"
)

// httpRoundTripper is the type of HostEnv.TrialHTTP.
type httpRoundTripper = net_http.RoundTripper

func newLuaHTTPTransport(allowUnverifiedLocal bool, proxy func(*net_http.Request) (*net_url.URL, error)) *net_http.Transport {
	transport := net_http.DefaultTransport.(*net_http.Transport).Clone()
	if proxy == nil {
		proxy = transport.Proxy
	}
	transport.Proxy = proxyExceptLocal(proxy)
	mdnsDialer := mdnsresolve.Dialer{AllowUnverifiedLocal: allowUnverifiedLocal}
	transport.DialContext = guardDial(mdnsDialer.DialContext)
	return transport
}

func proxyExceptLocal(proxy func(*net_http.Request) (*net_url.URL, error)) func(*net_http.Request) (*net_url.URL, error) {
	return func(req *net_http.Request) (*net_url.URL, error) {
		if req != nil && req.URL != nil && mdnsresolve.IsLocal(req.URL.Hostname()) {
			return nil, nil
		}
		if proxy == nil {
			return nil, nil
		}
		return proxy(req)
	}
}

// registerHTTP adds the http_* functions to the Lua host table.
func registerHTTP(L *lua.LState, host *lua.LTable, env *HostEnv) {
	// ---- HTTP capability ----
	// host.http_get(url, headers?) → (body, nil) or (nil, error_string)
	// host.http_post(url, body, headers?) → (body, nil) or (nil, error_string)
	// host.http_patch(url, body, headers?) → (body, nil) or (nil, error_string);
	//   the mutating verb, gated by capabilities.http.allow_write (default off)
	// host.http_request{method, url, headers?, body?} → response table; see
	//   lua_http_request.go
	// headers is an optional Lua table {["Content-Type"]="application/json", ...}
	rawTLSPin := strings.TrimSpace(env.HTTPTLSPinSHA256)
	tlsPin := normalizeHexFingerprint(rawTLSPin)

	// hostAllowed checks the URL's host component against the
	// per-driver allowlist. Empty allowlist = any host (legacy
	// behaviour). Matched case-insensitively.
	//
	// Allowlist entry semantics:
	//   "192.168.1.50"        → host-only match (any port allowed —
	//                           backward-compatible default)
	//   "192.168.1.50:8080"   → host AND port must match
	//
	// The port-aware form lets operators tighten an allowlist so a
	// driver granted access to a single proxy can't probe other ports
	// on the same host (e.g. SSH/22, Redis/6379, internal admin UIs).
	// Existing configs that don't specify a port keep working.
	//
	// Schemes other than http/https are rejected outright — file://,
	// data://, ftp:// etc. have no business here and would otherwise
	// produce opaque "unsupported protocol scheme" errors from the
	// stdlib client.
	hostAllowed := func(rawURL string) (bool, string) {
		u, err := net_url.Parse(rawURL)
		if err != nil || u.Host == "" {
			return false, "invalid URL"
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https":
		default:
			return false, fmt.Sprintf("scheme %q not supported (http/https only)", u.Scheme)
		}
		// A configured pin is a security requirement, not a hint. Reject a
		// malformed value before making any request, and never let a pinned
		// driver downgrade to clear-text HTTP (which would expose Basic-auth
		// credentials on the LAN).
		if rawTLSPin != "" {
			if tlsPin == "" {
				return false, "tls_pin_sha256 must contain exactly 64 hexadecimal characters"
			}
			if !strings.EqualFold(u.Scheme, "https") {
				return false, "tls_pin_sha256 requires an https URL"
			}
		}
		if len(env.HTTPAllowedHosts) == 0 {
			return true, ""
		}
		host := strings.ToLower(u.Hostname())
		port := u.Port()
		if port == "" {
			if u.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		for _, raw := range env.HTTPAllowedHosts {
			entry := strings.ToLower(strings.TrimSpace(raw))
			if entry == "" {
				continue
			}
			eHost, ePort, hasPort := splitHostPortLower(entry)
			if !hasPort {
				if entry == host {
					return true, ""
				}
				continue
			}
			if eHost == host && ePort == port {
				return true, ""
			}
		}
		return false, fmt.Sprintf("host %q (port %s) not in allowed_hosts", host, port)
	}

	// Drivers routinely address a device by its ".local" name, which the
	// stdlib resolver cannot answer. Clone the default transport so HTTP/2 and
	// connection pooling stay unchanged. Never proxy ".local" requests: a
	// proxy would receive device credentials and control payloads before the
	// mDNS-aware dialer runs.
	transport := newLuaHTTPTransport(env.AllowUnverifiedLocal, nil)

	httpClient := &net_http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *net_http.Request, via []*net_http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			// A redirected PATCH or PUT is unsafe: Go re-issues 301/302/303 as
			// a body-less GET, so the device write silently never lands while
			// the call still reports success. Refuse it — a write must reach
			// the host it was checked against, or fail loudly.
			if len(via) > 0 && (via[0].Method == "PATCH" || via[0].Method == "PUT") {
				return fmt.Errorf("redirect not followed for %s (a redirected write cannot be verified)", via[0].Method)
			}
			// The managed read-only OAuth exception authorizes one exact path.
			// A 307/308 must not carry its POST body to a device write endpoint.
			if len(via) > 0 && via[0].Method == "POST" && env.allowAuthPost(via[0].URL.String()) {
				return fmt.Errorf("redirect not followed for managed OAuth POST")
			}
			// Ordinary POST has the same 301/302/303 trap as PATCH: Go converts
			// those to a body-less GET, then a 200 would be recorded as write_ack.
			if len(via) > 0 && via[0].Method == "POST" {
				status := 0
				if req.Response != nil {
					status = req.Response.StatusCode
				}
				if status == net_http.StatusMovedPermanently || status == net_http.StatusFound ||
					status == net_http.StatusSeeOther || req.Method != "POST" {
					return fmt.Errorf("redirect not followed for POST (a redirected write cannot be verified)")
				}
			}
			if ok, reason := hostAllowed(req.URL.String()); !ok {
				return fmt.Errorf("redirect blocked: %s", reason)
			}
			return nil
		},
	}

	// TLS certificate pinning (opt-in, per driver). When the driver was
	// granted capabilities.http.tls_pin_sha256, we DON'T trust the system
	// roots — instead we accept exactly the one leaf certificate whose
	// SHA-256 matches the pin. This is how a driver reaches an HTTPS
	// endpoint with a self-signed cert (a NIBE heat pump's local REST API)
	// without the SSRF-grade hole of blanket InsecureSkipVerify: a swapped
	// cert (MITM) is rejected at the handshake even if it chains to a real
	// CA. Drivers WITHOUT a pin keep standard system-root certificate
	// verification; the shared mDNS and proxy policy still applies.
	if pin := tlsPin; pin != "" {
		// Clone the transport built above so the pinned client keeps the same
		// mDNS-aware dialer — a pinned device is usually a local appliance
		// addressed by its ".local" name, which is exactly the case that needs it.
		tr := transport.Clone()
		tr.TLSClientConfig = &tls.Config{
			// We replace chain/hostname verification with our own exact
			// fingerprint check below, so the stdlib check must be off.
			InsecureSkipVerify: true, //nolint:gosec // verified by pin in VerifyConnection
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return fmt.Errorf("tls pin: server presented no certificate")
				}
				sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
				got := hex.EncodeToString(sum[:])
				if subtle.ConstantTimeCompare([]byte(got), []byte(pin)) != 1 {
					return fmt.Errorf("tls pin mismatch: leaf %s does not match pinned %s", got, pin)
				}
				return nil
			},
		}
		httpClient.Transport = tr
	}

	if env.TrialHTTP != nil {
		httpClient.Transport = env.TrialHTTP
	}

	applyHeaders := func(req *net_http.Request, L *lua.LState, argIdx int) {
		tbl := L.OptTable(argIdx, nil)
		if tbl == nil {
			return
		}
		tbl.ForEach(func(k, v lua.LValue) {
			if ks, ok := k.(lua.LString); ok {
				req.Header.Set(string(ks), v.String())
			}
		})
	}

	host.RawSetString("http_get", L.NewFunction(func(L *lua.LState) int {
		if !env.permissionAllowed("http.get") {
			L.Push(lua.LNil)
			L.Push(lua.LString("http.get: permission not granted by signed package"))
			return 2
		}
		if !env.HTTP {
			L.Push(lua.LNil)
			L.Push(lua.LString("http: capability not granted"))
			return 2
		}
		url := L.CheckString(1)
		if ok, reason := hostAllowed(url); !ok {
			L.Push(lua.LNil)
			L.Push(lua.LString("http: " + reason))
			return 2
		}
		req, err := net_http.NewRequestWithContext(luaCallContext(L), "GET", url, nil)
		if err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		applyHeaders(req, L, 2)
		resp, err := httpClient.Do(req)
		if err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1MB cap
		if err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		if resp.StatusCode >= 400 {
			L.Push(lua.LNil)
			L.Push(lua.LString(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(body))))
			return 2
		}
		L.Push(lua.LString(string(body)))
		return 1
	}))

	host.RawSetString("http_post", L.NewFunction(func(L *lua.LState) int {
		if !env.HTTP {
			L.Push(lua.LNil)
			L.Push(lua.LString("http: capability not granted"))
			return 2
		}
		// A read-only driver signing in at the path its signed manifest
		// declares is reading, not writing, so allowWrite does not see it.
		// Every other POST goes through allowWrite unchanged.
		if !env.allowAuthPost(L.CheckString(1)) {
			if err := env.allowWrite("http.post"); err != nil {
				L.Push(lua.LNil)
				L.Push(lua.LString(err.Error()))
				return 2
			}
		}
		url := L.CheckString(1)
		if ok, reason := hostAllowed(url); !ok {
			L.Push(lua.LNil)
			L.Push(lua.LString("http: " + reason))
			return 2
		}
		payload := L.CheckString(2)
		// Do not cancel a mutating request when the Lua command context ends.
		// Once the device may have received the write, a following default must
		// stay behind this request in the registry actor. The host client's
		// 15-second timeout still bounds transport failure.
		req, err := net_http.NewRequest("POST", url, strings.NewReader(payload))
		if err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		req.Header.Set("Content-Type", "application/json")
		applyHeaders(req, L, 3)
		resp, err := httpClient.Do(req)
		if err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		if resp.StatusCode >= 400 {
			L.Push(lua.LNil)
			L.Push(lua.LString(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(body))))
			return 2
		}
		L.Push(lua.LString(string(body)))
		return 1
	}))

	// host.http_patch(url, body, headers?) → (body, nil) or (nil, error_string).
	// The mutating verb REST device APIs use for state-changing writes (a NIBE
	// heat pump's Solar PV surplus feed, srcfl/ftw#537). Unlike http_post it is
	// gated by an explicit capabilities.http.allow_write beyond the plain HTTP
	// grant, so granting HTTP for telemetry never implicitly grants the ability
	// to mutate a device. Same allowlist, TLS pinning and 1MB response cap as
	// the other verbs.
	//
	// host.http_put(url, body, headers?) is the same write under PUT, for
	// device APIs that replace a resource instead of patching it (the
	// sonnenBatterie JSON API v2 /configurations endpoint). It shares the
	// allow_write gate and every other rule with http_patch.
	httpWrite := func(method string) lua.LGFunction {
		permission := "http." + strings.ToLower(method)
		return func(L *lua.LState) int {
			if !env.HTTP {
				L.Push(lua.LNil)
				L.Push(lua.LString("http: capability not granted"))
				return 2
			}
			if !env.HTTPAllowWrite {
				L.Push(lua.LNil)
				L.Push(lua.LString("http: write not granted (set capabilities.http.allow_write)"))
				return 2
			}
			if err := env.allowWrite(permission); err != nil {
				L.Push(lua.LNil)
				L.Push(lua.LString(err.Error()))
				return 2
			}
			url := L.CheckString(1)
			if ok, reason := hostAllowed(url); !ok {
				L.Push(lua.LNil)
				L.Push(lua.LString("http: " + reason))
				return 2
			}
			payload := L.CheckString(2)
			// Keep the same ordering rule as POST: the registry actor must not send
			// a default while this older mutating request can still finish normally.
			req, err := net_http.NewRequest(method, url, strings.NewReader(payload))
			if err != nil {
				L.Push(lua.LNil)
				L.Push(lua.LString(err.Error()))
				return 2
			}
			req.Header.Set("Content-Type", "application/json")
			applyHeaders(req, L, 3)
			resp, err := httpClient.Do(req)
			if err != nil {
				L.Push(lua.LNil)
				L.Push(lua.LString(err.Error()))
				return 2
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				L.Push(lua.LNil)
				L.Push(lua.LString(err.Error()))
				return 2
			}
			if resp.StatusCode >= 400 {
				L.Push(lua.LNil)
				L.Push(lua.LString(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(body))))
				return 2
			}
			L.Push(lua.LString(string(body)))
			return 1
		}
	}
	host.RawSetString("http_patch", L.NewFunction(httpWrite("PATCH")))
	host.RawSetString("http_put", L.NewFunction(httpWrite("PUT")))

	registerHTTPRequest(L, host, env, httpClient, hostAllowed)
}

// registerWS adds the ws_* functions to the Lua host table.
func registerWS(L *lua.LState, host *lua.LTable, env *HostEnv) {
	// ---- WebSocket capability ----
	// host.ws_open(url, headers?)      → (true, nil) or (nil, error_string)
	// host.ws_send(text)               → (true, nil) or (nil, error_string)
	// host.ws_messages()               → table of inbound text frames (oldest first).
	//                                    Drained on each call; empty table when idle.
	//                                    An empty-string entry "" is the EOF sentinel:
	//                                    the read pump exited and the driver should
	//                                    ws_close + ws_open again on the next tick.
	// host.ws_is_open()                → boolean
	// host.ws_close()                  → nil
	host.RawSetString("ws_open", L.NewFunction(func(L *lua.LState) int {
		if env.WS == nil {
			L.Push(lua.LNil)
			L.Push(lua.LString("ws: capability not granted"))
			return 2
		}
		url := L.CheckString(1)
		if ok, reason := wsHostAllowed(url, env.WSAllowedHosts); !ok {
			L.Push(lua.LNil)
			L.Push(lua.LString("ws: " + reason))
			return 2
		}
		// Optional headers table {"Header-Name"="value", ...}
		headers := map[string]string{}
		if tbl := L.OptTable(2, nil); tbl != nil {
			tbl.ForEach(func(k, v lua.LValue) {
				if ks, ok := k.(lua.LString); ok {
					headers[string(ks)] = v.String()
				}
			})
		}
		if err := env.WS.Open(luaCallContext(L), url, headers); err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		L.Push(lua.LBool(true))
		return 1
	}))

	host.RawSetString("ws_send", L.NewFunction(func(L *lua.LState) int {
		if err := env.allowWrite("websocket.send"); err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		if env.WS == nil {
			L.Push(lua.LNil)
			L.Push(lua.LString("ws: capability not granted"))
			return 2
		}
		text := L.CheckString(1)
		if err := env.WS.Send(text); err != nil {
			L.Push(lua.LNil)
			L.Push(lua.LString(err.Error()))
			return 2
		}
		L.Push(lua.LBool(true))
		return 1
	}))

	host.RawSetString("ws_messages", L.NewFunction(func(L *lua.LState) int {
		if env.WS == nil {
			// Match mqtt_messages contract: return an empty table rather
			// than nil so drivers can iterate without a nil check.
			L.Push(L.NewTable())
			return 1
		}
		msgs := env.WS.PopMessages()
		tbl := L.NewTable()
		for i, m := range msgs {
			tbl.RawSetInt(i+1, lua.LString(m))
		}
		L.Push(tbl)
		return 1
	}))

	host.RawSetString("ws_is_open", L.NewFunction(func(L *lua.LState) int {
		if env.WS == nil {
			L.Push(lua.LBool(false))
			return 1
		}
		L.Push(lua.LBool(env.WS.IsOpen()))
		return 1
	}))

	host.RawSetString("ws_close", L.NewFunction(func(L *lua.LState) int {
		if env.WS == nil {
			return 0
		}
		_ = env.WS.Close()
		return 0
	}))
}
