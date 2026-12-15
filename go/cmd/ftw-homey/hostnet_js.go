//go:build js && wasm

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"syscall"
	"syscall/js"
	"time"
)

// js/wasm has no sockets: package net is an in-memory fake. The host (the
// Homey app, homey/app/lib/ftw-host.ts) lends Node TCP sockets instead, and
// Core's own protocol code (Modbus TCP, MQTT, HTTP, TLS) runs on top of
// them unchanged. The contract, all on the host object:
//
//	tcpConnect(host, port, timeoutMs, onEvent) → Promise<{id, localAddress,
//	    localPort, remoteAddress, remotePort}>; rejects with {code, message}
//	tcpWrite(id, Uint8Array) → Promise<void>, resolved once Node took the bytes
//	tcpClose(id) → void
//
// onEvent(kind, payload) delivers "data" (Uint8Array), "end", "error"
// ({code, message}) and, last of all, "close". The host never calls onEvent
// after "close".

type hostResult struct {
	val js.Value
	err error
}

// await subscribes to a promise. The channel gets exactly one result. The
// callbacks stay registered until the promise settles, even if the caller
// stops waiting, because JS calling a released function is fatal.
func await(p js.Value) <-chan hostResult {
	ch := make(chan hostResult, 1)
	var then, catch js.Func
	settle := func(r hostResult) {
		ch <- r
		then.Release()
		catch.Release()
	}
	then = js.FuncOf(func(_ js.Value, args []js.Value) any {
		v := js.Undefined()
		if len(args) > 0 {
			v = args[0]
		}
		settle(hostResult{val: v})
		return nil
	})
	catch = js.FuncOf(func(_ js.Value, args []js.Value) any {
		var v js.Value
		if len(args) > 0 {
			v = args[0]
		}
		settle(hostResult{err: hostError(v)})
		return nil
	})
	p.Call("then", then, catch)
	return ch
}

// hostError maps a Node error ({code, message}) to the errors Core's
// transport checks recognise (syscall errnos, *net.DNSError, timeouts).
func hostError(v js.Value) error {
	code, msg := "", "host error"
	if v.Type() == js.TypeObject {
		if c := v.Get("code"); c.Type() == js.TypeString {
			code = c.String()
		}
		if m := v.Get("message"); m.Type() == js.TypeString {
			msg = m.String()
		}
	} else if v.Type() == js.TypeString {
		msg = v.String()
	}
	switch code {
	case "ECONNREFUSED":
		return syscall.ECONNREFUSED
	case "ECONNRESET":
		return syscall.ECONNRESET
	case "EPIPE":
		return syscall.EPIPE
	case "ETIMEDOUT", "ETIMEOUT":
		return os.ErrDeadlineExceeded
	case "EHOSTUNREACH":
		return syscall.EHOSTUNREACH
	case "ENETUNREACH":
		return syscall.ENETUNREACH
	case "ENOTFOUND", "EAI_AGAIN":
		return &net.DNSError{Err: msg, IsNotFound: code == "ENOTFOUND", IsTemporary: code == "EAI_AGAIN"}
	}
	if code != "" {
		return errors.New(code + ": " + msg)
	}
	return errors.New(msg)
}

// newHostDialer returns the dialer mdnsresolve.SetHostDialer installs.
func newHostDialer(host js.Value) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		opErr := func(err error) error { return &net.OpError{Op: "dial", Net: network, Err: err} }
		switch network {
		case "tcp", "tcp4", "tcp6":
		default:
			return nil, opErr(errors.New("host lends tcp only"))
		}
		name, portText, err := net.SplitHostPort(address)
		if err != nil {
			return nil, opErr(err)
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			return nil, opErr(err)
		}
		timeoutMs := 0
		if dl, ok := ctx.Deadline(); ok {
			timeoutMs = int(time.Until(dl).Milliseconds())
			if timeoutMs <= 0 {
				return nil, opErr(os.ErrDeadlineExceeded)
			}
		}
		c := &hostConn{host: host, notify: make(chan struct{}, 1)}
		c.onEvent = js.FuncOf(c.handle)
		pending := await(host.Call("tcpConnect", name, port, timeoutMs, c.onEvent))
		select {
		case r := <-pending:
			if r.err != nil {
				c.onEvent.Release() // a failed connect sends no events
				if dnsErr, ok := r.err.(*net.DNSError); ok {
					dnsErr.Name = name
				}
				return nil, opErr(r.err)
			}
			c.id = r.val.Get("id").Int()
			c.local = tcpAddr(r.val.Get("localAddress"), r.val.Get("localPort"))
			c.remote = tcpAddr(r.val.Get("remoteAddress"), r.val.Get("remotePort"))
			return c, nil
		case <-ctx.Done():
			// The host may still connect; close that socket when it does.
			go func() {
				if r := <-pending; r.err == nil {
					host.Call("tcpClose", r.val.Get("id").Int())
				} else {
					c.onEvent.Release()
				}
			}()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, opErr(os.ErrDeadlineExceeded)
			}
			return nil, opErr(ctx.Err())
		}
	}
}

func tcpAddr(ip, port js.Value) net.Addr {
	a := &net.TCPAddr{}
	if ip.Type() == js.TypeString {
		if addr, err := netip.ParseAddr(ip.String()); err == nil {
			a.IP = addr.AsSlice()
			a.Zone = addr.Zone()
		}
	}
	if port.Type() == js.TypeNumber {
		a.Port = port.Int()
	}
	return a
}

// hostConn is a net.Conn over one host socket.
type hostConn struct {
	host          js.Value
	id            int
	local, remote net.Addr
	onEvent       js.Func
	notify        chan struct{} // wakes a blocked Read

	mu       sync.Mutex
	buf      []byte
	eof      bool
	err      error
	closed   bool
	rdl, wdl time.Time
}

func (c *hostConn) wake() {
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

// handle runs on the JS event loop: it must not block.
func (c *hostConn) handle(_ js.Value, args []js.Value) any {
	if len(args) == 0 {
		return nil
	}
	c.mu.Lock()
	switch args[0].String() {
	case "data":
		if len(args) > 1 {
			b := make([]byte, args[1].Get("length").Int())
			js.CopyBytesToGo(b, args[1])
			c.buf = append(c.buf, b...)
		}
	case "end":
		c.eof = true
	case "error":
		if len(args) > 1 && c.err == nil {
			c.err = hostError(args[1])
		}
	case "close":
		c.eof = true
		go c.onEvent.Release() // after this call returns; "close" is last
	}
	c.mu.Unlock()
	c.wake()
	return nil
}

func (c *hostConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		c.mu.Lock()
		switch {
		case len(c.buf) > 0:
			n := copy(p, c.buf)
			c.buf = c.buf[n:]
			if len(c.buf) == 0 {
				c.buf = nil
			}
			c.mu.Unlock()
			return n, nil
		case c.closed:
			c.mu.Unlock()
			return 0, net.ErrClosed
		case c.err != nil:
			err := c.err
			c.mu.Unlock()
			return 0, err
		case c.eof:
			c.mu.Unlock()
			return 0, io.EOF
		}
		dl := c.rdl
		c.mu.Unlock()
		if dl.IsZero() {
			<-c.notify
			continue
		}
		wait := time.Until(dl)
		if wait <= 0 {
			return 0, os.ErrDeadlineExceeded
		}
		t := time.NewTimer(wait)
		select {
		case <-c.notify:
		case <-t.C:
		}
		t.Stop()
	}
}

func (c *hostConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	closed, err, dl := c.closed, c.err, c.wdl
	c.mu.Unlock()
	if closed {
		return 0, net.ErrClosed
	}
	if err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	arr := js.Global().Get("Uint8Array").New(len(p))
	js.CopyBytesToJS(arr, p)
	pending := await(c.host.Call("tcpWrite", c.id, arr))
	var timeout <-chan time.Time
	if !dl.IsZero() {
		wait := time.Until(dl)
		if wait <= 0 {
			return 0, os.ErrDeadlineExceeded
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case r := <-pending:
		if r.err != nil {
			return 0, r.err
		}
		return len(p), nil
	case <-timeout:
		return 0, os.ErrDeadlineExceeded
	}
}

func (c *hostConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return net.ErrClosed
	}
	c.closed = true
	c.mu.Unlock()
	c.wake()
	c.host.Call("tcpClose", c.id)
	return nil
}

func (c *hostConn) LocalAddr() net.Addr  { return c.local }
func (c *hostConn) RemoteAddr() net.Addr { return c.remote }

func (c *hostConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.rdl, c.wdl = t, t
	c.mu.Unlock()
	c.wake()
	return nil
}

func (c *hostConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.rdl = t
	c.mu.Unlock()
	c.wake()
	return nil
}

func (c *hostConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.wdl = t
	c.mu.Unlock()
	return nil
}
