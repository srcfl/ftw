package main

import (
	"context"
	"net/netip"
	"sync"
	"time"
)

// demoNet stands in for NetworkManager under -demo, so the setup page can
// be reviewed in a browser on any computer. Nothing on the computer
// changes. The password "wrong-password" fails as a refused one would.
type demoNet struct {
	mu   sync.Mutex
	snap Snapshot
}

func newDemoNet(cable bool) *demoNet {
	d := &demoNet{snap: Snapshot{Radio: radioIdle}}
	if cable {
		d.snap.Uplinks = []Uplink{{Kind: "ethernet", Iface: "eth0", Addr: netip.MustParseAddr("192.168.1.23")}}
	}
	return d
}

func (d *demoNet) Snapshot(context.Context) (Snapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.snap, nil
}

func (d *demoNet) Scan(context.Context) ([]Network, error) {
	return []Network{
		{SSID: "Hemma", Strength: 82, Secured: true},
		{SSID: "Hemma 5G", Strength: 64, Secured: true},
		{SSID: "Grannen", Strength: 41, Secured: true},
		{SSID: "Kafé gäst", Strength: 23},
	}, nil
}

func (d *demoNet) StartAP(context.Context, string, string, netip.Prefix) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.snap.Radio = radioAP
	return nil
}

func (d *demoNet) StopAP(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.snap.Radio = radioIdle
	return nil
}

func (d *demoNet) Join(ctx context.Context, _, psk string, _ bool) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(3 * time.Second):
	}
	if psk == "wrong-password" {
		return &JoinError{Reason: reasonPassword}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.snap.Radio = radioClient
	return nil
}

func (d *demoNet) ActivateSaved(context.Context) error { return nil }
