package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// nm talks to NetworkManager over the system D-Bus. Secrets go in D-Bus
// messages, never on a command line where other processes can read them.
type nm struct {
	conn *dbus.Conn
}

const (
	nmDest        = "org.freedesktop.NetworkManager"
	nmPath        = dbus.ObjectPath("/org/freedesktop/NetworkManager")
	nmIface       = "org.freedesktop.NetworkManager"
	devIface      = nmIface + ".Device"
	wifiIface     = devIface + ".Wireless"
	apIface       = nmIface + ".AccessPoint"
	activeIface   = nmIface + ".Connection.Active"
	ip4Iface      = nmIface + ".IP4Config"
	settingsPath  = dbus.ObjectPath("/org/freedesktop/NetworkManager/Settings")
	settingsIface = nmIface + ".Settings"
	connIface     = settingsIface + ".Connection"

	apProfile     = "ftw-setup" // the box's own network, never saved to disk
	homePrefix    = "ftw-wifi"  // home networks saved from the setup page
	devEthernet   = 1
	devWifi       = 2
	stateActive   = 100
	stateFailed   = 120
	acActivated   = 2
	acDeactivated = 4
)

type settings = map[string]map[string]dbus.Variant

func dialNM() (*nm, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	return &nm{conn: conn}, nil
}

func (n *nm) obj(path dbus.ObjectPath) dbus.BusObject { return n.conn.Object(nmDest, path) }

func (n *nm) prop(_ context.Context, path dbus.ObjectPath, name string, out any) error {
	v, err := n.obj(path).GetProperty(name)
	if err != nil {
		return err
	}
	return v.Store(out)
}

// EnableWifi turns the radio on in NetworkManager; it may start switched off.
func (n *nm) EnableWifi(ctx context.Context) error {
	return n.obj(nmPath).SetProperty(nmIface+".WirelessEnabled", dbus.MakeVariant(true))
}

type device struct {
	path   dbus.ObjectPath
	kind   uint32
	iface  string
	state  uint32
	active dbus.ObjectPath
	ip4    dbus.ObjectPath
	// NMConnectivityState for IPv4: 0 unknown, 1 none, 2 portal, 3 limited,
	// 4 full. Unknown until NetworkManager's first check.
	reach uint32
}

func (n *nm) devices(ctx context.Context) ([]device, error) {
	var paths []dbus.ObjectPath
	if err := n.obj(nmPath).CallWithContext(ctx, nmIface+".GetDevices", 0).Store(&paths); err != nil {
		return nil, err
	}
	var out []device
	for _, p := range paths {
		d := device{path: p}
		if n.prop(ctx, p, devIface+".DeviceType", &d.kind) != nil ||
			n.prop(ctx, p, devIface+".Interface", &d.iface) != nil ||
			n.prop(ctx, p, devIface+".State", &d.state) != nil {
			continue
		}
		if d.kind != devEthernet && d.kind != devWifi {
			continue
		}
		_ = n.prop(ctx, p, devIface+".ActiveConnection", &d.active)
		_ = n.prop(ctx, p, devIface+".Ip4Config", &d.ip4)
		_ = n.prop(ctx, p, devIface+".Ip4Connectivity", &d.reach)
		out = append(out, d)
	}
	return out, nil
}

func (n *nm) wifiDevice(ctx context.Context) (device, error) {
	devs, err := n.devices(ctx)
	if err != nil {
		return device{}, err
	}
	for _, d := range devs {
		if d.kind == devWifi {
			return d, nil
		}
	}
	return device{}, errors.New("no Wi-Fi device")
}

func (n *nm) address(ctx context.Context, ip4 dbus.ObjectPath) (netip.Addr, bool) {
	if ip4 == "" || ip4 == "/" {
		return netip.Addr{}, false
	}
	var data []map[string]dbus.Variant
	if n.prop(ctx, ip4, ip4Iface+".AddressData", &data) != nil {
		return netip.Addr{}, false
	}
	for _, a := range data {
		s, ok := a["address"].Value().(string)
		if !ok {
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil && !addr.IsLinkLocalUnicast() {
			return addr, true
		}
	}
	return netip.Addr{}, false
}

func (n *nm) activeID(ctx context.Context, active dbus.ObjectPath) string {
	if active == "" || active == "/" {
		return ""
	}
	var id string
	_ = n.prop(ctx, active, activeIface+".Id", &id)
	return id
}

func (n *nm) Snapshot(ctx context.Context) (Snapshot, error) {
	devs, err := n.devices(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	for _, d := range devs {
		id := n.activeID(ctx, d.active)
		addr, hasAddr := n.address(ctx, d.ip4)
		switch d.kind {
		case devEthernet:
			// Unavailable (20) means no carrier; anything above has a cable.
			if d.state > 20 {
				s.Cable = true
			}
			if d.state == stateActive && hasAddr {
				s.Uplinks = append(s.Uplinks, Uplink{Kind: "ethernet", Iface: d.iface, Addr: addr, Offline: offline(d.reach)})
			}
		case devWifi:
			if s.Radio != radioAbsent {
				continue // the box uses its first Wi-Fi device only
			}
			s.Radio = radioState(d.state, id == apProfile)
			if s.Radio == radioClient && hasAddr {
				s.Uplinks = append(s.Uplinks, Uplink{Kind: "wifi", Iface: d.iface, Addr: addr, Offline: offline(d.reach)})
			}
		}
	}
	saved, err := n.savedHomes(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	for _, h := range saved {
		s.Saved = append(s.Saved, h.ssid)
	}
	return s, nil
}

// offline is true once NetworkManager's check found no internet: none,
// a sign-in page in the way, or limited. Unknown counts as online, so a box
// whose checks are off or not yet done is never taken for offline.
func offline(reach uint32) bool { return reach >= 1 && reach <= 3 }

// radioState reads NetworkManager's NMDeviceState for the Wi-Fi device.
func radioState(state uint32, ours bool) RadioState {
	switch {
	case state <= 10: // unknown or unmanaged
		return radioAbsent
	case state == 20 || state == 30 || state == stateFailed: // unavailable, disconnected
		return radioIdle
	case ours:
		return radioAP
	case state == stateActive:
		return radioClient
	default: // preparing, configuring, getting an address, deactivating
		return radioJoining
	}
}

type savedHome struct {
	path dbus.ObjectPath
	id   string
	ssid string
}

// savedHomes lists saved Wi-Fi client profiles: those the setup page made
// and any made another way, such as by Raspberry Pi Imager.
func (n *nm) savedHomes(ctx context.Context) ([]savedHome, error) {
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
		if str(s, "connection", "type") != "802-11-wireless" || str(s, "802-11-wireless", "mode") == "ap" {
			continue
		}
		ssid, _ := s["802-11-wireless"]["ssid"].Value().([]byte)
		out = append(out, savedHome{path: p, id: str(s, "connection", "id"), ssid: string(ssid)})
	}
	// Ours first: the owner chose it on the setup page most recently.
	sort.SliceStable(out, func(i, j int) bool {
		return strings.HasPrefix(out[i].id, homePrefix) && !strings.HasPrefix(out[j].id, homePrefix)
	})
	return out, nil
}

func str(s settings, section, key string) string {
	v, _ := s[section][key].Value().(string)
	return v
}

// NM access point flags.
const (
	apPrivacy    = 0x1
	keyMgmtPSK   = 0x100
	keyMgmtSAE   = 0x400
	keyMgmt8021X = 0x200
)

func (n *nm) Scan(ctx context.Context) ([]Network, error) {
	d, err := n.wifiDevice(ctx)
	if err != nil {
		return nil, err
	}
	// The scan must be over before the box's network starts: the Raspberry
	// Pi's chip hangs when it is switched to an access point mid-scan (an
	// "escan timeout", then "bus is down" until the power goes; seen on a
	// Pi 4, 9 December 2026). NetworkManager also scans by itself whenever
	// the radio goes idle, and then refuses ours. So wait for LastScan to
	// move, asking again every two seconds, then give the chip a second.
	var before int64
	_ = n.prop(ctx, d.path, wifiIface+".LastScan", &before)
	deadline := time.Now().Add(15 * time.Second)
	var asked time.Time
	for time.Now().Before(deadline) {
		if time.Since(asked) >= 2*time.Second {
			asked = time.Now()
			_ = n.obj(d.path).CallWithContext(ctx, wifiIface+".RequestScan", 0, map[string]dbus.Variant{}).Err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		var last int64
		if n.prop(ctx, d.path, wifiIface+".LastScan", &last) == nil && last != before {
			break
		}
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
	}
	var aps []dbus.ObjectPath
	if err := n.obj(d.path).CallWithContext(ctx, wifiIface+".GetAllAccessPoints", 0).Store(&aps); err != nil {
		return nil, err
	}
	best := map[string]Network{}
	for _, p := range aps {
		var ssid []byte
		var strength uint8
		var flags, wpa, rsn uint32
		if n.prop(ctx, p, apIface+".Ssid", &ssid) != nil || len(ssid) == 0 {
			continue
		}
		_ = n.prop(ctx, p, apIface+".Strength", &strength)
		_ = n.prop(ctx, p, apIface+".Flags", &flags)
		_ = n.prop(ctx, p, apIface+".WpaFlags", &wpa)
		_ = n.prop(ctx, p, apIface+".RsnFlags", &rsn)
		if (wpa|rsn)&keyMgmt8021X != 0 && (wpa|rsn)&(keyMgmtPSK|keyMgmtSAE) == 0 {
			continue // enterprise networks need a certificate and an identity
		}
		if flags&apPrivacy != 0 && wpa == 0 && rsn == 0 {
			continue // WEP
		}
		net := Network{
			SSID:     string(ssid),
			Strength: strength,
			Secured:  wpa|rsn != 0,
			SAEOnly:  rsn&keyMgmtSAE != 0 && (wpa|rsn)&keyMgmtPSK == 0,
		}
		if old, ok := best[net.SSID]; !ok || net.Strength > old.Strength {
			best[net.SSID] = net
		}
	}
	out := make([]Network, 0, len(best))
	for _, v := range best {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Strength != out[j].Strength {
			return out[i].Strength > out[j].Strength
		}
		return out[i].SSID < out[j].SSID
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out, nil
}

func apSettings(iface, ssid, psk string, addr netip.Prefix) settings {
	return settings{
		"connection": {
			"id":             dbus.MakeVariant(apProfile),
			"type":           dbus.MakeVariant("802-11-wireless"),
			"autoconnect":    dbus.MakeVariant(false),
			"interface-name": dbus.MakeVariant(iface),
		},
		"802-11-wireless": {
			"ssid":      dbus.MakeVariant([]byte(ssid)),
			"mode":      dbus.MakeVariant("ap"),
			"band":      dbus.MakeVariant("bg"),
			"channel":   dbus.MakeVariant(uint32(6)),
			"powersave": dbus.MakeVariant(uint32(2)),
		},
		// WPA2 with CCMP only. The Raspberry Pi's Wi-Fi chip does not offer
		// management frame protection as an access point, and phones fail
		// to join when the network asks for it.
		"802-11-wireless-security": {
			"key-mgmt": dbus.MakeVariant("wpa-psk"),
			"psk":      dbus.MakeVariant(psk),
			"proto":    dbus.MakeVariant([]string{"rsn"}),
			"pairwise": dbus.MakeVariant([]string{"ccmp"}),
			"group":    dbus.MakeVariant([]string{"ccmp"}),
			"pmf":      dbus.MakeVariant(int32(1)),
		},
		"ipv4": {
			"method": dbus.MakeVariant("shared"),
			"address-data": dbus.MakeVariant([]map[string]dbus.Variant{{
				"address": dbus.MakeVariant(addr.Addr().String()),
				"prefix":  dbus.MakeVariant(uint32(addr.Bits())),
			}}),
		},
		"ipv6": {"method": dbus.MakeVariant("disabled")},
	}
}

func homeSettings(iface, ssid, psk string, saeOnly bool) settings {
	s := settings{
		"connection": {
			"id":                   dbus.MakeVariant(homePrefix + " " + ssid),
			"type":                 dbus.MakeVariant("802-11-wireless"),
			"autoconnect":          dbus.MakeVariant(true),
			"autoconnect-priority": dbus.MakeVariant(int32(10)),
			"interface-name":       dbus.MakeVariant(iface),
		},
		"802-11-wireless": {
			"ssid": dbus.MakeVariant([]byte(ssid)),
			"mode": dbus.MakeVariant("infrastructure"),
		},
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

func (n *nm) StartAP(ctx context.Context, ssid, psk string, addr netip.Prefix) error {
	d, err := n.wifiDevice(ctx)
	if err != nil {
		return err
	}
	_ = n.EnableWifi(ctx)
	if err := n.removeProfiles(ctx, func(id string) bool { return id == apProfile }); err != nil {
		return err
	}
	// Unsaved: the profile lives in memory only, so the label's password
	// never lands in NetworkManager's files.
	var conn dbus.ObjectPath
	if err := n.obj(settingsPath).CallWithContext(ctx, settingsIface+".AddConnectionUnsaved", 0,
		apSettings(d.iface, ssid, psk, addr)).Store(&conn); err != nil {
		return fmt.Errorf("add access point: %w", err)
	}
	active, err := n.activate(ctx, conn, d.path)
	if err != nil {
		return err
	}
	return n.wait(ctx, active, d.path, 30*time.Second)
}

func (n *nm) StopAP(ctx context.Context) error {
	var actives []dbus.ObjectPath
	if err := n.prop(ctx, nmPath, nmIface+".ActiveConnections", &actives); err != nil {
		return err
	}
	for _, a := range actives {
		if n.activeID(ctx, a) == apProfile {
			if err := n.obj(nmPath).CallWithContext(ctx, nmIface+".DeactivateConnection", 0, a).Err; err != nil {
				return err
			}
		}
	}
	return n.removeProfiles(ctx, func(id string) bool { return id == apProfile })
}

func (n *nm) removeProfiles(ctx context.Context, match func(id string) bool) error {
	var paths []dbus.ObjectPath
	if err := n.obj(settingsPath).CallWithContext(ctx, settingsIface+".ListConnections", 0).Store(&paths); err != nil {
		return err
	}
	for _, p := range paths {
		var s settings
		if err := n.obj(p).CallWithContext(ctx, connIface+".GetSettings", 0).Store(&s); err != nil {
			continue
		}
		if match(str(s, "connection", "id")) {
			if err := n.obj(p).CallWithContext(ctx, connIface+".Delete", 0).Err; err != nil {
				return err
			}
		}
	}
	return nil
}

func (n *nm) activate(ctx context.Context, conn, dev dbus.ObjectPath) (dbus.ObjectPath, error) {
	var active dbus.ObjectPath
	err := n.obj(nmPath).CallWithContext(ctx, nmIface+".ActivateConnection", 0, conn, dev, dbus.ObjectPath("/")).Store(&active)
	return active, err
}

// wait follows an activation until the device is connected, fails, or
// the time runs out. The device leaves its failed state within a
// millisecond, so the reason comes from its StateChanged signals, not
// from reading the device afterwards.
func (n *nm) wait(ctx context.Context, active, dev dbus.ObjectPath, limit time.Duration) error {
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
			return &JoinError{Reason: reasonOther}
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
		if err := n.prop(ctx, active, activeIface+".State", &state); err != nil {
			// The active connection is gone: it failed.
			return &JoinError{Reason: joinReason(reason)}
		}
		_ = n.prop(ctx, dev, devIface+".State", &devState)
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

func joinReason(r uint32) string {
	switch r {
	case 7, 8, 9, 10, 11: // no secrets; supplicant disconnect, config, failed, timeout
		return reasonPassword
	case 53: // SSID not found
		return reasonNotFound
	case 5, 6: // IP config unavailable or expired
		return reasonAddress
	default:
		return reasonOther
	}
}

func (n *nm) Join(ctx context.Context, ssid, psk string, saeOnly bool) error {
	d, err := n.wifiDevice(ctx)
	if err != nil {
		return err
	}
	homes, err := n.savedHomes(ctx)
	if err != nil {
		return err
	}
	var conn dbus.ObjectPath
	if err := n.obj(settingsPath).CallWithContext(ctx, settingsIface+".AddConnection", 0,
		homeSettings(d.iface, ssid, psk, saeOnly)).Store(&conn); err != nil {
		return fmt.Errorf("save network: %w", err)
	}
	active, err := n.activate(ctx, conn, d.path)
	if err == nil {
		err = n.wait(ctx, active, d.path, 45*time.Second)
	}
	if err != nil {
		// A refused network must not keep retrying with a wrong password.
		_ = n.obj(conn).CallWithContext(context.WithoutCancel(ctx), connIface+".Delete", 0).Err
		return err
	}
	// The new profile replaces any we saved before for the same network.
	for _, h := range homes {
		if h.ssid == ssid && strings.HasPrefix(h.id, homePrefix) && h.path != conn {
			_ = n.obj(h.path).CallWithContext(ctx, connIface+".Delete", 0).Err
		}
	}
	return nil
}

func (n *nm) ActivateSaved(ctx context.Context) error {
	d, err := n.wifiDevice(ctx)
	if err != nil {
		return err
	}
	homes, err := n.savedHomes(ctx)
	if err != nil || len(homes) == 0 {
		return err
	}
	_, err = n.activate(ctx, homes[0].path, d.path)
	return err
}
