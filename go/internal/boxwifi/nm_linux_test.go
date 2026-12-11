//go:build linux

package boxwifi

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// These tests stand in for NetworkManager on a bus of their own: they take
// its name, keep the profiles the box saves, and join or refuse a network
// as NetworkManager tells of it. What they cannot show is a radio.

func privateBus(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon on this computer")
	}
	cmd := exec.Command(path, "--session", "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("dbus-daemon would not start: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Skipf("dbus-daemon gave no address: %v", err)
	}
	return strings.TrimSpace(line)
}

const (
	fakeDev    = dbus.ObjectPath("/org/freedesktop/NetworkManager/Devices/3")
	fakeAP     = dbus.ObjectPath("/org/freedesktop/NetworkManager/AccessPoint/1")
	fakeActive = dbus.ObjectPath("/org/freedesktop/NetworkManager/ActiveConnection/1")
)

// fakeNM is NetworkManager with one Wi-Fi device. A network joins when its
// password is "correct horse", and is refused for its password otherwise.
type fakeNM struct {
	conn *dbus.Conn

	mu       sync.Mutex
	devState uint32
	onAir    string // the network the device is on
	active   uint32
	profiles map[dbus.ObjectPath]settings
	next     int
	deleted  []string
}

func newFakeNM(t *testing.T, addr string) *fakeNM {
	t.Helper()
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	f := &fakeNM{conn: conn, devState: 30, profiles: map[dbus.ObjectPath]settings{}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	props := func(get func(name string) (any, bool)) map[string]any {
		return map[string]any{
			"Get": func(_ string, name string) (dbus.Variant, *dbus.Error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				v, ok := get(name)
				if !ok {
					return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", []any{name})
				}
				return dbus.MakeVariant(v), nil
			},
			"Set": func(string, string, dbus.Variant) *dbus.Error { return nil },
		}
	}
	must(conn.ExportMethodTable(props(func(name string) (any, bool) {
		if name == "State" {
			if f.devState == stateActive {
				return uint32(connectedGlobal), true
			}
			return uint32(20), true
		}
		return nil, false
	}), nmPath, propsIface))
	must(conn.ExportMethodTable(props(func(name string) (any, bool) {
		switch name {
		case "DeviceType":
			return uint32(devWifi), true
		case "Interface":
			return "wlan0", true
		case "State":
			return f.devState, true
		case "ActiveAccessPoint":
			if f.onAir == "" {
				return dbus.ObjectPath("/"), true
			}
			return fakeAP, true
		}
		return nil, false
	}), fakeDev, propsIface))
	must(conn.ExportMethodTable(props(func(name string) (any, bool) {
		if name == "Ssid" {
			return []byte(f.onAir), true
		}
		return nil, false
	}), fakeAP, propsIface))
	must(conn.ExportMethodTable(props(func(name string) (any, bool) {
		if name == "State" && f.active != 0 {
			return f.active, true
		}
		return nil, false
	}), fakeActive, propsIface))
	must(conn.ExportMethodTable(map[string]any{
		"GetDevices": func() ([]dbus.ObjectPath, *dbus.Error) { return []dbus.ObjectPath{fakeDev}, nil },
		"ActivateConnection": func(profile, dev, _ dbus.ObjectPath) (dbus.ObjectPath, *dbus.Error) {
			f.mu.Lock()
			s, ok := f.profiles[profile]
			f.active = 1
			f.mu.Unlock()
			if !ok {
				return "", dbus.NewError("org.freedesktop.NetworkManager.UnknownConnection", nil)
			}
			go f.join(s)
			return fakeActive, nil
		},
	}, nmPath, nmIface))
	must(conn.ExportMethodTable(map[string]any{
		"ListConnections": func() ([]dbus.ObjectPath, *dbus.Error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var out []dbus.ObjectPath
			for p := range f.profiles {
				out = append(out, p)
			}
			return out, nil
		},
		"AddConnection": func(s settings) (dbus.ObjectPath, *dbus.Error) {
			return f.add(t, s), nil
		},
	}, settingsPath, settingsIface))
	reply, err := conn.RequestName(nmDest, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("could not take the name %s: %v", nmDest, err)
	}
	return f
}

func (f *fakeNM) add(t *testing.T, s settings) dbus.ObjectPath {
	f.mu.Lock()
	f.next++
	path := dbus.ObjectPath("/org/freedesktop/NetworkManager/Settings/" + string(rune('0'+f.next)))
	f.profiles[path] = s
	f.mu.Unlock()
	id, _ := s["connection"]["id"].Value().(string)
	_ = f.conn.ExportMethodTable(map[string]any{
		"GetSettings": func() (settings, *dbus.Error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.profiles[path], nil
		},
		"Delete": func() *dbus.Error {
			f.mu.Lock()
			defer f.mu.Unlock()
			delete(f.profiles, path)
			f.deleted = append(f.deleted, id)
			return nil
		},
	}, path, connIface)
	return path
}

// join plays NetworkManager joining s: connected, or failed for the
// password, with the reason in a StateChanged signal as NetworkManager
// sends it.
func (f *fakeNM) join(s settings) {
	time.Sleep(20 * time.Millisecond)
	psk, _ := s["802-11-wireless-security"]["psk"].Value().(string)
	ssid, _ := s["802-11-wireless"]["ssid"].Value().([]byte)
	f.mu.Lock()
	if psk == "correct horse" {
		f.devState, f.active, f.onAir = stateActive, acActivated, string(ssid)
		f.mu.Unlock()
		return
	}
	f.devState, f.active = stateFailed, acDeactivated
	f.mu.Unlock()
	_ = f.conn.Emit(fakeDev, devIface+".StateChanged", uint32(stateFailed), uint32(50), uint32(7))
}

func (f *fakeNM) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.profiles {
		id, _ := s["connection"]["id"].Value().(string)
		out = append(out, id)
	}
	return out
}

func (f *fakeNM) on() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.onAir
}

func netOn(addr string) *Net {
	return &Net{bus: func() (*dbus.Conn, error) { return dbus.Connect(addr) }, now: time.Now}
}

func TestTheBoxSavesTheNetworkAndJoinsIt(t *testing.T) {
	addr := privateBus(t)
	f := newFakeNM(t, addr)
	// A profile saved for the same network before, by the setup page.
	f.add(t, homeSettings("wlan0", "Orion", "an old password", false, false))
	n := netOn(addr)
	if n.Online() {
		t.Fatal("online before joining")
	}
	if err := n.Join(context.Background(), "Orion", "correct horse", false, false); err != nil {
		t.Fatal(err)
	}
	if ids := f.ids(); len(ids) != 1 || ids[0] != "ftw-wifi Orion" {
		t.Fatalf("profiles %v", ids)
	}
	if on := f.on(); on != "Orion" {
		t.Fatalf("on %q", on)
	}
	// Online is remembered a moment; a new Net asks again.
	if !netOn(addr).Online() {
		t.Fatal("offline after joining")
	}
	// The network it is on already is left as it is.
	saved := len(f.ids())
	if err := n.Join(context.Background(), "Orion", "anything at all", false, false); err != nil || len(f.ids()) != saved {
		t.Fatalf("joining the network it is on: %v, %d profiles", err, len(f.ids()))
	}
}

func TestANetworkThatRefusesTheBoxIsRemovedAgain(t *testing.T) {
	addr := privateBus(t)
	f := newFakeNM(t, addr)
	err := netOn(addr).Join(context.Background(), "Orion", "a wrong password", false, false)
	var je *JoinError
	if !errors.As(err, &je) || je.Reason != ReasonPassword {
		t.Fatalf("%v", err)
	}
	if ids := f.ids(); len(ids) != 0 {
		t.Fatalf("a refused network left saved: %v", ids)
	}
}

func TestNoNetworkManagerIsAFailureNotAHang(t *testing.T) {
	addr := privateBus(t)
	ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	err := netOn(addr).Join(ctx, "Orion", "correct horse", false, false)
	var je *JoinError
	if !errors.As(err, &je) || je.Reason != ReasonFailed {
		t.Fatalf("%v", err)
	}
}
