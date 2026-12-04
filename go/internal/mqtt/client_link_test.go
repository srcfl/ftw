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
	prev := connectWait
	connectWait = 300 * time.Millisecond
	t.Cleanup(func() { connectWait = prev })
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

// startBroker runs an in-process broker on port. A nil ledger lets every
// client in.
func startBroker(t *testing.T, port int, ledger *auth.Ledger) *mqttserver.Server {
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
	addr := "127.0.0.1:" + strconv.Itoa(port)
	if err := server.AddListener(listeners.NewTCP(listeners.Config{ID: "t" + strconv.Itoa(port), Address: addr})); err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve() }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("broker on %s did not start: %v", addr, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return server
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

// Close is the end of the driver's generation: a late paho event must not
// reach the store, where a new generation may already live under the name.
func TestCloseStopsTheWatcher(t *testing.T) {
	c := &Capability{client: &fakeClient{}, subs: map[string]struct{}{}, link: drivers.MQTTLink{Broker: "b:1883"}}
	var log linkLog
	c.WatchLink(log.add)
	c.setLink(false, "connection refused")
	if !log.saw(down("connection refused")) {
		t.Fatalf("watcher missed a change: %+v", log.links)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c.setLink(true, "")
	c.WatchLink(log.add)
	if log.saw(up) {
		t.Errorf("a closed cap still reported: %+v", log.links)
	}
}

func TestSetLinkKeepsTheTimeTheLinkWentDown(t *testing.T) {
	c := &Capability{subs: map[string]struct{}{}, link: drivers.MQTTLink{Broker: "b:1883", Connected: true}}
	c.setLink(false, "connection lost")
	lost := c.Link().Since
	time.Sleep(5 * time.Millisecond)
	c.setLink(false, "connection refused")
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
