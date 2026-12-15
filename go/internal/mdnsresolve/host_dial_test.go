package mdnsresolve

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestHostDialerTakesEveryDial(t *testing.T) {
	t.Cleanup(func() { SetHostDialer(nil) })
	errHost := errors.New("host dial")
	var got []string
	var hadDeadline []bool
	SetHostDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
		_, ok := ctx.Deadline()
		got = append(got, network+" "+address)
		hadDeadline = append(hadDeadline, ok)
		return nil, errHost
	})

	// A ".local" name goes to the host as it is: no mDNS query, no
	// allow_unverified_local refusal, because the host resolves it.
	d := Dialer{Dialer: net.Dialer{Timeout: time.Second}}
	if _, err := d.DialContext(context.Background(), "tcp", "inverter.local:502"); !errors.Is(err, errHost) {
		t.Fatalf("local name: err = %v, want the host's", err)
	}
	if _, err := DialTimeoutWithOptions("tcp", "192.0.2.7:1883", 2*time.Second, false); !errors.Is(err, errHost) {
		t.Fatalf("address: err = %v, want the host's", err)
	}
	var noTimeout Dialer
	if _, err := noTimeout.DialContext(context.Background(), "tcp", "192.0.2.8:80"); !errors.Is(err, errHost) {
		t.Fatalf("no timeout: err = %v, want the host's", err)
	}

	want := []string{"tcp inverter.local:502", "tcp 192.0.2.7:1883", "tcp 192.0.2.8:80"}
	if len(got) != len(want) {
		t.Fatalf("host saw %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("host saw %v, want %v", got, want)
		}
	}
	// The embedded net.Dialer's timeout reaches the host as a deadline.
	if !hadDeadline[0] || !hadDeadline[1] || hadDeadline[2] {
		t.Fatalf("deadlines = %v, want [true true false]", hadDeadline)
	}
}

func TestNilHostDialerRestoresPlatformDial(t *testing.T) {
	SetHostDialer(func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("host dialer called after it was removed")
		return nil, nil
	})
	SetHostDialer(nil)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()
	conn, err := DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("platform dial: %v", err)
	}
	conn.Close()
}
