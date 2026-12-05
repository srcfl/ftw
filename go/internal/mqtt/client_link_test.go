package mqtt

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"
	mqttserver "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"

	"github.com/srcfl/ftw/go/internal/drivers"
)

func (f *fakeClient) Disconnect(uint) {}

// shortDial keeps Dial from waiting its full ten seconds for a broker that
// will not answer.
func shortDial(t *testing.T) {
	t.Helper()
	prevWait, prevReconnect := connectWait, maxReconnect
	connectWait = 300 * time.Millisecond
	maxReconnect = 500 * time.Millisecond
	t.Cleanup(func() { connectWait, maxReconnect = prevWait, prevReconnect })
}

// freePort returns a local port nothing listens on.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// broker is an in-process broker on a fixed port.
type broker struct {
	server *mqttserver.Server
	ln     net.Listener
}

// startBroker runs an in-process broker on port. A nil ledger lets every
// client in.
func startBroker(t *testing.T, port int, ledger *auth.Ledger) *broker {
	t.Helper()
	server := mqttserver.New(&mqttserver.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	var err error
	if ledger == nil {
		err = server.AddHook(new(auth.AllowHook), nil)
	} else {
		err = server.AddHook(new(auth.Hook), &auth.Options{Ledger: ledger})
	}
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddListener(listeners.NewNet("t"+strconv.Itoa(port), ln)); err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	go func() { _ = server.Serve() }()
	return &broker{server: server, ln: ln}
}

// Close stops the broker as a broker process that exits does: it takes no
// new connection once it starts to stop. mochi's own Close drops its clients
// before it closes the listener, and a connection it accepts in between it
// neither serves nor closes. paho tries again at once after a loss, so it can
// land there and wait its full 30 s ConnectTimeout for a CONNACK.
func (b *broker) Close() error {
	_ = b.ln.Close()
	return b.server.Close()
}

// linkLog records every link a watcher was told about.
type linkLog struct {
	mu    sync.Mutex
	links []drivers.MQTTLink
}

func (l *linkLog) add(link drivers.MQTTLink) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.links = append(l.links, link)
}

func (l *linkLog) saw(want func(drivers.MQTTLink) bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, link := range l.links {
		if want(link) {
			return true
		}
	}
	return false
}

func waitLink(t *testing.T, c *Capability, what string, want func(drivers.MQTTLink) bool) drivers.MQTTLink {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		l := c.Link()
		if want(l) {
			return l
		}
		if time.Now().After(deadline) {
			t.Fatalf("link never became %s; last %+v", what, l)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func down(reason string) func(drivers.MQTTLink) bool {
	return func(l drivers.MQTTLink) bool { return !l.Connected && l.Reason == reason }
}

func up(l drivers.MQTTLink) bool { return l.Connected && l.Reason == "" }

// The field report: an owner pointed FTW at a broker and nothing said it did
// not work. Dial still succeeds (the driver must load and recover later), but
// the link now says why the broker is not connected.
func TestDialRecordsARefusedBroker(t *testing.T) {
	shortDial(t)
	port := freePort(t)
	start := time.Now()
	c, err := DialWithOptions("127.0.0.1", port, "", "", "ftw-test-refused", false)
	if err != nil {
		t.Fatalf("Dial = %v; a broker that is down must not stop the driver loading", err)
	}
	defer c.Close()
	l := waitLink(t, c, "refused", down("connection refused"))
	if want := "127.0.0.1:" + strconv.Itoa(port); l.Broker != want {
		t.Errorf("broker = %q, want %q", l.Broker, want)
	}
	if l.Since.Before(start.Add(-time.Second)) || l.Since.After(time.Now()) {
		t.Errorf("since = %v, want the time Dial started trying (%v)", l.Since, start)
	}
	var log linkLog
	c.WatchLink(log.add)
	if !log.saw(down("connection refused")) {
		t.Errorf("WatchLink did not report the current link at once: %+v", log.links)
	}
}

func TestDialRecordsAWrongPassword(t *testing.T) {
	shortDial(t)
	port := freePort(t)
	server := startBroker(t, port, &auth.Ledger{Auth: auth.AuthRules{
		{Username: "ftw", Password: "right", Allow: true},
	}})
	defer server.Close()
	c, err := DialWithOptions("127.0.0.1", port, "ftw", "wrong", "ftw-test-auth", false)
	if err != nil {
		t.Fatalf("Dial = %v", err)
	}
	defer c.Close()
	waitLink(t, c, "not authorised", down("not authorised"))
}

// Connected, then the broker goes away and comes back: the watcher hears the
// loss with its time, and the link clears when paho reconnects.
func TestLinkFollowsABrokerThatGoesAndComesBack(t *testing.T) {
	shortDial(t)
	port := freePort(t)
	server := startBroker(t, port, nil)
	c, err := DialWithOptions("127.0.0.1", port, "", "", "ftw-test-loss", false)
	if err != nil {
		t.Fatalf("Dial = %v", err)
	}
	defer c.Close()
	var log linkLog
	c.WatchLink(log.add)
	connectedAt := waitLink(t, c, "connected", up).Since

	stopped := time.Now()
	_ = server.Close()
	l := waitLink(t, c, "down", func(l drivers.MQTTLink) bool { return !l.Connected })
	if l.Since.Before(stopped) || !l.Since.After(connectedAt) {
		t.Errorf("down since %v, want the loss after %v", l.Since, stopped)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !log.saw(down("connection lost")) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !log.saw(down("connection lost")) {
		t.Errorf("the watcher never heard the loss: %+v", log.links)
	}

	server = startBroker(t, port, nil)
	defer server.Close()
	back := waitLink(t, c, "connected again", up)
	if !back.Since.After(l.Since) {
		t.Errorf("up since %v, want after the loss at %v", back.Since, l.Since)
	}
}

// linkClient is a paho client whose connection state the test sets. Once,
// right after a handler has read that state, it runs between: the place to
// slip in what paho does next on its other goroutines.
type linkClient struct {
	fakeClient
	stateMu sync.Mutex
	open    bool
	between func()
}

func (l *linkClient) IsConnectionOpen() bool {
	l.stateMu.Lock()
	open, between := l.open, l.between
	l.between = nil
	l.stateMu.Unlock()
	if between != nil {
		between()
	}
	return open
}

func (l *linkClient) setOpen(open bool) {
	l.stateMu.Lock()
	l.open = open
	l.stateMu.Unlock()
}

// paho starts OnConnect and the loss notification on goroutines of their
// own, so one handler can run between the other's check of the connection
// and its write. Whatever order they run in, the link must end as the
// connection is.
func TestLinkEndsAsTheConnectionIs(t *testing.T) {
	lost := paho.ConnectionNotificationLost{Reason: io.EOF}
	for _, tc := range []struct {
		name     string
		openAt   bool // the connection when the first handler checks it
		first    func(*Capability, paho.Client)
		second   func(*Capability, paho.Client)
		wantLink func(drivers.MQTTLink) bool
	}{
		{
			// The loss handler sees the link down, paho reconnects and
			// OnConnect runs, then the loss handler writes.
			name:     "loss then reconnect",
			openAt:   false,
			first:    func(c *Capability, cl paho.Client) { c.onConnectionEvent(cl, lost) },
			second:   func(c *Capability, cl paho.Client) { c.onConnect(cl) },
			wantLink: up,
		},
		{
			// OnConnect sees the link up, it drops and the loss handler
			// runs, then OnConnect writes.
			name:     "connect then loss",
			openAt:   true,
			first:    func(c *Capability, cl paho.Client) { c.onConnect(cl) },
			second:   func(c *Capability, cl paho.Client) { c.onConnectionEvent(cl, lost) },
			wantLink: down("connection lost"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl := &linkClient{open: tc.openAt}
			c := &Capability{client: cl, subs: map[string]struct{}{}, link: drivers.MQTTLink{Broker: "b:1883", Connected: !tc.openAt}}
			var wg sync.WaitGroup
			cl.between = func() {
				cl.setOpen(!tc.openAt)
				wg.Add(1)
				go func() {
					defer wg.Done()
					tc.second(c, cl)
				}()
				// Long enough for the second handler to finish, unless it
				// waits for the first.
				time.Sleep(50 * time.Millisecond)
			}
			tc.first(c, cl)
			wg.Wait()
			if got := c.Link(); !tc.wantLink(got) || got.Connected != cl.IsConnectionOpen() {
				t.Errorf("link = %+v, connection open = %v", got, cl.IsConnectionOpen())
			}
		})
	}
}

// Close is the end of the driver's generation: a late paho event must not
// reach the store, where a new generation may already live under the name.
func TestCloseStopsTheWatcher(t *testing.T) {
	cl := &linkClient{}
	c := &Capability{client: cl, subs: map[string]struct{}{}, link: drivers.MQTTLink{Broker: "b:1883"}}
	var log linkLog
	c.WatchLink(log.add)
	c.onConnectionEvent(cl, paho.ConnectionNotificationFailed{Reason: packets.ErrorRefusedServerUnavailable})
	if !log.saw(down("connection refused")) {
		t.Fatalf("watcher missed a change: %+v", log.links)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	cl.setOpen(true)
	c.onConnect(cl)
	c.WatchLink(log.add)
	if log.saw(up) {
		t.Errorf("a closed cap still reported: %+v", log.links)
	}
}

func TestALinkThatStaysDownKeepsTheTimeItWentDown(t *testing.T) {
	cl := &linkClient{}
	c := &Capability{client: cl, subs: map[string]struct{}{}, link: drivers.MQTTLink{Broker: "b:1883", Connected: true}}
	c.onConnectionEvent(cl, paho.ConnectionNotificationLost{Reason: io.EOF})
	lost := c.Link().Since
	time.Sleep(5 * time.Millisecond)
	c.onConnectionEvent(cl, paho.ConnectionNotificationFailed{Reason: packets.ErrorRefusedServerUnavailable})
	if got := c.Link(); got.Since != lost || got.Reason != "connection refused" {
		t.Errorf("link = %+v, want reason refused since the loss at %v", got, lost)
	}
}

func TestLinkReasonInPlainWords(t *testing.T) {
	dial := func(errno syscall.Errno) error {
		op := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", errno)}
		// The shape paho reports a failed dial in.
		return fmt.Errorf("%w : %w", packets.ErrorNetworkError, op)
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{packets.ErrorRefusedNotAuthorised, "not authorised"},
		{packets.ErrorRefusedBadUsernameOrPassword, "not authorised"},
		{dial(syscall.ECONNREFUSED), "connection refused"},
		{packets.ErrorRefusedServerUnavailable, "connection refused"},
		{packets.ErrorRefusedIDRejected, "connection refused"},
		{dial(syscall.EHOSTUNREACH), "unreachable"},
		{dial(syscall.ETIMEDOUT), "unreachable"},
		{fmt.Errorf("%w : %w", packets.ErrorNetworkError, &net.DNSError{Err: "no such host", Name: "broker.lan", IsNotFound: true}), "address not found"},
		{errors.New("no mDNS responder for ccu.local"), "unreachable"},
	} {
		if got := linkReason(tc.err); got != tc.want {
			t.Errorf("linkReason(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
