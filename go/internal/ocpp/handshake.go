package ocpp

// What happens to a charger's WebSocket handshake before the library sees it.
//
// The library answers a refused handshake with a bare 404 or 401 and logs
// nothing, so a charger that looks content on its own screen but never
// appears in FTW leaves no trace. It also knows one address form,
// <path><name>, with the password in an HTTP Basic header. Some chargers have
// no field for that password, and their owners put it in the address instead.
//
// So every request meets handshake first. It logs why a charger is refused,
// takes <path><password>/<name> as a password carried in the address, and
// hands the request on to the library's own WebSocket route. Everything after
// that — basic auth, checkClient, the duplicate check, the upgrade and the
// pending quarantine — runs exactly as for a charger that sent a Basic header.
//
// The hook. ws.Server keeps its router private and Start makes that router the
// http.Server's handler, so there is no middleware to install. What the
// library does offer is AddHttpHandler, a route on that same router, which
// mux tries in the order added; one added before Start takes every path. To
// continue, the request needs the library's route. net/http puts the serving
// http.Server on every request's context, its handler is that router, and
// webSocketRoute walks the router for the route Start added. Nothing is
// copied from the library or forked. If an update changes how it routes, the lookup
// finds nothing, every handshake is refused with a logged reason, and the
// tests in this package fail.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"github.com/lorenzodonini/ocpp-go/ws"
)

// everyPath is the route handshake takes, ahead of the library's.
const everyPath = "/{path:.*}"

// guardedServer keeps our connection check installed, and puts handshake in
// front of the library's WebSocket route.
//
// ocppj.Server.Start unconditionally calls SetCheckClientHandler with its own
// handler, which is nil unless the caller reached past the 1.6/2.0.1 facade to
// set one. Handing the raw ws.Server to NewCentralSystem therefore discards
// the bind and identity gates silently at startup — the listener comes up, the
// logs say the gates are configured, and every impersonation attempt is
// accepted. This wrapper chains instead of replacing, so ours runs first and
// the library's own check still runs after.
type guardedServer struct {
	*ws.Server
	check    func(id string, r *http.Request) bool
	sessions *socketSessions
	auth     *authorizer
	// prefix is cfg.Path, the part of the address before the name. scheme
	// is ws or wss, for the hint a refusal log gives.
	prefix string
	scheme string
	// listenPath is the route the library registers in Start; subprotocols
	// are the OCPP versions it accepts. Both are set before it serves.
	listenPath   string
	subprotocols []string
	// started closes once the library's Start reaches the listener, by
	// which point it has set up the dispatcher its Stop closes.
	started   chan struct{}
	startOnce sync.Once
}

func (g *guardedServer) SetCheckClientHandler(handler func(id string, r *http.Request) bool) {
	g.Server.SetCheckClientHandler(func(id string, r *http.Request) bool {
		if !g.check(id, r) || (handler != nil && !handler(id, r)) {
			return false
		}
		if reason := g.sessions.reserveConnection(id, r); reason != "" {
			g.auth.refused(r, reason, "charger", id)
			return false
		}
		// Every gate passed. The library now upgrades, and closes the
		// socket at once if the charger named no version it speaks.
		if !g.speaks(r) {
			g.auth.refused(r, "the charger asked for no OCPP version this port speaks",
				"charger", id, "asked", websocket.Subprotocols(r), "speaks", g.subprotocols)
		}
		return true
	})
}

// AddSupportedSubprotocol records the version the library will accept, so a
// refusal for the wrong one can be logged.
func (g *guardedServer) AddSupportedSubprotocol(proto string) {
	if !slices.Contains(g.subprotocols, proto) {
		g.subprotocols = append(g.subprotocols, proto)
	}
	g.Server.AddSupportedSubprotocol(proto)
}

// Start adds handshake ahead of the library's route, then starts the library.
func (g *guardedServer) Start(port int, listenPath string) {
	g.startOnce.Do(func() { close(g.started) })
	g.listenPath = listenPath
	g.Server.AddHttpHandler(everyPath, g.handshake)
	g.Server.Start(port, listenPath)
}

// speaks mirrors the library's subprotocol negotiation: the first version
// the charger asks for that this port accepts, or any it asks for when the
// port names none.
func (g *guardedServer) speaks(r *http.Request) bool {
	for _, asked := range websocket.Subprotocols(r) {
		if len(g.subprotocols) == 0 || slices.Contains(g.subprotocols, asked) {
			return true
		}
	}
	return false
}

// handshake checks the address of every request, and the password in it if
// there is one, before the library's WebSocket route sees it.
//
// A Basic header and a password in the address are both checked when a
// charger sends both: the address password here, the header by the library.
// Either one wrong refuses the connection.
//
// No log line here carries any part of the address, the name included. A
// charger whose owner typed a password, or an old one, where the name belongs
// would otherwise put it there. The remote address says which charger it is.
func (g *guardedServer) handshake(w http.ResponseWriter, r *http.Request) {
	next := g.webSocketRoute(r)
	if next == nil {
		g.auth.refused(r, "FTW cannot find the OCPP library's WebSocket route; this is a bug in FTW")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	id, pass, reason := splitAddress(g.prefix, r.URL.Path)
	if reason == "" && g.auth.isPassword(id) {
		reason = "the address ends in a password, not a charger name; put the name after it"
	}
	if reason != "" {
		g.auth.refused(r, reason)
		http.NotFound(w, r)
		return
	}
	if pass != "" {
		user, secret, ok := g.auth.pathCredential(id, pass)
		if !ok {
			g.auth.refused(r, "the password in the address is wrong")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		r = withoutAddressPassword(r, g.prefix+id, user, secret)
	}
	// The library refuses these itself, with the challenge a charger may be
	// waiting for; this only says why.
	switch reason := g.auth.basicRefusal(r); reason {
	case "":
	case noBasicPassword:
		g.auth.refused(r, reason, "hint",
			fmt.Sprintf("a charger with no password field can dial %s://%s%s<password>/<name>", g.scheme, r.Host, g.prefix))
	default:
		g.auth.refused(r, reason)
	}
	next.ServeHTTP(w, r)
}

// webSocketRoute finds the handler the library's Start added for listenPath,
// on the router this request is being served by. Nil if it is not there.
func (g *guardedServer) webSocketRoute(r *http.Request) http.Handler {
	srv, _ := r.Context().Value(http.ServerContextKey).(*http.Server)
	if srv == nil {
		return nil
	}
	router, _ := srv.Handler.(*mux.Router)
	if router == nil {
		return nil
	}
	var found http.Handler
	_ = router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		if tpl, err := route.GetPathTemplate(); err == nil && tpl == g.listenPath {
			found = route.GetHandler()
		}
		return nil
	})
	return found
}

// splitAddress takes the request path apart. After the prefix comes either
// <name> or <password>/<name>. reason says, without quoting the path, why it
// is neither.
func splitAddress(prefix, path string) (id, pass, reason string) {
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return "", "", "the address does not start with " + prefix
	}
	if rest == "" {
		return "", "", "the address has no charger name"
	}
	parts := strings.Split(rest, "/")
	if slices.Contains(parts, "") {
		return "", "", "the address has an empty part between slashes"
	}
	switch len(parts) {
	case 1:
		return parts[0], "", ""
	case 2:
		return parts[1], parts[0], ""
	}
	return "", "", fmt.Sprintf("the address has %d parts after %s; FTW takes <name> or <password>/<name>", len(parts), prefix)
}

// withoutAddressPassword is r as the library should see it: the name alone in
// the path, and the Basic credential the address password stands for. A
// header the charger sent itself stays, and the library checks it as usual.
func withoutAddressPassword(r *http.Request, path, user, secret string) *http.Request {
	out := r.Clone(r.Context())
	out.URL.Path = path
	out.URL.RawPath = ""
	out.RequestURI = out.URL.RequestURI()
	if out.Header.Get("Authorization") == "" {
		out.SetBasicAuth(user, secret)
	}
	return out
}
