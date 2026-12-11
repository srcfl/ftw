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
)

const (
	bluezName     = "org.bluez"
	ifaceManager  = "org.freedesktop.DBus.ObjectManager"
	ifaceProps    = "org.freedesktop.DBus.Properties"
	ifaceAdapter  = "org.bluez.Adapter1"
	ifaceGattMgr  = "org.bluez.GattManager1"
	ifaceAdvMgr   = "org.bluez.LEAdvertisingManager1"
	ifaceService  = "org.bluez.GattService1"
	ifaceChar     = "org.bluez.GattCharacteristic1"
	ifaceAdvert   = "org.bluez.LEAdvertisement1"
	errNotAllowed = "org.freedesktop.DBus.Error.AccessDenied"
	errNoService  = "org.freedesktop.DBus.Error.ServiceUnknown"
	errNoOwner    = "org.freedesktop.DBus.Error.NameHasNoOwner"

	// Where the box's objects live on its own connection.
	appPath     = dbus.ObjectPath("/energy/ftw/nearby")
	servicePath = appPath + "/service0"
	infoPath    = servicePath + "/info"
	pairPath    = servicePath + "/pair"
	resetPath   = servicePath + "/reset"
	advertPath  = appPath + "/advert"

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
func SystemRadio(log *slog.Logger) Radio { return BlueZ{Log: log} }

// BlueZ is the setup service's radio on Linux.
type BlueZ struct {
	Log *slog.Logger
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
	return serveBlueZ(ctx, conn, desk, log)
}

// serveBlueZ runs the service on conn until ctx ends (nil), BlueZ goes away
// or takes the advertisement off the air.
func serveBlueZ(ctx context.Context, conn *dbus.Conn, desk *Desk, log *slog.Logger) error {
	adapter, powered, err := findAdapter(ctx, conn)
	if err != nil {
		return err
	}
	if !powered {
		if err := call(ctx, conn, adapter, ifaceProps+".Set", ifaceAdapter, "Powered", dbus.MakeVariant(true)); err != nil {
			return fmt.Errorf("bluetooth is switched off and would not switch on (if rfkill blocks it: sudo rfkill unblock bluetooth): %w", plain(err))
		}
	}

	// BlueZ going away, by a restart or a crash, ends this run; the next
	// one registers afresh.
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

	log.Info("nearby: a phone beside this box can find it over Bluetooth", "name", name, "adapter", string(adapter))
	for {
		select {
		case <-ctx.Done():
			return nil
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

// call makes one bounded call on a BlueZ object.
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
			defer func() { <-a.slots }()
			ctx, done := context.WithTimeout(a.ctx, askPatience)
			defer done()
			reply, after := answer(ctx, request)
			for _, chunk := range Chunks(reply, size) {
				err := a.conn.Emit(path, ifaceProps+".PropertiesChanged", ifaceChar,
					map[string]dbus.Variant{"Value": dbus.MakeVariant(chunk)}, []string{})
				if err != nil {
					a.log.Warn("nearby: the reply did not reach BlueZ", "err", err)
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
