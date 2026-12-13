package drivers

import (
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// MQTTLink is a broker connection as the MQTT client last saw it.
type MQTTLink struct {
	// Broker is the host:port the client dials.
	Broker    string
	Connected bool
	// Since is when the link last came up or went down. Before the first
	// attempt ends it is when the client was created.
	Since time.Time
	// Reason is why the link is down, in plain words ("not authorised",
	// "connection refused", "unreachable", "connection lost"). Empty while
	// connected, and before the first attempt ends.
	Reason string
}

// MQTTLinkWatcher is an MQTTCap that knows whether its broker is connected.
// The paho client retries a broker that is down without returning an error,
// so this is the only way the owner learns of it.
type MQTTLinkWatcher interface {
	// WatchLink calls fn at once with the current link and again on every
	// change, until Close. fn must not block or call back into the cap.
	WatchLink(fn func(MQTTLink))
}

// watchMQTTLink feeds a driver's broker link into its health, so a driver
// whose Modbus side keeps emitting still shows a dead broker. A cap that
// cannot report its link is left alone.
func watchMQTTLink(tel *telemetry.Store, name string, cap MQTTCap) {
	w, ok := cap.(MQTTLinkWatcher)
	if !ok || tel == nil {
		return
	}
	w.WatchLink(func(l MQTTLink) {
		reason := l.Reason
		if reason == "" {
			reason = "not connected"
		}
		tel.SetDriverLink(name, !l.Connected, l.Since, "MQTT broker "+l.Broker+": "+reason)
	})
}
