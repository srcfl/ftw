//go:build linux

package nearby

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// These tests stand in for bluetoothd on a bus of their own: they take the
// name org.bluez, accept the box's registrations as BlueZ does, and then
// read, subscribe and write as BlueZ would for a phone. What they cannot
// show is a radio: that needs a real adapter and a real phone.

// privateBus starts a bus for one test, or skips where there is no
// dbus-daemon.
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

func dial(t *testing.T, addr string) *dbus.Conn {
	t.Helper()
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

type registration struct {
	kind   string
	sender string
	path   dbus.ObjectPath
}

// fakeBlueZ is bluetoothd as far as the box's registrations go.
type fakeBlueZ struct {
	conn *dbus.Conn

	mu           sync.Mutex
	adapter      bool
	powered      bool
	pairable     bool
	agent        registration
	defaultAgent bool
	refuse       *dbus.Error
	// phone is a phone connected to the adapter now.
	phone bool
	// bonds are the devices BlueZ is paired with; removed are the ones the
	// box asked it to forget.
	bonds   []dbus.ObjectPath
	removed []dbus.ObjectPath
	// switched is each time the adapter was switched off (false) or on.
	switched     []bool
	registered   chan registration
	unregistered chan registration
}

func newFakeBlueZ(t *testing.T, addr string) *fakeBlueZ {
	t.Helper()
	f := &fakeBlueZ{conn: dial(t, addr), adapter: true,
		registered: make(chan registration, 8), unregistered: make(chan registration, 8)}
	const hci = dbus.ObjectPath("/org/bluez/hci0")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.conn.ExportMethodTable(map[string]any{
		"GetManagedObjects": func() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, *dbus.Error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if !f.adapter {
				return map[dbus.ObjectPath]map[string]map[string]dbus.Variant{}, nil
			}
			objects := map[dbus.ObjectPath]map[string]map[string]dbus.Variant{hci: {
				ifaceAdapter: {"Powered": dbus.MakeVariant(f.powered)},
				ifaceGattMgr: {},
				ifaceAdvMgr:  {},
			}}
			// A phone BlueZ has met stays in its list; only one that is
			// connected is there. One on another adapter is not this box's.
			objects[hci+"/dev_AA_BB_CC_DD_EE_01"] = map[string]map[string]dbus.Variant{ifaceDevice: {
				"Adapter": dbus.MakeVariant(hci), "Connected": dbus.MakeVariant(f.phone)}}
			objects["/org/bluez/hci9/dev_AA_BB_CC_DD_EE_02"] = map[string]map[string]dbus.Variant{ifaceDevice: {
				"Adapter": dbus.MakeVariant(dbus.ObjectPath("/org/bluez/hci9")), "Connected": dbus.MakeVariant(true),
				"Paired": dbus.MakeVariant(true)}}
			for _, bond := range f.bonds {
				objects[bond] = map[string]map[string]dbus.Variant{ifaceDevice: {
					"Adapter": dbus.MakeVariant(hci), "Connected": dbus.MakeVariant(false), "Paired": dbus.MakeVariant(true)}}
			}
			return objects, nil
		},
	}, "/", ifaceManager))
	must(f.conn.ExportMethodTable(map[string]any{
		"Set": func(iface, name string, value dbus.Variant) *dbus.Error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if iface == ifaceAdapter && name == "Powered" {
				f.powered, _ = value.Value().(bool)
				f.switched = append(f.switched, f.powered)
			}
			if iface == ifaceAdapter && name == "Pairable" {
				f.pairable, _ = value.Value().(bool)
			}
			return nil
		},
		"Get": func(iface, name string) (dbus.Variant, *dbus.Error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if iface == ifaceAdapter && name == "Powered" {
				return dbus.MakeVariant(f.powered), nil
			}
			return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", nil)
		},
	}, hci, ifaceProps))
	register := func(kind string) any {
		return func(path dbus.ObjectPath, _ map[string]dbus.Variant, sender dbus.Sender) *dbus.Error {
			f.mu.Lock()
			refuse := f.refuse
			f.mu.Unlock()
			if refuse != nil {
				return refuse
			}
			f.registered <- registration{kind, string(sender), path}
			return nil
		}
	}
	unregister := func(kind string) any {
		return func(path dbus.ObjectPath, sender dbus.Sender) *dbus.Error {
			f.unregistered <- registration{kind, string(sender), path}
			return nil
		}
	}
	must(f.conn.ExportMethodTable(map[string]any{
		"RegisterApplication": register("app"), "UnregisterApplication": unregister("app"),
	}, hci, ifaceGattMgr))
	must(f.conn.ExportMethodTable(map[string]any{
		"RemoveDevice": func(path dbus.ObjectPath) *dbus.Error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.removed = append(f.removed, path)
			kept := f.bonds[:0]
			for _, bond := range f.bonds {
				if bond != path {
					kept = append(kept, bond)
				}
			}
			f.bonds = kept
			return nil
		},
	}, hci, ifaceAdapter))
	must(f.conn.ExportMethodTable(map[string]any{
		"RegisterAgent": func(path dbus.ObjectPath, capability string, sender dbus.Sender) *dbus.Error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.agent = registration{capability, string(sender), path}
			return nil
		},
		"RequestDefaultAgent": func(path dbus.ObjectPath) *dbus.Error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.defaultAgent = path == f.agent.path
			return nil
		},
		"UnregisterAgent": func(path dbus.ObjectPath) *dbus.Error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if path == f.agent.path {
				f.agent, f.defaultAgent = registration{}, false
			}
			return nil
		},
	}, bluezRoot, ifaceAgentMgr))
	must(f.conn.ExportMethodTable(map[string]any{
		"RegisterAdvertisement": register("advert"), "UnregisterAdvertisement": unregister("advert"),
	}, hci, ifaceAdvMgr))
	reply, err := f.conn.RequestName(bluezName, dbus.NameFlagDoNotQueue)
	must(err)
	if reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("could not take the name %s", bluezName)
	}
	return f
}

func (f *fakeBlueZ) next(t *testing.T, ch chan registration, kind string) registration {
	t.Helper()
	select {
	case r := <-ch:
		if r.kind != kind {
			t.Fatalf("got a registration of %q, want %q", r.kind, kind)
		}
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("waited five seconds for %q", kind)
		return registration{}
	}
}

// served runs the radio against the fake and returns once the box has
// registered both its service and its advertisement.
func served(t *testing.T, addr string, f *fakeBlueZ, box Box) (app registration, stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	desk := NewDesk(box, quiet())
	radio := BlueZ{Log: quiet(), connect: func() (*dbus.Conn, error) { return dbus.Connect(addr) }}
	result := make(chan error, 1)
	go func() { result <- radio.Serve(ctx, desk) }()
	t.Cleanup(cancel)
	app = f.next(t, f.registered, "app")
	f.next(t, f.registered, "advert")
	return app, func() error {
		cancel()
		select {
		case err := <-result:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not return")
			return nil
		}
	}
}

func TestBlueZIsOfferedTheServiceAsItReadsIt(t *testing.T) {
	addr := privateBus(t)
	f := newFakeBlueZ(t, addr)
	app, stop := served(t, addr, f, newFakeBox(t, "FTW-A1B2C3"))

	// A box whose adapter was off switched it on, takes pairing, and
	// answers it as Just Works: no display, no keyboard.
	f.mu.Lock()
	powered, pairable, agent, isDefault := f.powered, f.pairable, f.agent, f.defaultAgent
	f.mu.Unlock()
	if !powered {
		t.Fatal("the adapter was left switched off")
	}
	if !pairable || agent.kind != "NoInputNoOutput" || agent.path != agentPath || !isDefault {
		t.Fatalf("pairable %v, agent %+v, default %v", pairable, agent, isDefault)
	}
	// BlueZ asks the agent before a phone that bonded again; it says yes.
	if err := f.conn.Object(agent.sender, agentPath).Call(ifaceAgent+".RequestConfirmation", 0,
		dbus.ObjectPath("/org/bluez/hci0/dev_AA"), uint32(123456)).Err; err != nil {
		t.Fatalf("confirm: %v", err)
	}

	// The application, as BlueZ reads it: one primary service, three
	// characteristics with their flags.
	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := f.conn.Object(app.sender, app.path).Call(ifaceManager+".GetManagedObjects", 0).Store(&objects); err != nil {
		t.Fatal(err)
	}
	service := objects[servicePath][ifaceService]
	if service["UUID"].Value() != ServiceUUID || service["Primary"].Value() != true {
		t.Fatalf("service %v", service)
	}
	for path, want := range map[dbus.ObjectPath]struct {
		uuid  string
		flags []string
	}{
		infoPath:  {InfoUUID, []string{"read"}},
		pairPath:  {PairUUID, []string{"write", "notify"}},
		resetPath: {ResetUUID, []string{"write", "notify"}},
		wifiPath:  {WifiUUID, []string{"encrypt-write"}},
	} {
		char := objects[path][ifaceChar]
		flags, _ := char["Flags"].Value().([]string)
		if char["UUID"].Value() != want.uuid || char["Service"].Value() != servicePath ||
			strings.Join(flags, ",") != strings.Join(want.flags, ",") {
			t.Fatalf("%s: %v", path, char)
		}
		// BlueZ also asks each object for its properties.
		var all map[string]dbus.Variant
		if err := f.conn.Object(app.sender, path).Call(ifaceProps+".GetAll", 0, ifaceChar).Store(&all); err != nil || all["UUID"].Value() != want.uuid {
			t.Fatalf("%s: GetAll %v, %v", path, all, err)
		}
	}

	// The advertisement: connectable, with the service and the box's name.
	var advert map[string]dbus.Variant
	if err := f.conn.Object(app.sender, advertPath).Call(ifaceProps+".GetAll", 0, ifaceAdvert).Store(&advert); err != nil {
		t.Fatal(err)
	}
	uuids, _ := advert["ServiceUUIDs"].Value().([]string)
	if advert["Type"].Value() != "peripheral" || len(uuids) != 1 || uuids[0] != ServiceUUID || advert["LocalName"].Value() != "FTW-A1B2C3" {
		t.Fatalf("advertisement %v", advert)
	}

	// Asked to stop, the box takes both off again.
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	f.next(t, f.unregistered, "advert")
	f.next(t, f.unregistered, "app")
	// Pairing ends with the service.
	f.mu.Lock()
	pairable, agent = f.pairable, f.agent
	f.mu.Unlock()
	if pairable || agent.path != "" {
		t.Fatalf("after: pairable %v, agent %+v", pairable, agent)
	}
}

func TestAPhoneGivesANewBoxANetwork(t *testing.T) {
	addr := privateBus(t)
	f := newFakeBlueZ(t, addr)
	box := newFakeBox(t, "FTW-A1B2C3")
	app, _ := served(t, addr, f, box)
	wifi := f.conn.Object(app.sender, wifiPath)
	read := func() Info {
		t.Helper()
		var raw []byte
		if err := f.conn.Object(app.sender, infoPath).Call(ifaceChar+".ReadValue", 0, map[string]dbus.Variant{}).Store(&raw); err != nil {
			t.Fatal(err)
		}
		var info Info
		if err := json.Unmarshal(raw, &info); err != nil {
			t.Fatal(err)
		}
		return info
	}
	if info := read(); info.Online || info.Wifi != "" {
		t.Fatalf("before: %+v", info)
	}
	given := Wifi{SSID: "Fjord", Password: "correct horse"}
	if err := wifi.Call(ifaceChar+".WriteValue", 0, given.Bytes(), map[string]dbus.Variant{}).Err; err != nil {
		t.Fatal(err)
	}
	if got := <-box.joins; got != given {
		t.Fatalf("joined %+v", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for info := read(); info.Wifi != WifiJoined || !info.Online; info = read() {
		if time.Now().After(deadline) {
			t.Fatalf("after: %+v", info)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Bytes that are no network, and a box that has an owner, are refused
	// on the write itself.
	refused := func(value []byte, want string) {
		t.Helper()
		err := wifi.Call(ifaceChar+".WriteValue", 0, value, map[string]dbus.Variant{}).Err
		var dErr dbus.Error
		if !errors.As(err, &dErr) || dErr.Name != want {
			t.Fatalf("%x: %v, want %s", value, err, want)
		}
	}
	refused([]byte{Version, 0, 0}, "org.bluez.Error.InvalidValueLength")
	box.owned.Store(true)
	refused(given.Bytes(), "org.bluez.Error.NotAuthorized")
}

// replyOver writes an ask as BlueZ does for a phone and gathers the reply
// from the notifications that follow.
func replyOver(t *testing.T, f *fakeBlueZ, app registration, char dbus.ObjectPath, request []byte, options map[string]dbus.Variant) (reply []byte, pieces []int) {
	t.Helper()
	signals := make(chan *dbus.Signal, 64)
	f.conn.Signal(signals)
	defer f.conn.RemoveSignal(signals)
	if err := f.conn.AddMatchSignal(dbus.WithMatchSender(app.sender), dbus.WithMatchObjectPath(char),
		dbus.WithMatchInterface(ifaceProps), dbus.WithMatchMember("PropertiesChanged")); err != nil {
		t.Fatal(err)
	}
	pair := f.conn.Object(app.sender, char)
	if err := pair.Call(ifaceChar+".StartNotify", 0).Err; err != nil {
		t.Fatal(err)
	}
	if err := pair.Call(ifaceChar+".WriteValue", 0, request, options).Err; err != nil {
		t.Fatal(err)
	}
	var all []byte
	deadline := time.After(5 * time.Second)
	for {
		select {
		case sig := <-signals:
			if sig.Path != char || len(sig.Body) < 2 {
				continue
			}
			changed, _ := sig.Body[1].(map[string]dbus.Variant)
			chunk, ok := changed["Value"].Value().([]byte)
			if !ok {
				continue
			}
			pieces = append(pieces, len(chunk))
			all = append(all, chunk...)
			if len(all) >= 2 && len(all) == 2+(int(all[0])<<8|int(all[1])) {
				return all[2:], pieces
			}
		case <-deadline:
			t.Fatalf("no whole reply in five seconds: %d bytes in %d pieces", len(all), len(pieces))
		}
	}
}

func TestAPhonesAskComesBackAsTheSealedLink(t *testing.T) {
	addr := privateBus(t)
	f := newFakeBlueZ(t, addr)
	box := newFakeBox(t, "FTW-A1B2C3")
	app, _ := served(t, addr, f, box)

	// What the phone reads first.
	var raw []byte
	if err := f.conn.Object(app.sender, infoPath).Call(ifaceChar+".ReadValue", 0, map[string]dbus.Variant{}).Store(&raw); err != nil {
		t.Fatal(err)
	}
	var info Info
	if err := json.Unmarshal(raw, &info); err != nil || info != (Info{V: 1, Name: "FTW-A1B2C3", State: StateNew}) {
		t.Fatalf("info %s, %v", raw, err)
	}
	// A long read continues where the last one stopped.
	var rest []byte
	if err := f.conn.Object(app.sender, infoPath).Call(ifaceChar+".ReadValue", 0,
		map[string]dbus.Variant{"offset": dbus.MakeVariant(uint16(5))}).Store(&rest); err != nil || string(rest) != string(raw[5:]) {
		t.Fatalf("read from 5: %q, %v", rest, err)
	}

	// An iPhone's link: the reply crosses in pieces of its MTU less three.
	phone, request := ask(t)
	reply, pieces := replyOver(t, f, app, pairPath, request, map[string]dbus.Variant{
		"mtu": dbus.MakeVariant(uint16(185)), "device": dbus.MakeVariant(dbus.ObjectPath("/org/bluez/hci0/dev_AA")),
	})
	link, why, err := open(phone, reply)
	if err != nil || why != "" || link != "https://app.ftw.energy/p#v3.fake" {
		t.Fatalf("link %q, refusal %q, %v", link, why, err)
	}
	for _, n := range pieces {
		if n > 182 {
			t.Fatalf("a piece of %d bytes on a link that carries 182", n)
		}
	}

	// A link that says nothing of its size gets the oldest link's pieces.
	phone, request = ask(t)
	reply, pieces = replyOver(t, f, app, pairPath, request, map[string]dbus.Variant{})
	if link, _, err := open(phone, reply); err != nil || link == "" {
		t.Fatalf("link %q, %v", link, err)
	}
	if len(pieces) < 5 {
		t.Fatalf("%d pieces for a link with no MTU", len(pieces))
	}
	for _, n := range pieces {
		if n > oldestChunk {
			t.Fatalf("a piece of %d bytes on the oldest link", n)
		}
	}

	// The owner arrives: the next ask is refused, in one piece.
	box.owned.Store(true)
	phone, request = ask(t)
	reply, _ = replyOver(t, f, app, pairPath, request, map[string]dbus.Variant{"mtu": dbus.MakeVariant(uint16(185))})
	if _, why, _ := open(phone, reply); why != ReasonOwned {
		t.Fatalf("refusal %q", why)
	}
	// The owner's phone sends the box back to how it came: a number to use
	// once, then the reset that answers it. The run ends only after the
	// reply has had time to leave.
	owner, _ := ask(t)
	box.pairs(owner)
	mtu := map[string]dbus.Variant{"mtu": dbus.MakeVariant(uint16(185))}
	challenge, _ := replyOver(t, f, app, resetPath, challengeAsk, mtu)
	stranger, _ := ask(t)
	if reply, _ := replyOver(t, f, app, resetPath, resetAsk(t, stranger, box.Key(), challenge), mtu); refusalOf(reply) != ReasonDenied {
		t.Fatalf("a stranger's reset: %x", reply)
	}
	challenge, _ = replyOver(t, f, app, resetPath, challengeAsk, mtu)
	sent := time.Now()
	reply, _ = replyOver(t, f, app, resetPath, resetAsk(t, owner, box.Key(), challenge), mtu)
	if !bytes.Equal(reply, Done()) {
		t.Fatalf("an owner's reset: %x", reply)
	}
	select {
	case <-box.restarted:
		if waited := time.Since(sent); waited < lastWords {
			t.Fatalf("the run ended %s after the ask, before the reply had time to leave", waited)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the box did not restart after its reset")
	}
	if box.resets.Load() != 1 {
		t.Fatalf("%d resets", box.resets.Load())
	}

	// A write that continues another is not an ask.
	err = f.conn.Object(app.sender, pairPath).Call(ifaceChar+".WriteValue", 0, request,
		map[string]dbus.Variant{"offset": dbus.MakeVariant(uint16(8))}).Err
	var dErr dbus.Error
	if !errors.As(err, &dErr) || dErr.Name != "org.bluez.Error.InvalidOffset" {
		t.Fatalf("a write at offset 8: %v", err)
	}
}

func TestServeEndsWhenBlueZGoesOrTakesTheAdvertisement(t *testing.T) {
	addr := privateBus(t)
	f := newFakeBlueZ(t, addr)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	radio := BlueZ{Log: quiet(), connect: func() (*dbus.Conn, error) { return dbus.Connect(addr) }}
	run := func() chan error {
		result := make(chan error, 1)
		go func() {
			result <- radio.Serve(ctx, NewDesk(newFakeBox(t, "FTW-A1B2C3"), quiet()))
		}()
		return result
	}
	ended := func(result chan error, want string) {
		t.Helper()
		select {
		case err := <-result:
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Serve: %v, want %q", err, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Serve went on; want %q", want)
		}
	}

	// BlueZ removes the advertisement, as when the adapter is switched off.
	result := run()
	app := f.next(t, f.registered, "app")
	f.next(t, f.registered, "advert")
	if err := f.conn.Object(app.sender, advertPath).Call(ifaceAdvert+".Release", 0).Err; err != nil {
		t.Fatal(err)
	}
	ended(result, "taken off the air")

	// BlueZ itself goes away.
	result = run()
	f.next(t, f.registered, "app")
	f.next(t, f.registered, "advert")
	if _, err := f.conn.ReleaseName(bluezName); err != nil {
		t.Fatal(err)
	}
	ended(result, "stopped")
}

// The service leaves the air once no phone has been there for its time, and
// takes the adapter's pairing, its service and its advertisement with it. A
// phone that is connected keeps it on, whatever it last asked, and so does
// one that asks.
func TestTheServiceLeavesTheAirWhenNoPhoneIsThere(t *testing.T) {
	addr := privateBus(t)
	f := newFakeBlueZ(t, addr)
	was := asleepLook
	asleepLook = 20 * time.Millisecond
	t.Cleanup(func() { asleepLook = was })
	const awake = 150 * time.Millisecond

	serve := func() (*Desk, chan error) {
		desk := NewDesk(newFakeBox(t, "FTW-A1B2C3"), quiet())
		desk.StayAwake(awake)
		radio := BlueZ{Log: quiet(), connect: func() (*dbus.Conn, error) { return dbus.Connect(addr) }}
		result := make(chan error, 1)
		go func() { result <- radio.Serve(context.Background(), desk) }()
		f.next(t, f.registered, "app")
		f.next(t, f.registered, "advert")
		return desk, result
	}
	asleep := func(result chan error) {
		t.Helper()
		select {
		case err := <-result:
			if !errors.Is(err, ErrAsleep) {
				t.Fatalf("Serve: %v, want ErrAsleep", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Serve went on with nobody there")
		}
		f.next(t, f.unregistered, "advert")
		f.next(t, f.unregistered, "app")
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.pairable {
			t.Fatal("the adapter still takes pairing after the service left the air")
		}
	}
	awakeStill := func(result chan error, why string) {
		t.Helper()
		select {
		case err := <-result:
			t.Fatalf("Serve ended (%v) though %s", err, why)
		case <-time.After(3 * awake):
		}
	}

	// Nobody comes.
	_, result := serve()
	asleep(result)

	// A phone is connected and asks nothing: its owner is typing.
	f.mu.Lock()
	f.phone = true
	f.mu.Unlock()
	_, result = serve()
	awakeStill(result, "a phone is connected")
	// It leaves, and the service follows after its time.
	f.mu.Lock()
	f.phone = false
	f.mu.Unlock()
	asleep(result)

	// A phone that keeps asking is there, connected or not as BlueZ has it.
	desk, result := serve()
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(awake / 5):
				desk.Info()
			}
		}
	}()
	awakeStill(result, "a phone keeps reading")
	close(stop)
	asleep(result)
}

// A desk told nothing stays on the air with nobody there: a test box, which
// agents reach at any hour.
func TestAServiceThatDoesNotSleepStaysOnTheAir(t *testing.T) {
	addr := privateBus(t)
	f := newFakeBlueZ(t, addr)
	was := asleepLook
	asleepLook = 10 * time.Millisecond
	t.Cleanup(func() { asleepLook = was })
	_, stop := served(t, addr, f, newFakeBox(t, "FTW-A1B2C3"))
	time.Sleep(200 * time.Millisecond)
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

// Where the computer's Bluetooth is the box's alone, a new box forgets the
// phones the computer was paired with, so one of them can pair anew: once.
// A box that starts again while it is still new, as in the middle of its
// first setup, keeps the bonds it has, the phone's that is setting it up
// among them. A box with an owner keeps them, and so does a computer its
// owner also uses.
func TestANewBoxThatOwnsBluetoothForgetsOldBondsOnce(t *testing.T) {
	const phone = dbus.ObjectPath("/org/bluez/hci0/dev_11_22_33_44_55_66")
	const other = dbus.ObjectPath("/org/bluez/hci0/dev_11_22_33_44_55_77")
	for _, tc := range []struct {
		name    string
		owns    bool
		owned   bool
		cleared bool
		want    int
		marks   bool
	}{
		{"a new box that owns Bluetooth, at its first start", true, false, false, 2, true},
		{"a new box that starts again in the middle of its setup", true, false, true, 0, true},
		{"a box with an owner", true, true, false, 0, false},
		{"a computer its owner also uses", false, false, false, 0, false},
	} {
		addr := privateBus(t)
		f := newFakeBlueZ(t, addr)
		f.mu.Lock()
		f.bonds = []dbus.ObjectPath{phone, other}
		f.mu.Unlock()
		box := newFakeBox(t, "FTW-A1B2C3")
		box.owned.Store(tc.owned)
		mark := filepath.Join(t.TempDir(), "bluetooth-cleared")
		if tc.cleared {
			if err := os.WriteFile(mark, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		radio := BlueZ{Log: quiet(), OwnsBluetooth: tc.owns, Cleared: mark, connect: func() (*dbus.Conn, error) { return dbus.Connect(addr) }}
		result := make(chan error, 1)
		go func() { result <- radio.Serve(ctx, NewDesk(box, quiet())) }()
		f.next(t, f.registered, "app")
		f.next(t, f.registered, "advert")
		f.mu.Lock()
		removed := len(f.removed)
		left := len(f.bonds)
		f.mu.Unlock()
		_, err := os.Stat(mark)
		if removed != tc.want || left != 2-tc.want || (err == nil) != tc.marks {
			t.Errorf("%s: forgot %d and kept %d (mark there: %v), want %d forgotten (mark there: %v)", tc.name, removed, left, err == nil, tc.want, tc.marks)
		}
		cancel()
		<-result
	}
}

// Where the computer's Bluetooth is the box's alone, the box switches the
// adapter off and on before it offers anything: on balenaOS an adapter
// switched on at boot can leave a phone's pairing unanswered. A computer its
// owner also uses keeps its adapter as it is.
func TestABoxThatOwnsBluetoothSwitchesTheAdapterOffAndOnFirst(t *testing.T) {
	for _, tc := range []struct {
		name string
		owns bool
		want []bool
	}{
		{"a box that owns Bluetooth", true, []bool{false, true}},
		{"a computer its owner also uses", false, nil},
	} {
		addr := privateBus(t)
		f := newFakeBlueZ(t, addr)
		// The adapter is on already, as after a boot.
		f.mu.Lock()
		f.powered = true
		f.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		radio := BlueZ{Log: quiet(), OwnsBluetooth: tc.owns, connect: func() (*dbus.Conn, error) { return dbus.Connect(addr) }}
		result := make(chan error, 1)
		go func() { result <- radio.Serve(ctx, NewDesk(newFakeBox(t, "FTW-A1B2C3"), quiet())) }()
		f.next(t, f.registered, "app")
		f.mu.Lock()
		got := append([]bool(nil), f.switched...)
		powered := f.powered
		f.mu.Unlock()
		if !slices.Equal(got, tc.want) || !powered {
			t.Errorf("%s: the adapter was switched %v and is on=%v by the time the service is offered, want %v and on", tc.name, got, powered, tc.want)
		}
		f.next(t, f.registered, "advert")
		cancel()
		<-result
	}
}

func TestServeSaysWhyThereIsNoBluetooth(t *testing.T) {
	addr := privateBus(t)
	radio := BlueZ{Log: quiet(), connect: func() (*dbus.Conn, error) { return dbus.Connect(addr) }}
	serve := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return radio.Serve(ctx, NewDesk(newFakeBox(t, "FTW-A1B2C3"), quiet()))
	}
	// Nobody owns org.bluez: the bluetooth service is not running.
	if err := serve(); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("without BlueZ: %v", err)
	}
	f := newFakeBlueZ(t, addr)
	// BlueZ with no adapter: a computer without Bluetooth.
	f.mu.Lock()
	f.adapter = false
	f.mu.Unlock()
	if err := serve(); err == nil || !strings.Contains(err.Error(), "no Bluetooth adapter") {
		t.Fatalf("without an adapter: %v", err)
	}
	// The service account is not let in.
	f.mu.Lock()
	f.adapter = true
	f.refuse = dbus.NewError(errNotAllowed, nil)
	f.mu.Unlock()
	if err := serve(); err == nil || !strings.Contains(err.Error(), "bluetooth group") {
		t.Fatalf("without the right: %v", err)
	}
}
