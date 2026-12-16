// Package boxwifi joins the box to a Wi-Fi network through NetworkManager,
// and says whether the box has a way out to the internet. Proposed, with
// Bluetooth setup (internal/nearby): a phone beside a new box gives it the
// network it is on.
//
// It saves networks as the box image's network service (go/tools/box-net
// on srcfl/ftw#2241) does, so both see the same ones: a profile named
// "ftw-wifi <name>", joined automatically, IPv4 required. A network that
// refuses the box is removed again, so a wrong password is not retried.
// Secrets go in D-Bus messages, never on a command line.
//
// NetworkManager decides every change through polkit: the box's account
// needs network-control and settings.modify.system (scripts/install.sh).
package boxwifi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// Why a join failed, as JoinError.Reason.
const (
	ReasonPassword = "password" // the network refused the password
	ReasonNotFound = "notfound" // no network by that name in range
	ReasonAddress  = "address"  // joined, but the network gave no IPv4 address
	ReasonFailed   = "failed"   // anything else
)

// JoinError is a network the box did not join, and why.
type JoinError struct {
	Reason string
	Err    error
}

func (e *JoinError) Error() string {
	if e.Err != nil {
		return "wifi: " + e.Reason + ": " + e.Err.Error()
	}
	return "wifi: " + e.Reason
}

func (e *JoinError) Unwrap() error { return e.Err }

const (
	nmDest        = "org.freedesktop.NetworkManager"
	nmPath        = dbus.ObjectPath("/org/freedesktop/NetworkManager")
	nmIface       = "org.freedesktop.NetworkManager"
	devIface      = nmIface + ".Device"
	wifiIface     = devIface + ".Wireless"
	apIface       = nmIface + ".AccessPoint"
	activeIface   = nmIface + ".Connection.Active"
	settingsPath  = dbus.ObjectPath("/org/freedesktop/NetworkManager/Settings")
	settingsIface = nmIface + ".Settings"
	connIface     = settingsIface + ".Connection"
	propsIface    = "org.freedesktop.DBus.Properties"

	// homePrefix names the profiles saved for a home network, as box-net
	// names them.
	homePrefix = "ftw-wifi"

	devWifi       = 2
	stateActive   = 100
	stateFailed   = 120
	acActivated   = 2
	acDeactivated = 4
	// connectedGlobal is NM_STATE_CONNECTED_GLOBAL: a way out to the
	// internet, as far as NetworkManager knows.
	connectedGlobal = 70
	// connectedLocal is NM_STATE_CONNECTED_LOCAL: a network of any reach.
	// Below it the box has none.
	connectedLocal = 50

	// joinPatience is how long a join may take before the box gives up.
	joinPatience = 45 * time.Second
	// onlineFresh is how long an answer to Online stays good: a phone
	// reads it every second or two while it waits.
	onlineFresh  = 2 * time.Second
	callPatience = 2 * time.Second
)

type settings = map[string]map[string]dbus.Variant

// Net is the box's network as Bluetooth setup uses it.
type Net struct {
	// bus dials the system bus; a test dials its own.
	bus func() (*dbus.Conn, error)
	// route reads the kernel's routes, for a box without NetworkManager.
	route func() (io.ReadCloser, error)
	now   func() time.Time

	mu     sync.Mutex
	at     time.Time
	online bool
	down   bool
}

// System is the box's own network.
func System() *Net {
	n := &Net{bus: func() (*dbus.Conn, error) { return dbus.ConnectSystemBus() }, now: time.Now}
	if runtime.GOOS == "linux" {
		n.route = func() (io.ReadCloser, error) { return os.Open("/proc/net/route") }
	}
	return n
}

// Online reports that the box has a way out to the internet: NetworkManager
// says so, or, where it does not run, the kernel has a default route. A
// computer that is not Linux is taken as online.
func (n *Net) Online() bool {
	online, _ := n.look()
	return online
}

// Down reports that the box has no network at all: NetworkManager has no
// connection up, or, where it does not run, the kernel has no default
// route. A box that is down has no way out, whatever a link made before
// the network went still believes.
func (n *Net) Down() bool {
	_, down := n.look()
	return down
}

func (n *Net) look() (online, down bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.at.IsZero() && n.now().Sub(n.at) < onlineFresh {
		return n.online, n.down
	}
	n.online, n.down = n.check()
	n.at = n.now()
	return n.online, n.down
}

func (n *Net) check() (online, down bool) {
	if conn, err := n.bus(); err == nil {
		defer conn.Close()
		ctx, done := context.WithTimeout(context.Background(), callPatience)
		defer done()
		var state uint32
		err := conn.Object(nmDest, nmPath).CallWithContext(ctx, propsIface+".Get", dbus.FlagNoAutoStart,
			nmIface, "State").Store(&state)
		if err == nil {
			return state >= connectedGlobal, state < connectedLocal
		}
	}
	// No routes to read: not Linux, so not a box this setup is for.
	if n.route == nil {
		return true, false
	}
	r, err := n.route()
	if err != nil {
		// Not known to be online, and not known to be down.
		return false, false
	}
	defer r.Close()
	route := defaultRoute(r)
	return route, !route
}

// defaultRoute reads /proc/net/route: a route to anywhere, up, through a
// gateway, on an interface that is not loopback.
func defaultRoute(r io.Reader) bool {
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		f := strings.Fields(lines.Text())
		if len(f) < 4 || f[0] == "Iface" || f[0] == "lo" || f[1] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err == nil && flags&0x1 != 0 && flags&0x2 != 0 {
			return true
		}
	}
	return false
}

// Join saves the network and joins it on the box's Wi-Fi. It returns once
// the box is on it, or a *JoinError. A box already on that network is left
// as it is.
func (n *Net) Join(ctx context.Context, ssid, psk string, hidden, saeOnly bool) error {
	if ssid == "" {
		return &JoinError{Reason: ReasonFailed, Err: errors.New("no network name")}
	}
	conn, err := n.bus()
	if err != nil {
		return &JoinError{Reason: ReasonFailed, Err: fmt.Errorf("no system bus: %w", err)}
	}
	defer conn.Close()
	m := nm{conn: conn}
	dev, err := m.wifiDevice(ctx)
	if err != nil {
		return &JoinError{Reason: ReasonFailed, Err: err}
	}
	_ = m.obj(nmPath).SetProperty(nmIface+".WirelessEnabled", dbus.MakeVariant(true))
	if dev.state == stateActive && m.currentSSID(ctx, dev.path) == ssid {
		return nil
	}
	homes, err := m.savedHomes(ctx)
	if err != nil {
		return &JoinError{Reason: ReasonFailed, Err: permission(err)}
	}
	var saved dbus.ObjectPath
	if err := m.obj(settingsPath).CallWithContext(ctx, settingsIface+".AddConnection", 0,
		homeSettings(dev.iface, ssid, psk, hidden, saeOnly)).Store(&saved); err != nil {
		return &JoinError{Reason: ReasonFailed, Err: fmt.Errorf("saving the network: %w", permission(err))}
	}
	active, err := m.activate(ctx, saved, dev.path)
	if err == nil {
		err = m.wait(ctx, active, dev.path, joinPatience)
	} else {
		err = &JoinError{Reason: ReasonFailed, Err: permission(err)}
	}
	if err != nil {
		// A network that refused the box must not keep being tried with a
		// wrong password.
		_ = m.obj(saved).CallWithContext(context.WithoutCancel(ctx), connIface+".Delete", 0).Err
		return err
	}
	// The new profile replaces any saved before for the same network.
	for _, h := range homes {
		if h.ssid == ssid && strings.HasPrefix(h.id, homePrefix) && h.path != saved {
			_ = m.obj(h.path).CallWithContext(ctx, connIface+".Delete", 0).Err
		}
	}
	return nil
}

// permission names a polkit refusal for what it is.
func permission(err error) error {
	var dErr dbus.Error
	if errors.As(err, &dErr) && strings.HasSuffix(dErr.Name, ".PermissionDenied") {
		return fmt.Errorf("this account may not change the box's network (polkit, scripts/install.sh): %w", err)
	}
	return err
}

// homeSettings is a saved home network, as box-net saves one.
func homeSettings(iface, ssid, psk string, hidden, saeOnly bool) settings {
	wifi := map[string]dbus.Variant{
		"ssid": dbus.MakeVariant([]byte(ssid)),
		"mode": dbus.MakeVariant("infrastructure"),
	}
	if hidden {
		wifi["hidden"] = dbus.MakeVariant(true)
	}
	s := settings{
		"connection": {
			"id":                   dbus.MakeVariant(homePrefix + " " + ssid),
			"type":                 dbus.MakeVariant("802-11-wireless"),
			"autoconnect":          dbus.MakeVariant(true),
			"autoconnect-priority": dbus.MakeVariant(int32(10)),
			"interface-name":       dbus.MakeVariant(iface),
		},
		"802-11-wireless": wifi,
		// FTW reaches the home's equipment over IPv4, so a network that
		// gives no IPv4 address is not joined.
		"ipv4": {"method": dbus.MakeVariant("auto"), "may-fail": dbus.MakeVariant(false)},
		"ipv6": {"method": dbus.MakeVariant("auto")},
	}
	if psk != "" {
		mgmt := "wpa-psk"
		if saeOnly {
			mgmt = "sae"
		}
		s["802-11-wireless-security"] = map[string]dbus.Variant{
			"key-mgmt": dbus.MakeVariant(mgmt),
			"psk":      dbus.MakeVariant(psk),
		}
	}
	return s
}

// joinReason reads NetworkManager's NMDeviceStateReason.
func joinReason(r uint32) string {
	switch r {
	case 7, 8, 9, 10, 11: // no secrets; supplicant disconnect, config, failed, timeout
		return ReasonPassword
	case 53: // SSID not found
		return ReasonNotFound
	case 5, 6: // IP config unavailable or expired
		return ReasonAddress
	default:
		return ReasonFailed
	}
}

// nm is one conversation with NetworkManager.
type nm struct{ conn *dbus.Conn }

func (n nm) obj(path dbus.ObjectPath) dbus.BusObject { return n.conn.Object(nmDest, path) }

func (n nm) prop(path dbus.ObjectPath, name string, out any) error {
	v, err := n.obj(path).GetProperty(name)
	if err != nil {
		return err
	}
	return v.Store(out)
}

type device struct {
	path  dbus.ObjectPath
	iface string
	state uint32
}

// wifiDevice is the box's first Wi-Fi device.
func (n nm) wifiDevice(ctx context.Context) (device, error) {
	var paths []dbus.ObjectPath
	if err := n.obj(nmPath).CallWithContext(ctx, nmIface+".GetDevices", dbus.FlagNoAutoStart).Store(&paths); err != nil {
		return device{}, fmt.Errorf("NetworkManager does not answer: %w", err)
	}
	for _, p := range paths {
		var kind uint32
		d := device{path: p}
		if n.prop(p, devIface+".DeviceType", &kind) != nil || kind != devWifi ||
			n.prop(p, devIface+".Interface", &d.iface) != nil || n.prop(p, devIface+".State", &d.state) != nil {
			continue
		}
		return d, nil
	}
	return device{}, errors.New("this box has no Wi-Fi")
}

// currentSSID is the network the Wi-Fi device is on, or "".
func (n nm) currentSSID(_ context.Context, dev dbus.ObjectPath) string {
	var ap dbus.ObjectPath
	if n.prop(dev, wifiIface+".ActiveAccessPoint", &ap) != nil || ap == "" || ap == "/" {
		return ""
	}
	var ssid []byte
	if n.prop(ap, apIface+".Ssid", &ssid) != nil {
		return ""
	}
	return string(ssid)
}

type savedHome struct {
	path dbus.ObjectPath
	id   string
	ssid string
}

// savedHomes lists saved Wi-Fi client profiles.
func (n nm) savedHomes(ctx context.Context) ([]savedHome, error) {
	var paths []dbus.ObjectPath
	if err := n.obj(settingsPath).CallWithContext(ctx, settingsIface+".ListConnections", 0).Store(&paths); err != nil {
		return nil, err
	}
	var out []savedHome
	for _, p := range paths {
		var s settings
		if err := n.obj(p).CallWithContext(ctx, connIface+".GetSettings", 0).Store(&s); err != nil {
			continue
		}
		kind, _ := s["connection"]["type"].Value().(string)
		mode, _ := s["802-11-wireless"]["mode"].Value().(string)
		if kind != "802-11-wireless" || mode == "ap" {
			continue
		}
		id, _ := s["connection"]["id"].Value().(string)
		ssid, _ := s["802-11-wireless"]["ssid"].Value().([]byte)
		out = append(out, savedHome{path: p, id: id, ssid: string(ssid)})
	}
	return out, nil
}

func (n nm) activate(ctx context.Context, conn, dev dbus.ObjectPath) (dbus.ObjectPath, error) {
	var active dbus.ObjectPath
	err := n.obj(nmPath).CallWithContext(ctx, nmIface+".ActivateConnection", 0, conn, dev, dbus.ObjectPath("/")).Store(&active)
	return active, err
}

// wait follows an activation until the device is connected, fails, or the
// time runs out. The device leaves its failed state within a millisecond,
// so the reason comes from its StateChanged signals, not from reading the
// device afterwards.
func (n nm) wait(ctx context.Context, active, dev dbus.ObjectPath, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	signals := make(chan *dbus.Signal, 32)
	n.conn.Signal(signals)
	defer n.conn.RemoveSignal(signals)
	match := []dbus.MatchOption{dbus.WithMatchObjectPath(dev), dbus.WithMatchInterface(devIface), dbus.WithMatchMember("StateChanged")}
	if err := n.conn.AddMatchSignal(match...); err == nil {
		defer n.conn.RemoveMatchSignal(match...)
	}
	var reason uint32 // the last non-zero reason NetworkManager gave
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return &JoinError{Reason: joinReason(reason), Err: errors.New("no answer from the network in time")}
		case s := <-signals:
			state, why, ok := stateChange(s, dev)
			if !ok {
				continue
			}
			if why != 0 {
				reason = why
			}
			if state == stateFailed {
				return &JoinError{Reason: joinReason(reason)}
			}
			continue
		case <-tick.C:
		}
		var state, devState uint32
		if err := n.prop(active, activeIface+".State", &state); err != nil {
			// The active connection is gone: it failed.
			return &JoinError{Reason: joinReason(reason)}
		}
		_ = n.prop(dev, devIface+".State", &devState)
		switch {
		case state == acActivated && devState == stateActive:
			return nil
		case state == acDeactivated || devState == stateFailed:
			return &JoinError{Reason: joinReason(reason)}
		}
	}
}

// stateChange reads a Device.StateChanged signal: new state, old state and
// NMDeviceStateReason.
func stateChange(s *dbus.Signal, dev dbus.ObjectPath) (state, reason uint32, ok bool) {
	if s == nil || s.Path != dev || s.Name != devIface+".StateChanged" || len(s.Body) != 3 {
		return 0, 0, false
	}
	state, ok1 := s.Body[0].(uint32)
	reason, ok2 := s.Body[2].(uint32)
	return state, reason, ok1 && ok2
}
