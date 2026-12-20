package main

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeNet is NetworkManager as the policy sees it. Starting and stopping
// the box's network changes the radio as the real one would.
type fakeNet struct {
	mu       sync.Mutex
	snap     Snapshot
	networks []Network
	calls    []string
	joinErr  error
	joined   []string
	startErr error
}

func (f *fakeNet) Snapshot(context.Context) (Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.snap
	s.Uplinks = append([]Uplink(nil), f.snap.Uplinks...)
	return s, nil
}

func (f *fakeNet) Scan(context.Context) ([]Network, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "scan")
	return f.networks, nil
}

func (f *fakeNet) StartAP(_ context.Context, ssid, psk string, _ netip.Prefix) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start "+ssid+" "+psk)
	if f.startErr != nil {
		return f.startErr
	}
	f.snap.Radio = radioAP
	return nil
}

func (f *fakeNet) StopAP(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop")
	f.snap.Radio = radioIdle
	return nil
}

func (f *fakeNet) Join(_ context.Context, ssid, psk string, sae bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "join "+ssid)
	f.joined = append(f.joined, ssid+"/"+psk)
	if f.joinErr != nil {
		return f.joinErr
	}
	f.snap.Radio = radioClient
	f.snap.Uplinks = append(f.snap.Uplinks, Uplink{Kind: "wifi", Iface: "wlan0", Addr: netip.MustParseAddr("192.168.1.50")})
	f.snap.Saved = append(f.snap.Saved, ssid)
	return nil
}

func (f *fakeNet) ActivateSaved(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "saved")
	f.snap.Radio = radioJoining
	return nil
}

// reset is the Wi-Fi chip reset: the device goes away until set back.
func (f *fakeNet) reset(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "reset")
	f.snap.Radio = radioAbsent
	return nil
}

func (f *fakeNet) set(fn func(*Snapshot)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.snap)
}

func (f *fakeNet) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func testBox() *Box                  { return &Box{ID: "7K3P", WifiPassword: "kmpx-3rq9-tdvw"} }
func cable() Uplink {
	return Uplink{Kind: "ethernet", Iface: "eth0", Addr: netip.MustParseAddr("192.168.1.23")}
}
func stateIs(s CoreState) func(context.Context) CoreState {
	return func(context.Context) CoreState { return s }
}

var apPrefix = netip.MustParsePrefix("10.42.0.1/24")

func setup(snap Snapshot, core CoreState, box *Box) (*fakeNet, *clock, *Controller) {
	f := &fakeNet{snap: snap, networks: []Network{{SSID: "Hemma", Strength: 80, Secured: true}}}
	c := &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	ctl := newController(f, stateIs(core), box, apPrefix, c.now)
	ctl.resetRadio = f.reset
	ctl.chipFresh = true // most tests begin after the first restart
	return f, c, ctl
}

func TestTheFirstNetworkGoesUpOnAFreshChip(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, testBox())
	ctl.chipFresh = false
	ctl.step(context.Background())
	c.add(bareGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "reset")

	// The chip comes back; the box waits out the restart, then opens its
	// network, and does not restart the chip again for it.
	ctl.step(context.Background())
	f.set(func(s *Snapshot) { s.Radio = radioIdle })
	c.add(radioBack)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
	f.set(func(s *Snapshot) { s.Radio = radioIdle })
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
}

const startBox = "start FTW-7K3P kmpx-3rq9-tdvw"

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("calls = %q, want %q", got, want)
		}
	}
}

func TestCableAndRunningCoreKeepsTheNetworkClosed(t *testing.T) {
	f, c, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle}, coreRunning, testBox())
	for range 100 {
		ctl.step(context.Background())
		c.add(5 * time.Second)
	}
	equal(t, f.took())
}

func TestNoCableAndNoSavedWifiOpensTheBoxNetworkAtOnce(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreUnknown, testBox())
	ctl.step(context.Background())
	c.add(bareGrace - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
}

func TestACableWithoutAnAddressGetsTheBootGrace(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle, Cable: true}, coreUnknown, testBox())
	ctl.step(context.Background())
	c.add(bootGrace - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())

	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
	if v := ctl.View(); len(v.Networks) != 1 || v.Networks[0].SSID != "Hemma" {
		t.Fatalf("page networks = %+v", v.Networks)
	}
}

func TestNewBoxOnCableOpensItsNetworkAndClosesItAfterSetup(t *testing.T) {
	f, _, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle}, coreSetup, testBox())
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
	if v := ctl.View(); v.Ethernet == nil || v.Ethernet.Addr.String() != "192.168.1.23" {
		t.Fatalf("page shows no cable address: %+v", v.Ethernet)
	}

	ctl.core = stateIs(coreRunning)
	ctl.step(context.Background())
	equal(t, f.took(), "stop")
	ctl.step(context.Background())
	equal(t, f.took())
}

func TestCableArrivingClosesTheBoxNetwork(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(bootGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")

	f.set(func(s *Snapshot) { s.Uplinks = []Uplink{cable()} })
	ctl.step(context.Background())
	equal(t, f.took(), "stop")
}

func TestALostRouterGetsLongerThanBoot(t *testing.T) {
	// The cable stays in; the router restarts and gives no address.
	f, c, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle, Cable: true}, coreRunning, testBox())
	ctl.step(context.Background())
	f.set(func(s *Snapshot) { s.Uplinks = nil })
	ctl.step(context.Background())
	c.add(lossGrace - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
}

func TestSavedWifiGetsAnotherTryWhenNobodyUsesThePage(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle, Saved: []string{"Hemma"}}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(bootGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")

	// Someone opened the page two minutes ago: the network stays.
	c.add(apCycle - 2*time.Minute)
	ctl.View()
	c.add(2 * time.Minute)
	ctl.step(context.Background())
	equal(t, f.took())

	c.add(portalQuiet)
	ctl.step(context.Background())
	equal(t, f.took(), "stop", "saved")

	// The radio tries the saved network; then it fails and goes idle.
	f.set(func(s *Snapshot) { s.Radio = radioIdle })
	c.add(savedRetry - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
}

func TestWithoutSavedWifiTheNetworkStaysOpen(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(bootGrace)
	ctl.step(context.Background())
	f.took()
	// A phone is on it all the time: nothing changes.
	for range 120 {
		c.add(30 * time.Second)
		ctl.Seen()
		ctl.step(context.Background())
	}
	equal(t, f.took())
}

// The Hampus case (9 December 2026): NetworkManager said the box's network
// was up, and no phone saw it. Nobody joins, so the box restarts the Wi-Fi
// chip with new power, waits for it, and opens its network again.
func TestANetworkNobodyJoinsRestartsTheChip(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, testBox())
	ctl.step(context.Background())
	c.add(bareGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)

	c.add(apUnused - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "stop", "reset")

	// The chip comes back; the box waits out the restart, then opens again.
	ctl.step(context.Background())
	f.set(func(s *Snapshot) { s.Radio = radioIdle })
	c.add(radioBack - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
}

func TestAPhoneOnTheNetworkStopsTheRestarts(t *testing.T) {
	for name, join := range map[string]func(*Controller, *clock){
		"page": func(ctl *Controller, _ *clock) { ctl.Seen() },
		"arp": func(ctl *Controller, _ *clock) {
			ctl.clients = func() string { return "10.42.0.23 aa:bb\n" }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, testBox())
			ctl.step(context.Background())
			c.add(bareGrace)
			ctl.step(context.Background())
			equal(t, f.took(), "scan", startBox)
			c.add(time.Minute)
			join(ctl, c)
			ctl.step(context.Background())
			c.add(apIdle - time.Second)
			ctl.step(context.Background())
			equal(t, f.took())
			// A quarter of an hour after the phone, it is checked again.
			c.add(time.Second)
			ctl.step(context.Background())
			equal(t, f.took(), "stop", "reset")
		})
	}
}

func TestPhonesFromBeforeTheNetworkDoNotCount(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, testBox())
	ctl.clients = func() string { return "10.42.0.23 aa:bb\n" }
	ctl.step(context.Background())
	c.add(bareGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
	c.add(apUnused)
	ctl.step(context.Background())
	equal(t, f.took(), "stop", "reset")
}

func TestAfterThreeRestartsTheBoxWaitsLonger(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, testBox())
	ctl.step(context.Background())
	c.add(bareGrace)
	ctl.step(context.Background())
	f.took()
	back := func() {
		ctl.step(context.Background())
		f.set(func(s *Snapshot) { s.Radio = radioIdle })
		c.add(radioBack)
		ctl.step(context.Background())
	}
	for range 3 {
		c.add(apUnused)
		ctl.step(context.Background())
		equal(t, f.took(), "stop", "reset")
		back()
		equal(t, f.took(), "scan", startBox)
	}
	c.add(apUnused)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(apLater - apUnused)
	ctl.step(context.Background())
	equal(t, f.took(), "stop", "reset")
}

func TestAChipThatSendsNothingIsResetWithASavedNetwork(t *testing.T) {
	// The home network is gone; the box keeps trying it and its own.
	f, c, ctl := setup(Snapshot{Radio: radioIdle, Saved: []string{"Hemma"}}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(bootGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
	c.add(apCycle)
	ctl.step(context.Background())
	equal(t, f.took(), "stop", "saved")

	f.set(func(s *Snapshot) { s.Radio = radioIdle })
	c.add(savedRetry)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
	c.add(apCycle)
	ctl.step(context.Background())
	equal(t, f.took(), "stop", "reset")
}

func TestOnACableTheBoxNetworkIsNotCycled(t *testing.T) {
	f, c, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle, Cable: true}, coreSetup, testBox())
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
	c.add(time.Hour)
	ctl.step(context.Background())
	equal(t, f.took())
}

func TestAWifiChipThatVanishesIsReset(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, testBox())
	ctl.step(context.Background())
	c.add(bareGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
	f.set(func(s *Snapshot) { s.Radio = radioAbsent })
	ctl.step(context.Background())
	c.add(radioGone - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "reset")
	// Still gone: the next reset waits.
	c.add(apUnused - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "reset")
}

func TestABoxWithoutWifiIsNeverReset(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioAbsent}, coreSetup, testBox())
	for range 100 {
		ctl.step(context.Background())
		c.add(time.Minute)
	}
	equal(t, f.took())
}

func TestANetworkThatWillNotStartResetsTheChip(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, testBox())
	f.startErr = errors.New("activation failed")
	ctl.step(context.Background())
	for range startTries {
		c.add(bareGrace)
		ctl.step(context.Background())
	}
	equal(t, f.took(), "scan", startBox, "scan", startBox, "scan", startBox, "reset")
}

func TestJoinClosesTheNetworkAndJoins(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(bootGrace)
	ctl.step(context.Background())
	f.took()

	if !ctl.RequestJoin("Hemma", "hemligt123", false) {
		t.Fatal("first join refused")
	}
	if ctl.RequestJoin("Annat", "hemligt123", false) {
		t.Fatal("second join accepted while the first is pending")
	}
	ctl.join(context.Background(), <-ctl.joins)
	equal(t, f.took(), "stop", "join Hemma")
	if v := ctl.View(); v.LastError != "" || v.Joining {
		t.Fatalf("after a join: %+v", v)
	}
	ctl.step(context.Background())
	equal(t, f.took())
}

func TestAFailedJoinReopensTheNetworkWithTheReason(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(bootGrace)
	ctl.step(context.Background())
	f.took()
	f.joinErr = &JoinError{Reason: reasonPassword}

	ctl.RequestJoin("Hemma", "fel-lösen", false)
	ctl.join(context.Background(), <-ctl.joins)
	equal(t, f.took(), "stop", "join Hemma", "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
	v := ctl.View()
	if v.LastError != reasonPassword || v.LastSSID != "Hemma" {
		t.Fatalf("page after a failed join: %+v", v)
	}
	if !ctl.RequestJoin("Hemma", "rätt-lösen", false) {
		t.Fatal("a new join is refused after a failure")
	}
}

// A phone over Bluetooth has the radio: FTW joins the home network through
// it. An open network stays until then, and the chip is not restarted.
func TestAPhoneOverBluetoothHasTheRadio(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreRunning, testBox())
	phone := false
	ctl.phoneSetup = func() bool { return phone }
	ctl.step(context.Background())
	c.add(bareGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)

	phone = true
	c.add(apUnused) // would restart the chip
	ctl.step(context.Background())
	equal(t, f.took())

	// The password was wrong: the phone asks for another, so the box's own
	// network stays closed.
	f.set(func(s *Snapshot) { s.Radio = radioIdle })
	c.add(lossGrace)
	ctl.step(context.Background())
	equal(t, f.took())

	// The phone gave up: the box is reached through its own network again.
	phone = false
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
}

func TestANewBoxOnACableLeavesTheRadioToAPhone(t *testing.T) {
	f, _, ctl := setup(Snapshot{Radio: radioIdle, Cable: true, Uplinks: []Uplink{cable()}}, coreSetup, testBox())
	phone := true
	ctl.phoneSetup = func() bool { return phone }
	ctl.step(context.Background())
	equal(t, f.took())
	phone = false
	ctl.step(context.Background())
	equal(t, f.took(), "scan", startBox)
}

func TestSetupLockOfAHungFTWDoesNotKeepTheRadio(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setup.lock")
	now := time.Now()
	held := setupLock(path, func() time.Time { return now })
	if held() {
		t.Fatal("held with no file")
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	if !held() {
		t.Fatal("not held while FTW has the file")
	}
	now = now.Add(setupLockMost)
	if held() {
		t.Fatalf("still held %v later", setupLockMost)
	}
}

func TestWithoutALabelTheBoxNeverOpensANetwork(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioIdle}, coreSetup, nil)
	for range 50 {
		ctl.step(context.Background())
		c.add(time.Minute)
	}
	equal(t, f.took())
}

func TestABusyRadioIsLeftAlone(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioJoining}, coreSetup, testBox())
	for range 50 {
		ctl.step(context.Background())
		c.add(time.Minute)
	}
	equal(t, f.took())
}

func TestAnUnsureCoreKeepsTheNetworkOpenDuringFirstSetup(t *testing.T) {
	f, _, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle}, coreSetup, testBox())
	ctl.step(context.Background())
	f.took()
	ctl.core = stateIs(coreUnknown) // restarting, or slow to answer
	ctl.step(context.Background())
	equal(t, f.took())
	ctl.core = stateIs(coreRunning)
	ctl.step(context.Background())
	equal(t, f.took(), "stop")
}

func TestAWifiClientWithoutAnAddressGetsTheNetworkBack(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioClient, Saved: []string{"Hemma"}}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(bootGrace - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
}

func TestAnUnpluggedCableOnASetUpBoxOpensTheNetworkAtOnce(t *testing.T) {
	f, c, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle, Cable: true}, coreRunning, testBox())
	ctl.step(context.Background())
	f.set(func(s *Snapshot) { s.Uplinks, s.Cable = nil, false })
	ctl.step(context.Background())
	c.add(bareGrace)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
}

func TestAnUnpluggedCableLeavesItToTheSavedWifi(t *testing.T) {
	f, c, ctl := setup(Snapshot{Uplinks: []Uplink{cable()}, Radio: radioIdle, Cable: true, Saved: []string{"Hemma"}}, coreRunning, testBox())
	ctl.step(context.Background())
	// NetworkManager starts the saved network as the cable goes.
	f.set(func(s *Snapshot) { s.Uplinks, s.Cable, s.Radio = nil, false, radioJoining })
	for range 10 {
		c.add(time.Minute)
		ctl.step(context.Background())
	}
	equal(t, f.took())
}

func TestACableWithoutInternetOffersWifi(t *testing.T) {
	offline := cable()
	offline.Offline = true
	f, c, ctl := setup(Snapshot{Uplinks: []Uplink{offline}, Radio: radioIdle, Cable: true}, coreRunning, testBox())
	ctl.step(context.Background())
	c.add(noInternetGrace - time.Second)
	ctl.step(context.Background())
	equal(t, f.took())
	c.add(time.Second)
	ctl.step(context.Background())
	equal(t, f.took(), "scan", "start FTW-7K3P kmpx-3rq9-tdvw")
	if v := ctl.View(); !v.NoInternet {
		t.Fatal("the page is not told the cable has no internet")
	}
	// Internet comes back on the cable: the network closes.
	f.set(func(s *Snapshot) { s.Uplinks = []Uplink{cable()} })
	ctl.step(context.Background())
	equal(t, f.took(), "stop")
}

func TestAWifiWithoutInternetIsKept(t *testing.T) {
	f, c, ctl := setup(Snapshot{Radio: radioClient, Saved: []string{"Hemma"},
		Uplinks: []Uplink{{Kind: "wifi", Iface: "wlan0", Addr: netip.MustParseAddr("192.168.1.50"), Offline: true}}}, coreRunning, testBox())
	for range 20 {
		ctl.step(context.Background())
		c.add(time.Minute)
	}
	equal(t, f.took())
}
