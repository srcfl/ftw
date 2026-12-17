//go:build linux

package nearby

// The setup service over BlueZ, Linux's Bluetooth, which is spoken to over
// D-Bus and nothing else. The box registers one advertisement and one GATT
// application with three characteristics:
//
//	info   read            what the box says of itself (Info)
//	pair   write, notify   the ask for a pairing link in, the reply out
//	reset  write, notify   an owner's asks for a factory reset, and replies
//
// None asks for a bonded or encrypted link: a pairing link is sealed to the
// asker's own key, a reset needs an owner's proof, and a phone must not meet
// a system pairing prompt before the app has said anything.
//
// The service account needs BlueZ's D-Bus policy to let it in, which on
// Debian and Raspberry Pi OS means the bluetooth group. Without it Serve
// says so and the box carries on without Bluetooth.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"io/fs"
	"os"
)

const (
	bluezName     = "org.bluez"
	ifaceManager  = "org.freedesktop.DBus.ObjectManager"
	ifaceProps    = "org.freedesktop.DBus.Properties"
	ifaceAdapter  = "org.bluez.Adapter1"
	ifaceDevice   = "org.bluez.Device1"
	ifaceGattMgr  = "org.bluez.GattManager1"
	ifaceAdvMgr   = "org.bluez.LEAdvertisingManager1"
	ifaceService  = "org.bluez.GattService1"
	ifaceChar     = "org.bluez.GattCharacteristic1"
	ifaceAdvert   = "org.bluez.LEAdvertisement1"
	ifaceAgentMgr = "org.bluez.AgentManager1"
	ifaceAgent    = "org.bluez.Agent1"
	errNotAllowed = "org.freedesktop.DBus.Error.AccessDenied"
	errNoService  = "org.freedesktop.DBus.Error.ServiceUnknown"
	errNoOwner    = "org.freedesktop.DBus.Error.NameHasNoOwner"

	// Where the box's objects live on its own connection.
	appPath     = dbus.ObjectPath("/energy/ftw/nearby")
	servicePath = appPath + "/service0"
	infoPath    = servicePath + "/info"
	pairPath    = servicePath + "/pair"
	resetPath   = servicePath + "/reset"
	wifiPath    = servicePath + "/wifi"
	advertPath  = appPath + "/advert"
	agentPath   = appPath + "/agent"
	bluezRoot   = dbus.ObjectPath("/org/bluez")

	// callPatience bounds one call to BlueZ.
	callPatience = 10 * time.Second
	// askPatience bounds one ask, from the write to the last piece of the
	// reply. The phone gives up after fifteen seconds.
	askPatience = 12 * time.Second
	// A notification carries the link's MTU less three bytes; twenty is
	// what the oldest link carries. More than maxChunk gains nothing for a
	// reply of a few hundred bytes.
	oldestChunk = 20
	maxChunk    = 244
	// chunkGap spaces the pieces so BlueZ queues them one at a time.
	chunkGap = 5 * time.Millisecond
	// asksAtOnce bounds the asks in flight; the desk answers one and tells
	// the others it is busy.
	asksAtOnce = 4
	// lastWords is how long the last piece of a reply gets to leave before
	// a reset ends the run.
	lastWords = 500 * time.Millisecond
	// noStart keeps the bus from starting BlueZ for a call. A Bluetooth
	// service that is not running is the operating system's to start; asked
	// to, the bus waits 25 seconds for a service that may never come.
	noStart = dbus.FlagNoAutoStart
)

// SystemRadio is this computer's Bluetooth: BlueZ on the system bus.
// ownsBluetooth says the computer's Bluetooth is the box's alone
// (BlueZ.OwnsBluetooth), and cleared is BlueZ.Cleared.
func SystemRadio(log *slog.Logger, ownsBluetooth bool, cleared string) Radio {
	return BlueZ{Log: log, OwnsBluetooth: ownsBluetooth, Cleared: cleared}
}

// BlueZ is the setup service's radio on Linux.
type BlueZ struct {
	Log *slog.Logger
	// OwnsBluetooth says nothing else on this computer pairs over
	// Bluetooth, as on a box whose operating system only runs the box. A
	// new box then forgets every bond BlueZ holds, once, when it first
	// goes on the air (Cleared). A phone that paired with the box in its
	// earlier life pairs anew, and BlueZ refuses that while it keeps the
	// old bond, unless its JustWorksRepairing says otherwise; an operating
	// system whose files cannot be changed, such as balenaOS, leaves that
	// at never. On a computer its owner also uses, a keyboard's bond is
	// not the box's to forget: there the installer sets JustWorksRepairing.
	OwnsBluetooth bool
	// Cleared is a file in the box's own data that is there once the box
	// has forgotten the computer's earlier bonds. The box is new until it
	// has an owner, and a phone bonds with it before that: a box that
	// starts again in the middle of its first setup, as when its operating
	// system restarts it, must keep that phone's bond, or the phone is
	// told the box removed its pairing and cannot go on. A factory reset
	// wipes the data and the mark with it, so the box forgets again in its
	// next life. Empty, the box forgets nothing.
	Cleared string
	// connect opens the bus BlueZ is on: the system bus, or a test's own.
	connect func() (*dbus.Conn, error)
}

// Serve advertises the setup service and answers until ctx ends.
func (b BlueZ) Serve(ctx context.Context, desk *Desk) error {
	connect := b.connect
	if connect == nil {
		connect = func() (*dbus.Conn, error) { return dbus.ConnectSystemBus() }
	}
	conn, err := connect()
	if err != nil {
		return fmt.Errorf("no system bus to reach Bluetooth on: %w", err)
	}
	defer conn.Close()
	log := b.Log
	if log == nil {
		log = slog.Default()
	}
	return serveBlueZ(ctx, conn, desk, log, b.OwnsBluetooth, b.Cleared)
}

// serveBlueZ runs the service on conn until ctx ends (nil), BlueZ goes away
// or takes the advertisement off the air.
func serveBlueZ(ctx context.Context, conn *dbus.Conn, desk *Desk, log *slog.Logger, ownsBluetooth bool, cleared string) error {
	adapter, powered, err := findAdapter(ctx, conn)
	if err != nil {
		return err
	}
	if !powered {
		if err := call(ctx, conn, adapter, ifaceProps+".Set", ifaceAdapter, "Powered", dbus.MakeVariant(true)); err != nil {
			return fmt.Errorf("bluetooth is switched off and would not switch on (if rfkill blocks it: sudo rfkill unblock bluetooth): %w", plain(err))
		}
	} else if ownsBluetooth {
		// On balenaOS an adapter switched on at boot can come up without
		// pairing: a phone's pairing request then goes unanswered and the
		// phone gives up after half a minute, while everything else works
		// (seen on a Raspberry Pi 4 with balenaOS 9.1.0 on 15 December
		// 2026; balena's forum knows it by the kernel's "security requested
		// but not available"). Switching the adapter off and on brings
		// pairing back. Nothing else uses this computer's Bluetooth, and
		// nothing of the box's is registered yet, so nobody is cut off.
		if err := repower(ctx, conn, adapter); err != nil {
			log.Warn("nearby: the adapter would not switch off and on; a phone may fail to pair with this box", "err", plain(err))
		}
	}

	// BlueZ going away, by a restart or a crash, ends this run; the next
	// one registers afresh.
	// A phone pairs before it gives the box a network: AccessorySetupKit
	// bonds, and the network goes over the encrypted link that makes. The
	// box has no screen and no keys, so it pairs as Just Works.
	if err := pairable(ctx, conn, adapter, true); err != nil {
		log.Warn("nearby: the adapter would not take pairing; a phone cannot give this box a network", "err", plain(err))
	}
	defer func() { _ = pairable(context.Background(), conn, adapter, false) }()
	if ownsBluetooth && cleared != "" && desk.box.New() {
		if _, err := os.Stat(cleared); errors.Is(err, fs.ErrNotExist) {
			if gone := forgetBonds(ctx, conn, adapter); gone > 0 {
				log.Info("nearby: a new box forgot the phones this computer was paired with", "bonds", gone)
			}
			// Without the mark the box would forget again at its next
			// start, and with that the phone that is setting it up.
			if err := os.WriteFile(cleared, []byte("This box forgot the computer's earlier Bluetooth bonds when it first started as new.\n"), 0o600); err != nil {
				log.Warn("nearby: could not note that the old Bluetooth bonds are forgotten; a restart during first setup will forget the phone", "err", err)
			}
		}
	}
	if err := justWorks(ctx, conn, log); err != nil {
		log.Warn("nearby: no pairing agent; a phone cannot give this box a network", "err", plain(err))
	} else {
		defer leave(conn, bluezRoot, ifaceAgentMgr+".UnregisterAgent", agentPath)
	}

	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	if err := conn.AddMatchSignalContext(ctx,
		dbus.WithMatchInterface("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, bluezName)); err != nil {
		return fmt.Errorf("could not watch BlueZ: %w", plain(err))
	}

	app := &gattApp{conn: conn, desk: desk, log: log, ctx: ctx, slots: make(chan struct{}, asksAtOnce),
		released: make(chan struct{}, 1)}
	if err := app.export(); err != nil {
		return fmt.Errorf("could not offer the setup service: %w", err)
	}
	defer app.wait()

	name := Name(desk.box)
	if err := call(ctx, conn, adapter, ifaceGattMgr+".RegisterApplication", appPath, map[string]dbus.Variant{}); err != nil {
		return fmt.Errorf("registering the setup service with BlueZ: %w", plain(err))
	}
	defer leave(conn, adapter, ifaceGattMgr+".UnregisterApplication", appPath)
	if err := app.advertise(ctx, adapter, name); err != nil {
		return fmt.Errorf("registering the advertisement with BlueZ: %w", plain(err))
	}
	defer leave(conn, adapter, ifaceAdvMgr+".UnregisterAdvertisement", advertPath)

	stays := "for as long as the box runs"
	var look <-chan time.Time
	if desk.Sleeps() {
		// The time with nobody there counts from now, the first time.
		desk.OnAir()
		stays = "while a phone is there, and " + desk.awake.String() + " after"
		tick := time.NewTicker(asleepLook)
		defer tick.Stop()
		look = tick.C
	}
	log.Info("nearby: a phone beside this box can find it over Bluetooth", "name", name, "adapter", string(adapter), "on_the_air", stays)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-look:
			if !desk.Asleep() {
				continue
			}
			// A phone connected to the box is there, whatever it last
			// asked: its owner may be typing a network's password.
			if phoneConnected(ctx, conn, adapter) {
				desk.Seen()
				continue
			}
			return ErrAsleep
		case <-conn.Context().Done():
			return errors.New("the bus to Bluetooth closed")
		case <-app.released:
			return errors.New("the advertisement was taken off the air by BlueZ")
		case sig := <-signals:
			if sig != nil && sig.Name == "org.freedesktop.DBus.NameOwnerChanged" && len(sig.Body) == 3 {
				if who, _ := sig.Body[0].(string); who == bluezName {
					if now, _ := sig.Body[2].(string); now == "" {
						return errors.New("the bluetooth service (BlueZ) stopped")
					}
				}
			}
		}
	}
}

// forgetBonds removes every device BlueZ is paired with on the adapter, and
// says how many went. One that will not go is left: the phone it belongs to
// then fails to pair, as it would have.
func forgetBonds(ctx context.Context, conn *dbus.Conn, adapter dbus.ObjectPath) int {
	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	callCtx, done := context.WithTimeout(ctx, callPatience)
	defer done()
	if err := conn.Object(bluezName, "/").CallWithContext(callCtx, ifaceManager+".GetManagedObjects", noStart).Store(&objects); err != nil {
		return 0
	}
	gone := 0
	for path, ifaces := range objects {
		device, ok := ifaces[ifaceDevice]
		if !ok {
			continue
		}
		if on, _ := device["Adapter"].Value().(dbus.ObjectPath); on != adapter {
			continue
		}
		if paired, _ := device["Paired"].Value().(bool); !paired {
			continue
		}
		if err := call(ctx, conn, adapter, ifaceAdapter+".RemoveDevice", path); err == nil {
			gone++
		}
	}
	return gone
}

// asleepLook is how often a service that sleeps looks whether anyone is
// there. A test shortens it.
var asleepLook = 5 * time.Second

// phoneConnected reports that some device is connected to the adapter over
// Bluetooth now. BlueZ that does not answer counts as nobody there: the
// service would end with it anyway.
func phoneConnected(ctx context.Context, conn *dbus.Conn, adapter dbus.ObjectPath) bool {
	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	callCtx, done := context.WithTimeout(ctx, callPatience)
	defer done()
	if err := conn.Object(bluezName, "/").CallWithContext(callCtx, ifaceManager+".GetManagedObjects", noStart).Store(&objects); err != nil {
		return false
	}
	for _, ifaces := range objects {
		device, ok := ifaces[ifaceDevice]
		if !ok {
			continue
		}
		if on, _ := device["Adapter"].Value().(dbus.ObjectPath); on != adapter {
			continue
		}
		if connected, _ := device["Connected"].Value().(bool); connected {
			return true
		}
	}
	return false
}

// findAdapter is the first Bluetooth adapter that can advertise and serve
// GATT, and whether it is switched on.
func findAdapter(ctx context.Context, conn *dbus.Conn) (dbus.ObjectPath, bool, error) {
	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	callCtx, done := context.WithTimeout(ctx, callPatience)
	defer done()
	err := conn.Object(bluezName, "/").CallWithContext(callCtx, ifaceManager+".GetManagedObjects", noStart).Store(&objects)
	if err != nil {
		return "", false, fmt.Errorf("could not ask BlueZ for its adapters: %w", plain(err))
	}
	var paths []string
	for path, ifaces := range objects {
		_, gatt := ifaces[ifaceGattMgr]
		_, adv := ifaces[ifaceAdvMgr]
		if gatt && adv {
			paths = append(paths, string(path))
		}
	}
	if len(paths) == 0 {
		return "", false, errors.New("this computer has no Bluetooth adapter that can advertise")
	}
	sort.Strings(paths)
	path := dbus.ObjectPath(paths[0])
	powered, _ := objects[path][ifaceAdapter]["Powered"].Value().(bool)
	return path, powered, nil
}

// repower switches the adapter off and on again, and waits for each.
func repower(ctx context.Context, conn *dbus.Conn, adapter dbus.ObjectPath) error {
	for _, on := range []bool{false, true} {
		if err := call(ctx, conn, adapter, ifaceProps+".Set", ifaceAdapter, "Powered", dbus.MakeVariant(on)); err != nil {
			return err
		}
		deadline := time.Now().Add(repowerPatience)
		for {
			var now dbus.Variant
			callCtx, done := context.WithTimeout(ctx, callPatience)
			err := conn.Object(bluezName, adapter).CallWithContext(callCtx, ifaceProps+".Get", noStart, ifaceAdapter, "Powered").Store(&now)
			done()
			if is, _ := now.Value().(bool); err == nil && is == on {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the adapter did not switch %s in %s", map[bool]string{false: "off", true: "on"}[on], repowerPatience)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return nil
}

// repowerPatience is how long the adapter gets to switch off, and on.
const repowerPatience = 5 * time.Second

// call makes one bounded call on a BlueZ object.
// pairable lets phones pair with the adapter, for as long as on, or stops
// it. BlueZ otherwise refuses a phone that asks to bond.
func pairable(ctx context.Context, conn *dbus.Conn, adapter dbus.ObjectPath, on bool) error {
	if on {
		if err := call(ctx, conn, adapter, ifaceProps+".Set", ifaceAdapter, "PairableTimeout", dbus.MakeVariant(uint32(0))); err != nil {
			return err
		}
	}
	return call(ctx, conn, adapter, ifaceProps+".Set", ifaceAdapter, "Pairable", dbus.MakeVariant(on))
}

// justWorks registers the box as BlueZ's pairing agent: no display, no
// keyboard, so pairing is Just Works over LE Secure Connections. It says
// yes to every pairing; what a paired phone may do is the desk's to decide.
func justWorks(ctx context.Context, conn *dbus.Conn, log *slog.Logger) error {
	yes := func(what string) func(dbus.ObjectPath) *dbus.Error {
		return func(device dbus.ObjectPath) *dbus.Error {
			log.Info("nearby: a phone pairs with the box", "step", what)
			return nil
		}
	}
	no := dbus.NewError("org.bluez.Error.Rejected", nil)
	agent := map[string]any{
		"Release":              func() *dbus.Error { return nil },
		"RequestPinCode":       func(dbus.ObjectPath) (string, *dbus.Error) { return "", no },
		"DisplayPinCode":       func(dbus.ObjectPath, string) *dbus.Error { return nil },
		"RequestPasskey":       func(dbus.ObjectPath) (uint32, *dbus.Error) { return 0, no },
		"DisplayPasskey":       func(dbus.ObjectPath, uint32, uint16) *dbus.Error { return nil },
		"RequestConfirmation":  func(device dbus.ObjectPath, _ uint32) *dbus.Error { return yes("confirm")(device) },
		"RequestAuthorization": yes("authorize"),
		"AuthorizeService":     func(dbus.ObjectPath, string) *dbus.Error { return nil },
		"Cancel":               func() *dbus.Error { return nil },
	}
	if err := conn.ExportMethodTable(agent, agentPath, ifaceAgent); err != nil {
		return err
	}
	if err := call(ctx, conn, bluezRoot, ifaceAgentMgr+".RegisterAgent", agentPath, "NoInputNoOutput"); err != nil {
		return err
	}
	// Another default agent, as on a desktop, keeps its place: the box's
	// still answers for the phones that pair with the box.
	if err := call(ctx, conn, bluezRoot, ifaceAgentMgr+".RequestDefaultAgent", agentPath); err != nil {
		log.Info("nearby: another pairing agent is the default", "err", plain(err))
	}
	return nil
}

func call(ctx context.Context, conn *dbus.Conn, path dbus.ObjectPath, method string, args ...any) error {
	ctx, done := context.WithTimeout(ctx, callPatience)
	defer done()
	return conn.Object(bluezName, path).CallWithContext(ctx, method, noStart, args...).Err
}

// leave undoes a registration on the way out, when ctx has already ended.
// A BlueZ that is gone has forgotten it anyway.
func leave(conn *dbus.Conn, path dbus.ObjectPath, method string, what dbus.ObjectPath) {
	ctx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	_ = conn.Object(bluezName, path).CallWithContext(ctx, method, noStart, what).Err
}

// plain says a bus error in words an owner or an installer can act on.
func plain(err error) error {
	var dErr dbus.Error
	if !errors.As(err, &dErr) {
		return err
	}
	switch dErr.Name {
	case errNotAllowed:
		return errors.New("this account may not use Bluetooth; add it to the bluetooth group and restart FTW")
	case errNoService, errNoOwner:
		return errors.New("the bluetooth service (BlueZ) is not running")
	}
	return err
}

// gattApp is the box's side of the GATT application: the objects BlueZ reads
// and calls.
type gattApp struct {
	conn *dbus.Conn
	desk *Desk
	log  *slog.Logger
	// ctx is the run's: an ask ends with it.
	ctx context.Context
	// slots bounds the asks in flight, and asks counts them for wait.
	slots chan struct{}
	asks  sync.WaitGroup
	// released hears BlueZ take the advertisement away.
	released chan struct{}
}

func (a *gattApp) wait() { a.asks.Wait() }

// objects is what BlueZ reads of the application: one primary service and
// its two characteristics.
func (a *gattApp) objects() map[dbus.ObjectPath]map[string]map[string]dbus.Variant {
	return map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		servicePath: {ifaceService: {
			"UUID":    dbus.MakeVariant(ServiceUUID),
			"Primary": dbus.MakeVariant(true),
		}},
		infoPath: {ifaceChar: {
			"UUID":    dbus.MakeVariant(InfoUUID),
			"Service": dbus.MakeVariant(servicePath),
			"Flags":   dbus.MakeVariant([]string{"read"}),
		}},
		pairPath: {ifaceChar: {
			"UUID":    dbus.MakeVariant(PairUUID),
			"Service": dbus.MakeVariant(servicePath),
			"Flags":   dbus.MakeVariant([]string{"write", "notify"}),
		}},
		resetPath: {ifaceChar: {
			"UUID":    dbus.MakeVariant(ResetUUID),
			"Service": dbus.MakeVariant(servicePath),
			"Flags":   dbus.MakeVariant([]string{"write", "notify"}),
		}},
		// A network goes over an encrypted link only: BlueZ refuses a
		// write on a link that is not, and the phone pairs.
		wifiPath: {ifaceChar: {
			"UUID":    dbus.MakeVariant(WifiUUID),
			"Service": dbus.MakeVariant(servicePath),
			"Flags":   dbus.MakeVariant([]string{"encrypt-write"}),
		}},
	}
}

func (a *gattApp) export() error {
	manager := map[string]any{"GetManagedObjects": func() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, *dbus.Error) {
		return a.objects(), nil
	}}
	if err := a.conn.ExportMethodTable(manager, appPath, ifaceManager); err != nil {
		return err
	}
	for path, ifaces := range a.objects() {
		props := prop.Map{}
		for iface, values := range ifaces {
			props[iface] = map[string]*prop.Prop{}
			for name, value := range values {
				props[iface][name] = &prop.Prop{Value: value.Value(), Emit: prop.EmitFalse}
			}
		}
		if _, err := prop.Export(a.conn, path, props); err != nil {
			return err
		}
	}
	info := map[string]any{"ReadValue": a.readInfo}
	if err := a.conn.ExportMethodTable(info, infoPath, ifaceChar); err != nil {
		return err
	}
	asked := map[dbus.ObjectPath]func(context.Context, []byte) ([]byte, func()){
		pairPath: func(ctx context.Context, request []byte) ([]byte, func()) {
			return a.desk.Ask(ctx, request), nil
		},
		resetPath: a.desk.Control,
	}
	for path, answer := range asked {
		methods := map[string]any{
			"WriteValue":  a.write(path, answer),
			"StartNotify": func() *dbus.Error { return nil },
			"StopNotify":  func() *dbus.Error { return nil },
		}
		if err := a.conn.ExportMethodTable(methods, path, ifaceChar); err != nil {
			return err
		}
	}
	wifi := map[string]any{"WriteValue": a.writeWifi}
	if err := a.conn.ExportMethodTable(wifi, wifiPath, ifaceChar); err != nil {
		return err
	}
	advert := map[string]any{"Release": func() *dbus.Error {
		select {
		case a.released <- struct{}{}:
		default:
		}
		return nil
	}}
	return a.conn.ExportMethodTable(advert, advertPath, ifaceAdvert)
}

// advertise puts the service on the air under the box's name. The interval
// is a wish: BlueZ reads it only in its experimental mode, and otherwise
// keeps its own.
func (a *gattApp) advertise(ctx context.Context, adapter dbus.ObjectPath, name string) error {
	still := func(v any) *prop.Prop { return &prop.Prop{Value: v, Emit: prop.EmitFalse} }
	props := prop.Map{ifaceAdvert: {
		"Type":         still("peripheral"),
		"ServiceUUIDs": still([]string{ServiceUUID}),
		"LocalName":    still(name),
		"Discoverable": still(true),
		"MinInterval":  still(uint32(100)),
		"MaxInterval":  still(uint32(150)),
	}}
	if _, err := prop.Export(a.conn, advertPath, props); err != nil {
		return err
	}
	return call(ctx, a.conn, adapter, ifaceAdvMgr+".RegisterAdvertisement", advertPath, map[string]dbus.Variant{})
}

// offset is where a long read or write continues from.
func offset(options map[string]dbus.Variant) int {
	if v, ok := options["offset"].Value().(uint16); ok {
		return int(v)
	}
	return 0
}

func (a *gattApp) readInfo(options map[string]dbus.Variant) ([]byte, *dbus.Error) {
	info := a.desk.Info()
	from := offset(options)
	if from > len(info) {
		return nil, dbus.NewError("org.bluez.Error.InvalidOffset", nil)
	}
	return info[from:], nil
}

// write is the WriteValue of a characteristic that takes asks. It answers at
// once that it has the ask; the reply follows as notifications on the same
// characteristic, since making a link may wait for FTW Cloud longer than a
// write may take. after, when the answer has one, runs once the reply has
// had lastWords to leave.
// writeWifi takes a network for the box to join. The write is answered at
// once: the join goes on after it, and the info says how it went.
func (a *gattApp) writeWifi(value []byte, options map[string]dbus.Variant) *dbus.Error {
	if offset(options) != 0 {
		return dbus.NewError("org.bluez.Error.InvalidOffset", nil)
	}
	switch err := a.desk.Wifi(a.ctx, append([]byte(nil), value...)); {
	case err == nil:
		return nil
	case errors.Is(err, ErrOwned):
		return dbus.NewError("org.bluez.Error.NotAuthorized", []any{"the box has an owner"})
	case errors.Is(err, ErrBusy):
		return dbus.NewError("org.bluez.Error.InProgress", []any{"the box is joining a network"})
	default:
		return dbus.NewError("org.bluez.Error.InvalidValueLength", []any{"not a network this box understands"})
	}
}

func (a *gattApp) write(path dbus.ObjectPath, answer func(context.Context, []byte) ([]byte, func())) func([]byte, map[string]dbus.Variant) *dbus.Error {
	return func(value []byte, options map[string]dbus.Variant) *dbus.Error {
		if offset(options) != 0 {
			return dbus.NewError("org.bluez.Error.InvalidOffset", nil)
		}
		select {
		case a.slots <- struct{}{}:
		default:
			return dbus.NewError("org.bluez.Error.InProgress", nil)
		}
		size := oldestChunk
		if mtu, ok := options["mtu"].Value().(uint16); ok && int(mtu)-3 > size {
			size = min(int(mtu)-3, maxChunk)
		}
		request := append([]byte(nil), value...)
		a.asks.Add(1)
		go func() {
			defer a.asks.Done()
			free := false
			release := func() {
				if !free {
					free = true
					<-a.slots
				}
			}
			defer release()
			ctx, done := context.WithTimeout(a.ctx, askPatience)
			defer done()
			reply, after := answer(ctx, request)
			chunks := Chunks(reply, size)
			for i, chunk := range chunks {
				last := i == len(chunks)-1
				// A phone may ask again the moment it has the whole reply:
				// the box is free for it before the last piece leaves, not
				// a pause after. A reset keeps the box until it is done.
				if last && after == nil {
					release()
				}
				err := a.conn.Emit(path, ifaceProps+".PropertiesChanged", ifaceChar,
					map[string]dbus.Variant{"Value": dbus.MakeVariant(chunk)}, []string{})
				if err != nil {
					a.log.Warn("nearby: the reply did not reach BlueZ", "err", err)
					break
				}
				if last {
					break
				}
				// The run's own end stops the pieces, not the ask's patience:
				// a reply that took long to make still crosses whole.
				if !sleep(a.ctx, chunkGap) {
					break
				}
			}
			if after != nil {
				sleep(a.ctx, lastWords)
				after()
			}
		}()
		return nil
	}
}
