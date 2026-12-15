//go:build linux

package nearby

import (
	"context"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestBondOverARadio is the part of first setup a phone does before it gives
// the box a network: it bonds with the box (Just Works) and writes the
// network over the encrypted link. Over BlueZ's own adapters, as
// TestOverARadio: FTW_NEARBY_RADIO=1. FTW_NEARBY_RADIO=owns runs the box as
// one that owns the computer's Bluetooth, which switches its adapter off
// and on first.
func TestBondOverARadio(t *testing.T) {
	if os.Getenv("FTW_NEARBY_RADIO") == "" {
		t.Skip("set FTW_NEARBY_RADIO=1 to run over BlueZ's adapters")
	}
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	bluez := func(path dbus.ObjectPath) dbus.BusObject { return conn.Object(bluezName, path) }
	managed := func() map[dbus.ObjectPath]map[string]map[string]dbus.Variant {
		t.Helper()
		var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
		if err := bluez("/").Call(ifaceManager+".GetManagedObjects", noStart).Store(&objects); err != nil {
			t.Fatalf("BlueZ: %v", plain(err))
		}
		return objects
	}
	var adapters []string
	for path, ifaces := range managed() {
		if _, ok := ifaces[ifaceAdapter]; ok {
			adapters = append(adapters, string(path))
		}
	}
	sort.Strings(adapters)
	if len(adapters) < 2 {
		t.Fatalf("%d Bluetooth adapters; the box needs one and the central another", len(adapters))
	}
	central := dbus.ObjectPath(adapters[1])
	if err := bluez(central).Call(ifaceProps+".Set", noStart, ifaceAdapter, "Powered", dbus.MakeVariant(true)).Err; err != nil {
		t.Fatalf("switching %s on: %v", central, plain(err))
	}
	// The virtual radio reports an advertisement once: listen first.
	filter := map[string]dbus.Variant{"UUIDs": dbus.MakeVariant([]string{ServiceUUID}), "Transport": dbus.MakeVariant("le")}
	if err := bluez(central).Call(ifaceAdapter+".SetDiscoveryFilter", noStart, filter).Err; err != nil {
		t.Fatalf("SetDiscoveryFilter: %v", err)
	}
	if err := bluez(central).Call(ifaceAdapter+".StartDiscovery", noStart).Err; err != nil {
		t.Fatalf("StartDiscovery: %v", err)
	}

	box := newFakeBox(t, "FTW-RADIO2")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	owns := os.Getenv("FTW_NEARBY_RADIO") == "owns"
	go func() { served <- BlueZ{Log: quiet(), OwnsBluetooth: owns}.Serve(ctx, NewDesk(box, quiet())) }()
	defer func() {
		cancel()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not return")
		}
	}()

	var device dbus.ObjectPath
	started := time.Now()
	for device == "" {
		if time.Since(started) > 40*time.Second {
			t.Fatal("the central did not see the box's service in 40 s")
		}
		select {
		case err := <-served:
			t.Fatalf("the box left the air: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
		for path, ifaces := range managed() {
			dev, ok := ifaces[ifaceDevice]
			if !ok || !strings.HasPrefix(string(path), string(central)+"/") {
				continue
			}
			if uuids, _ := dev["UUIDs"].Value().([]string); slices.Contains(uuids, ServiceUUID) {
				device = path
			}
		}
	}
	_ = bluez(central).Call(ifaceAdapter+".StopDiscovery", noStart).Err
	defer func() {
		_ = bluez(device).Call(ifaceDevice+".Disconnect", noStart).Err
		_ = bluez(central).Call(ifaceAdapter+".RemoveDevice", noStart, device).Err
	}()
	connectCtx, done := context.WithTimeout(ctx, 30*time.Second)
	err = bluez(device).CallWithContext(connectCtx, ifaceDevice+".Connect", noStart).Err
	done()
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	var wifi dbus.ObjectPath
	resolve := time.Now()
	for wifi == "" {
		if time.Since(resolve) > 30*time.Second {
			t.Fatal("the network characteristic did not appear in 30 s")
		}
		time.Sleep(300 * time.Millisecond)
		for path, ifaces := range managed() {
			char, ok := ifaces[ifaceChar]
			if ok && strings.HasPrefix(string(path), string(device)+"/") {
				if uuid, _ := char["UUID"].Value().(string); uuid == WifiUUID {
					wifi = path
				}
			}
		}
	}
	network := Wifi{SSID: "Orion", Password: "correct horse"}.Bytes()
	write := func() error {
		writeCtx, done := context.WithTimeout(ctx, 20*time.Second)
		defer done()
		return bluez(wifi).CallWithContext(writeCtx, ifaceChar+".WriteValue", noStart, network, map[string]dbus.Variant{"type": dbus.MakeVariant("request")}).Err
	}
	// BlueZ as the central bonds by itself when the box says the link is
	// not encrypted, as a phone does; one that does not is asked to.
	bondStarted := time.Now()
	if err := write(); err != nil {
		t.Logf("a network before bonding: %v", plain(err))
		pairCtx, done := context.WithTimeout(ctx, 45*time.Second)
		err = bluez(device).CallWithContext(pairCtx, ifaceDevice+".Pair", noStart).Err
		done()
		if err != nil {
			t.Fatalf("the central could not bond with the box: %v", plain(err))
		}
		if err := write(); err != nil {
			t.Fatalf("a network over the bonded link: %v", plain(err))
		}
	}
	var paired dbus.Variant
	if err := bluez(device).Call(ifaceProps+".Get", noStart, ifaceDevice, "Paired").Store(&paired); err != nil || paired.Value() != true {
		t.Fatalf("the network went through but the central is not bonded with the box: %v, %v", paired, err)
	}
	t.Logf("bonded and written in %s (the box owns Bluetooth: %v)", time.Since(bondStarted).Round(100*time.Millisecond), owns)
	select {
	case got := <-box.joins:
		t.Logf("the box was given %q over the encrypted link", got.SSID)
	case <-time.After(5 * time.Second):
		t.Fatal("the box never heard of the network")
	}
}
