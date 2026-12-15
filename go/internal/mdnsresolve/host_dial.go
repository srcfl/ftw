package mdnsresolve

import (
	"context"
	"net"
	"sync"
	"time"
)

// HostDialFunc opens a connection on behalf of a host that lends Core its
// sockets. It resolves the name itself, ".local" names included.
type HostDialFunc func(ctx context.Context, network, address string) (net.Conn, error)

var hostDialer struct {
	mu sync.RWMutex
	fn HostDialFunc
}

// SetHostDialer routes every Dialer through fn, and nil restores the
// platform's own sockets. Every device connection a driver makes (Modbus,
// MQTT, HTTP, WebSocket, raw TCP) dials through Dialer, so this is the one
// place a host without sockets plugs in. The Homey build (cmd/ftw-homey) runs
// as js/wasm, where package net has no real network, and installs a dialer
// backed by Node sockets. Native builds never call it.
//
// With a host dialer the host resolves every name. That is the same trust
// as the system-resolver fallback a ".local" name already takes here when
// mDNS is not allowed or does not answer.
func SetHostDialer(fn HostDialFunc) {
	hostDialer.mu.Lock()
	hostDialer.fn = fn
	hostDialer.mu.Unlock()
}

func currentHostDialer() HostDialFunc {
	hostDialer.mu.RLock()
	defer hostDialer.mu.RUnlock()
	return hostDialer.fn
}

// hostDial applies the embedded net.Dialer's Timeout and Deadline, which the
// host cannot see, then hands the dial to fn.
func (d *Dialer) hostDial(ctx context.Context, fn HostDialFunc, network, address string) (net.Conn, error) {
	var deadline time.Time
	if d.Timeout > 0 {
		deadline = time.Now().Add(d.Timeout)
	}
	if !d.Deadline.IsZero() && (deadline.IsZero() || d.Deadline.Before(deadline)) {
		deadline = d.Deadline
	}
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	return fn(ctx, network, address)
}
