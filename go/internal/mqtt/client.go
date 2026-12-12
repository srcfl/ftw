// Package mqtt provides an MQTT capability wrapper for per-driver binding.
package mqtt

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"sync"
	"syscall"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/mdnsresolve"
)

// maxIncoming bounds the inbound queue. The read side is the driver's
// poll loop calling host.mqtt_messages(); the write side is paho's
// handler goroutine, which keeps running — and keeps auto-reconnecting —
// whether or not the driver is still draining. A driver that stops
// polling (stuck in driver_poll, backing off between failed restarts) or
// one subscribed to a busy wildcard on a shared broker therefore grows
// this slice without limit, on a box that is usually a Raspberry Pi.
//
// The websocket and TCP capabilities already bound their inbound buffers
// for exactly this reason (1024 frames and 64 KiB respectively); this is
// the same rule for the third one. Same overflow policy too: drop the
// oldest half, because the newest telemetry is what the driver acts on.
const (
	maxIncoming  = 1024
	keepIncoming = 512
	// dropLogInterval throttles the overflow warning. A stalled driver
	// overflows every keepIncoming messages, which on a chatty broker is
	// often enough to bury the log.
	dropLogInterval = 30 * time.Second
)

// Capability wraps a paho client to match drivers.MQTTCap.
type Capability struct {
	client paho.Client

	mu       sync.Mutex
	incoming []drivers.MQTTMessage
	// dropped counts messages discarded on overflow since Dial, and
	// lastDropLog dates the most recent warning about them.
	dropped     int
	lastDropLog time.Time
	clientID    string

	// subsMu guards the subscription set. Released before any
	// network call (SUBSCRIBE) — never held across I/O.
	subsMu sync.Mutex
	subs   map[string]struct{}

	// linkMu guards the broker link and its watcher. The watcher runs
	// under it, so once Close has returned no call to it is in flight.
	linkMu sync.Mutex
	link   drivers.MQTTLink
	onLink func(drivers.MQTTLink)
	closed bool
}

// connectWait bounds how long Dial waits for the first connection. Tests
// shorten it.
var connectWait = 10 * time.Second

// maxReconnect caps paho's backoff after a lost connection (1, 2, 4 s …).
// paho's own cap is 10 minutes, which would keep a device on its fallback
// and the overview showing a problem for that long after a local broker
// restarts. One attempt a minute costs a local broker nothing. Tests
// shorten it.
var maxReconnect = time.Minute

// Dial connects to an MQTT broker and returns a Capability.
//
// On reconnect (paho's auto-reconnect), the broker has no record of the
// previous session's subscriptions because we use the default
// CleanSession=true. Without intervention, paho does NOT automatically
// re-issue SUBSCRIBE on reconnect — the TCP link comes back but the
// driver never receives another message, the poll loop reads an empty
// queue forever, and the watchdog flips the driver offline. Restarting
// the driver re-runs driver_init → host.mqtt_subscribe and traffic
// resumes (real incident: Pixii MQTT going silent at dusk after a broker
// blip, recovered only by FTW-side driver restart).
//
// Fix: every Subscribe() records the topic in cap.subs and issues
// SUBSCRIBE directly (so the initial flow from driver_init is
// unchanged). The OnConnectHandler replays the recorded set on every
// (re)connect — on first connect cap.subs is still empty (driver_init
// hasn't run yet), which is fine: the replay is a no-op and Subscribe
// will set up the bindings in a moment. From the second connect onward
// the replay is what restores the subscription set the broker just
// dropped.
func Dial(host string, port int, username, password, clientID string) (*Capability, error) {
	return DialWithOptions(host, port, username, password, clientID, false)
}

// DialWithOptions connects to an MQTT broker with the core's explicit policy
// for unauthenticated mDNS names.
func DialWithOptions(host string, port int, username, password, clientID string, allowUnverifiedLocal bool) (*Capability, error) {
	cap := &Capability{
		subs:     make(map[string]struct{}),
		clientID: clientID,
		link:     drivers.MQTTLink{Broker: net.JoinHostPort(host, strconv.Itoa(port)), Since: time.Now()},
	}
	opts := paho.NewClientOptions().
		AddBroker(fmt.Sprintf("tcp://%s:%d", host, port)).
		// paho's built-in dialer goes through the stdlib resolver, which never
		// answers a ".local" name. Every broker URL built here is tcp://, so a
		// TCP-only replacement is complete; non-".local" hosts fall through to
		// a plain dial inside mdnsresolve.
		SetCustomOpenConnectionFn(func(uri *url.URL, o paho.ClientOptions) (net.Conn, error) {
			d := mdnsresolve.Dialer{
				Dialer:               net.Dialer{Timeout: o.ConnectTimeout},
				AllowUnverifiedLocal: allowUnverifiedLocal,
			}
			return d.Dial("tcp", uri.Host)
		}).
		SetClientID(clientID).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5 * time.Second).
		SetMaxReconnectInterval(maxReconnect).
		SetOnConnectHandler(cap.onConnect).
		SetConnectionNotificationHandler(cap.onConnectionEvent).
		SetDefaultPublishHandler(func(_ paho.Client, m paho.Message) {
			cap.enqueue(drivers.MQTTMessage{
				Topic:    m.Topic(),
				Payload:  string(m.Payload()),
				Retained: m.Retained(),
			})
		})
	if username != "" {
		opts.SetUsername(username)
	}
	if password != "" {
		opts.SetPassword(password)
	}
	cap.client = paho.NewClient(opts)
	if tok := cap.client.Connect(); tok.WaitTimeout(connectWait) && tok.Error() != nil {
		return nil, tok.Error()
	}
	return cap, nil
}

// Close disconnects the client. Returns error so the signature matches
// drivers.MQTTCap — that lets the registry call Close() uniformly at
// driver teardown. Without it a stale paho client stays connected
// under the same clientID; the broker kicks the newer one on the
// next Dial and subscribe ACKs to the new client race with the old
// disconnect, which is what caused ferroamp to go silent after a
// POST /api/drivers/ferroamp/restart on 2026-04-17.
func (c *Capability) Close() error {
	c.linkMu.Lock()
	c.closed, c.onLink = true, nil
	c.linkMu.Unlock()
	c.client.Disconnect(250)
	return nil
}

// Link reports the broker connection as the client last saw it.
func (c *Capability) Link() drivers.MQTTLink {
	c.linkMu.Lock()
	defer c.linkMu.Unlock()
	return c.link
}

// WatchLink implements drivers.MQTTLinkWatcher.
func (c *Capability) WatchLink(fn func(drivers.MQTTLink)) {
	c.linkMu.Lock()
	defer c.linkMu.Unlock()
	if c.closed {
		return
	}
	c.onLink = fn
	if fn != nil {
		fn(c.link)
	}
}

// onConnect runs on a goroutine of its own after every connect and
// reconnect.
func (c *Capability) onConnect(client paho.Client) {
	c.syncLink(client, "connection lost")
	c.replaySubscriptions(client, c.clientID)
}

// onConnectionEvent follows the link between connects. With ConnectRetry,
// Connect never returns a refused or unreachable broker as an error: paho
// retries it quietly. Every failed attempt, first or after a loss, still
// comes through here, with its reason.
func (c *Capability) onConnectionEvent(client paho.Client, n paho.ConnectionNotification) {
	switch n := n.(type) {
	case paho.ConnectionNotificationFailed:
		c.syncLink(client, linkReason(n.Reason))
	case paho.ConnectionNotificationLost:
		c.syncLink(client, "connection lost")
	}
}

// syncLink records the link as the client has it now: up if paho reports
// the connection open, else down for reason, the event's own word.
//
// paho runs OnConnect and the loss notification on goroutines of their own,
// so a handler can run after the state it was sent for has passed. Reading
// the state and recording it in one step under linkMu makes the last
// handler to run write the real state, and paho starts a handler after
// every change into or out of connected, so none is missed. That is why
// nothing re-reads the link on each poll. IsConnectionOpen only takes
// paho's status lock, which paho never holds while it calls a handler, so
// it cannot call back into the cap.
func (c *Capability) syncLink(client paho.Client, reason string) {
	c.linkMu.Lock()
	defer c.linkMu.Unlock()
	if client.IsConnectionOpen() {
		c.setLinkLocked(true, "")
	} else {
		c.setLinkLocked(false, reason)
	}
}

// setLinkLocked records the link and tells the watcher when it changed.
// Since moves only when the link comes up or goes down; a new reason for a
// link that stays down keeps the time it went down. The caller holds
// linkMu.
func (c *Capability) setLinkLocked(connected bool, reason string) {
	if c.closed {
		return
	}
	l := c.link
	if l.Connected == connected && l.Reason == reason {
		return
	}
	if l.Connected != connected {
		l.Since = time.Now()
	}
	l.Connected, l.Reason = connected, reason
	c.link = l
	if connected {
		slog.Info("mqtt: broker connected", "broker", l.Broker, "client_id", c.clientID)
	} else {
		slog.Warn("mqtt: broker not connected", "broker", l.Broker, "client_id", c.clientID, "reason", reason)
	}
	if c.onLink != nil {
		c.onLink(l)
	}
}

// linkReason names why an attempt to reach the broker failed, in words the
// owner can act on: check the user name and password, the port, or the
// address.
func linkReason(err error) string {
	var dns *net.DNSError
	switch {
	case errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword),
		errors.Is(err, packets.ErrorRefusedNotAuthorised):
		return "not authorised"
	case errors.Is(err, syscall.ECONNREFUSED),
		errors.Is(err, packets.ErrorRefusedServerUnavailable),
		errors.Is(err, packets.ErrorRefusedIDRejected),
		errors.Is(err, packets.ErrorRefusedBadProtocolVersion):
		return "connection refused"
	case errors.As(err, &dns):
		return "address not found"
	default:
		return "unreachable"
	}
}

// replaySubscriptions issues a SUBSCRIBE for every topic recorded in
// cap.subs against the given paho client. Called from OnConnectHandler
// on every (re)connect; on the very first connect cap.subs is empty
// because driver_init hasn't run yet — the loop becomes a no-op and
// Subscribe handles initial bindings directly. From the second connect
// onward this is what restores the dropped subscription set.
//
// Default CleanSession=true means the broker drops the session on
// disconnect; without this an evening network blip silently leaves the
// driver subscribed to nothing while the TCP link looks healthy.
//
// Failure handling: a SUBSCRIBE token can either complete with an error
// (broker rejected) or time out without completing (broker hung,
// network slow). Both leave the topic unbound; both must surface so
// operators see them during incident response. The summary line at the
// end reports total + failure counts and downgrades from "restored" to
// "partially restored" when any subscription failed.
func (c *Capability) replaySubscriptions(client paho.Client, clientID string) {
	c.subsMu.Lock()
	topics := make([]string, 0, len(c.subs))
	for t := range c.subs {
		topics = append(topics, t)
	}
	c.subsMu.Unlock()
	if len(topics) == 0 {
		return
	}
	failed := 0
	for _, t := range topics {
		tok := client.Subscribe(t, 0, nil)
		if !tok.WaitTimeout(5 * time.Second) {
			// SUBSCRIBE didn't complete within timeout — topic is
			// unbound until the next reconnect. The driver's poll
			// loop will see no messages, watchdog will flip it
			// offline.
			slog.Warn("mqtt: resubscribe timed out", "topic", t, "client_id", clientID)
			failed++
			continue
		}
		if err := tok.Error(); err != nil {
			slog.Warn("mqtt: resubscribe failed", "topic", t, "client_id", clientID, "err", err)
			failed++
		}
	}
	if failed > 0 {
		slog.Warn("mqtt: (re)connected, partially restored subscriptions",
			"client_id", clientID, "count", len(topics), "failed", failed)
	} else {
		slog.Info("mqtt: (re)connected, restored subscriptions",
			"client_id", clientID, "count", len(topics))
	}
}

// Subscribe — implements drivers.MQTTCap.
//
// Records the topic in cap.subs so OnConnect can re-issue it after a
// reconnect. Subscribe() is typically called once per topic from
// driver_init, but is idempotent — repeated calls are deduped by the
// map.
func (c *Capability) Subscribe(topic string) error {
	c.subsMu.Lock()
	c.subs[topic] = struct{}{}
	c.subsMu.Unlock()
	tok := c.client.Subscribe(topic, 0, nil)
	if !tok.WaitTimeout(5 * time.Second) {
		return fmt.Errorf("mqtt: subscribe timed out: topic=%q", topic)
	}
	return tok.Error()
}

// Publish — implements drivers.MQTTCap.
func (c *Capability) Publish(topic string, payload []byte) error {
	tok := c.client.Publish(topic, 0, false, payload)
	if !tok.WaitTimeout(5 * time.Second) {
		return fmt.Errorf("mqtt: publish timed out: topic=%q", topic)
	}
	return tok.Error()
}

// enqueue buffers one inbound message, bounded by maxIncoming. Called
// from paho's handler goroutine, never from the driver's poll loop.
func (c *Capability) enqueue(msg drivers.MQTTMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.incoming) >= maxIncoming {
		c.dropped += len(c.incoming) - keepIncoming + 1
		c.incoming = append([]drivers.MQTTMessage(nil), c.incoming[len(c.incoming)-keepIncoming+1:]...)
		if now := time.Now(); now.Sub(c.lastDropLog) >= dropLogInterval {
			c.lastDropLog = now
			slog.Warn("mqtt: inbound queue full, dropping oldest messages — driver is not draining",
				"client_id", c.clientID, "queued", len(c.incoming)+1, "dropped_total", c.dropped)
		}
	}
	c.incoming = append(c.incoming, msg)
}

// PopMessages — implements drivers.MQTTCap.
func (c *Capability) PopMessages() []drivers.MQTTMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.incoming
	c.incoming = nil
	return out
}
