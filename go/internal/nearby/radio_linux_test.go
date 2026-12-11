//go:build linux

package nearby

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestOverARadio runs the setup service through the real BlueZ: the box on
// one Bluetooth adapter, and on a second one a central that does what a
// phone does. It scans for the service, connects, reads what the box says of
// itself, subscribes, writes an ask and opens the reply.
//
// It needs BlueZ on the system bus with two adapters in range of each other,
// and the right to use them. Two virtual controllers do (btvirt -L -l2, with
// the hci_vhci kernel module); so do two real ones. Skipped unless asked for:
//
//	FTW_NEARBY_RADIO=1 go test -run TestOverARadio -v ./internal/nearby/
//
// FTW_NEARBY_RADIO=central is the phone alone, for a box that is already on
// the air: a Core on this computer's other adapter, or a box in the room. It
// asks once and expects a pairing link, or the refusal FTW_NEARBY_EXPECT
// names. FTW_NEARBY_CENTRAL names the adapter to scan with, as hci1. The
// link is a secret and is never printed.
func TestOverARadio(t *testing.T) {
	mode := os.Getenv("FTW_NEARBY_RADIO")
	if mode == "" {
		t.Skip("set FTW_NEARBY_RADIO=1 to run over BlueZ's adapters")
	}
	phoneOnly := mode == "central"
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
	if len(adapters) == 0 || (!phoneOnly && len(adapters) < 2) {
		t.Fatalf("%d Bluetooth adapters; the box needs one and the central another", len(adapters))
	}
	// The box takes the first adapter, as findAdapter does; the central the
	// second, or the one named.
	central := dbus.ObjectPath(adapters[len(adapters)-1])
	if len(adapters) > 1 {
		central = dbus.ObjectPath(adapters[1])
	}
	if name := os.Getenv("FTW_NEARBY_CENTRAL"); name != "" {
		central = dbus.ObjectPath("/org/bluez/" + name)
	}
	if err := bluez(central).Call(ifaceProps+".Set", noStart, ifaceAdapter, "Powered", dbus.MakeVariant(true)).Err; err != nil {
		t.Fatalf("switching %s on: %v", central, plain(err))
	}

	box := newFakeBox(t, "FTW-RADIO1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	if !phoneOnly {
		go func() {
			served <- BlueZ{Log: quiet()}.Serve(ctx, NewDesk(box, quiet()))
		}()
		defer func() {
			cancel()
			select {
			case err := <-served:
				if err != nil {
					t.Errorf("Serve: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Error("Serve did not return")
			}
		}()
	}

	// Scan for the service, as the phone does.
	filter := map[string]dbus.Variant{
		"UUIDs": dbus.MakeVariant([]string{ServiceUUID}), "Transport": dbus.MakeVariant("le"),
	}
	if err := bluez(central).Call(ifaceAdapter+".SetDiscoveryFilter", noStart, filter).Err; err != nil {
		t.Fatalf("SetDiscoveryFilter: %v", err)
	}
	if err := bluez(central).Call(ifaceAdapter+".StartDiscovery", noStart).Err; err != nil {
		t.Fatalf("StartDiscovery: %v", err)
	}
	var device dbus.ObjectPath
	scanStarted := time.Now()
	for device == "" {
		if time.Since(scanStarted) > 40*time.Second {
			t.Fatal("the central did not see the box's service in 40 s")
		}
		select {
		case err := <-served:
			t.Fatalf("the box left the air: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
		for path, ifaces := range managed() {
			dev, ok := ifaces["org.bluez.Device1"]
			if !ok || !strings.HasPrefix(string(path), string(central)+"/") {
				continue
			}
			uuids, _ := dev["UUIDs"].Value().([]string)
			if slices.Contains(uuids, ServiceUUID) {
				device = path
				t.Logf("found %s (%v) after %s", path, dev["Name"].Value(), time.Since(scanStarted).Round(100*time.Millisecond))
			}
		}
	}
	_ = bluez(central).Call(ifaceAdapter+".StopDiscovery", noStart).Err
	defer func() {
		_ = bluez(device).Call("org.bluez.Device1.Disconnect", noStart).Err
		_ = bluez(central).Call(ifaceAdapter+".RemoveDevice", noStart, device).Err
	}()

	// Connect and find the two characteristics.
	connectCtx, done := context.WithTimeout(ctx, 30*time.Second)
	err = bluez(device).CallWithContext(connectCtx, "org.bluez.Device1.Connect", noStart).Err
	done()
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	chars := map[string]dbus.ObjectPath{}
	resolveStarted := time.Now()
	for len(chars) < 3 {
		if time.Since(resolveStarted) > 30*time.Second {
			t.Fatalf("the box's characteristics did not appear in 30 s: %v", chars)
		}
		time.Sleep(300 * time.Millisecond)
		for path, ifaces := range managed() {
			char, ok := ifaces[ifaceChar]
			if !ok || !strings.HasPrefix(string(path), string(device)+"/") {
				continue
			}
			if uuid, _ := char["UUID"].Value().(string); uuid == InfoUUID || uuid == PairUUID || uuid == ResetUUID {
				chars[uuid] = path
			}
		}
	}

	// What the box says of itself.
	var raw []byte
	if err := bluez(chars[InfoUUID]).Call(ifaceChar+".ReadValue", noStart, map[string]dbus.Variant{}).Store(&raw); err != nil {
		t.Fatalf("reading info: %v", err)
	}
	var info Info
	if err := json.Unmarshal(raw, &info); err != nil || info.V != 1 || info.State != StateNew || !strings.HasPrefix(info.Name, "FTW-") {
		t.Fatalf("info %s, %v", raw, err)
	}
	if !phoneOnly && info.Name != "FTW-RADIO1" {
		t.Fatalf("another box answered: %s", raw)
	}
	t.Logf("the box says it is %s and %s", info.Name, info.State)

	// Each notification arrives whole on a socket of its own, so pieces
	// that follow closely are not folded into one property change.
	subscribe := func(uuid string) *os.File {
		t.Helper()
		var fd dbus.UnixFD
		var mtu uint16
		if err := bluez(chars[uuid]).Call(ifaceChar+".AcquireNotify", noStart, map[string]dbus.Variant{}).Store(&fd, &mtu); err != nil {
			t.Fatalf("subscribing: %v", err)
		}
		t.Logf("subscribed; the link carries %d bytes a notification", int(mtu)-3)
		return os.NewFile(uintptr(fd), "notifications")
	}
	askOn := func(uuid string, notes *os.File, request []byte) ([]byte, int) {
		t.Helper()
		if err := bluez(chars[uuid]).Call(ifaceChar+".WriteValue", noStart, request,
			map[string]dbus.Variant{"type": dbus.MakeVariant("request")}).Err; err != nil {
			t.Fatalf("writing the ask: %v", err)
		}
		var all []byte
		pieces := 0
		buf := make([]byte, 1024)
		for {
			_ = notes.SetReadDeadline(time.Now().Add(15 * time.Second))
			n, err := notes.Read(buf)
			if err != nil {
				t.Fatalf("after %d bytes in %d pieces: %v", len(all), pieces, err)
			}
			pieces++
			all = append(all, buf[:n]...)
			if len(all) >= 2 && len(all) == 2+(int(all[0])<<8|int(all[1])) {
				t.Logf("reply of %d bytes in %d pieces", len(all)-2, pieces)
				return all[2:], pieces
			}
		}
	}
	notes := subscribe(PairUUID)
	defer notes.Close()
	askOnce := func(request []byte) ([]byte, int) { return askOn(PairUUID, notes, request) }

	phone, request := ask(t)
	reply, _ := askOnce(request)
	link, why, err := open(phone, reply)
	if phoneOnly {
		// A real box: its link is a secret, so only its shape is told.
		want := os.Getenv("FTW_NEARBY_EXPECT")
		switch {
		case err != nil:
			t.Fatalf("the reply did not open: %v", err)
		case want != "" && want != "link":
			if why != want {
				t.Fatalf("refusal %q, want %q", why, want)
			}
			t.Logf("the box refused: %s", why)
		case why != "":
			t.Fatalf("the box refused: %s", why)
		case !strings.HasPrefix(link, "https://app.ftw.energy/p#v3.") || strings.Count(link, ".") != 7:
			t.Fatalf("a link of %d characters that is not a v3 pairing link", len(link))
		default:
			t.Logf("the box handed over a v3 pairing link of %d characters", len(link))
		}
		return
	}
	if err != nil || why != "" || link != fakeLink {
		t.Fatalf("link %q, refusal %q, %v", link, why, err)
	}

	// A reply longer than one notification crosses in order and whole. A
	// real link is a few hundred bytes; this one is far longer on purpose.
	box.link = fakeLink + "." + strings.Repeat("0123456789abcdef", 100)
	phone, request = ask(t)
	reply, pieces := askOnce(request)
	if link, _, err := open(phone, reply); err != nil || link != box.link {
		t.Fatalf("a long link: %d characters back, %v", len(link), err)
	}
	if pieces < 3 {
		t.Fatalf("a reply of %d bytes crossed in %d pieces", len(reply), pieces)
	}

	// The owner arrives while the phone is still connected.
	box.pairs(phone)
	other, request := ask(t)
	reply, _ = askOnce(request)
	if _, why, _ := open(other, reply); why != ReasonOwned {
		t.Fatalf("an owned box: refusal %q", why)
	}

	// The owner's phone resets the box; a stranger's does not.
	resets := subscribe(ResetUUID)
	defer resets.Close()
	challenge, _ := askOn(ResetUUID, resets, challengeAsk)
	if reply, _ := askOn(ResetUUID, resets, resetAsk(t, other, box.Key(), challenge)); refusalOf(reply) != ReasonDenied {
		t.Fatalf("a stranger's reset: %x", reply)
	}
	challenge, _ = askOn(ResetUUID, resets, challengeAsk)
	if reply, _ := askOn(ResetUUID, resets, resetAsk(t, phone, box.Key(), challenge)); !bytes.Equal(reply, Done()) {
		t.Fatalf("an owner's reset: %x", reply)
	}
	select {
	case <-box.restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the box did not restart after its reset")
	}
}
