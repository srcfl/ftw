package main

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"time"
)

// Uplink is a connection the box can reach the home network through.
type Uplink struct {
	Kind  string // "ethernet" or "wifi"
	Iface string
	Addr  netip.Addr
	// Offline is true when NetworkManager's check found no internet through
	// this connection. Before its first check, or with checks off, it is false.
	Offline bool
}

// Network is one Wi-Fi network the box saw in its last scan.
type Network struct {
	SSID     string
	Strength uint8 // 0-100
	Secured  bool
	SAEOnly  bool // WPA3 without WPA2: needs key-mgmt sae
}

// RadioState says what the Wi-Fi radio is doing. The box has one radio,
// so it is either the box's own network or a client of the home's.
type RadioState int

const (
	radioAbsent  RadioState = iota // no Wi-Fi device
	radioIdle                      // free to scan, join or open the box's network
	radioJoining                   // a client connection is starting
	radioClient                    // connected to a home network
	radioAP                        // the box's own network is up or starting
)

// Snapshot is the network state NetworkManager reports at one moment.
type Snapshot struct {
	Uplinks []Uplink
	Radio   RadioState
	Saved   []string // SSIDs of saved home networks
	Cable   bool     // a network cable is plugged in, with or without an address
}

// JoinError says why the box could not join a home network.
type JoinError struct{ Reason string }

func (e *JoinError) Error() string { return "join failed: " + e.Reason }

const (
	reasonPassword = "password" // the network refused the password
	reasonNotFound = "not_found"
	reasonAddress  = "address" // joined, but got no address
	reasonOther    = "other"
)

// netControl is the part of NetworkManager the box uses.
type netControl interface {
	Snapshot(ctx context.Context) (Snapshot, error)
	Scan(ctx context.Context) ([]Network, error)
	StartAP(ctx context.Context, ssid, psk string, addr netip.Prefix) error
	StopAP(ctx context.Context) error
	// Join saves a home network and connects to it. It returns once the
	// box has an address there, or with a *JoinError.
	Join(ctx context.Context, ssid, psk string, saeOnly bool) error
	ActivateSaved(ctx context.Context) error
}

// CoreState is what Core's HTTP answer says about setup.
type CoreState int

const (
	coreUnknown CoreState = iota // Core did not answer
	coreSetup                    // a new box: only the setup wizard runs
	coreRunning
)

// Timing. A box with neither a cable nor a saved Wi-Fi network has nothing
// to wait for, beyond NetworkManager seeing its devices. With a cable or a
// saved network it gives them time to connect, and a home router takes two
// to three minutes to restart.
const (
	bareGrace = 3 * time.Second
	bootGrace = 90 * time.Second
	// A cable that gives an address but no internet: NetworkManager checks
	// once a minute, so a minute and a half is one missed check and more.
	noInternetGrace = 90 * time.Second
	lossGrace       = 3 * time.Minute
	apCycle         = 5 * time.Minute  // then try the saved network again
	portalQuiet     = 3 * time.Minute  // nobody has used the page for this long
	savedRetry      = 90 * time.Second // time a saved network gets to connect
	joinDelay       = 2 * time.Second  // lets the reply reach the phone

	// A Raspberry Pi's Wi-Fi chip can hang while NetworkManager still says
	// the box's network is up, and then no phone sees it; only new power
	// brings the chip back. A box with no other way in therefore restarts
	// the chip when nobody has joined its network for apUnused, or for
	// apIdle after someone last did. After three restarts in a row it waits
	// apLater, so a box nobody comes to does not churn. A missing Wi-Fi
	// device, or a network that will not start, gets the restart at once.
	// Closing and opening the network is no cure: that is how the chip
	// hung on 9 December 2026.
	apUnused   = 3 * time.Minute
	apLater    = 10 * time.Minute
	apIdle     = 15 * time.Minute
	radioGone  = time.Minute      // no Wi-Fi device this long
	startTries = 3                // failed starts in a row
	radioBack  = 30 * time.Second // a restart takes this long
)

type joinRequest struct {
	ssid, psk string
	saeOnly   bool
}

// Controller decides when the box opens its own network. It reads the
// state again on every step and never trusts what it did before:
// NetworkManager is the record.
type Controller struct {
	net    netControl
	core   func(context.Context) CoreState
	box    *Box // nil: the box never opens a network
	apAddr netip.Prefix
	now    func() time.Time

	joins chan joinRequest

	// clients lists the phones the box's network has seen, as text to
	// compare; a change while it is open means a phone joined. resetRadio
	// resets the Wi-Fi chip; nil where it cannot.
	clients    func() string
	resetRadio func(context.Context) error

	// phoneSetup reports that a phone is setting the box up over Bluetooth
	// (setupLock). The box has one radio, and the home network the phone
	// gives goes through it.
	phoneSetup func() bool

	mu           sync.Mutex
	started      time.Time
	everOnline   bool
	lostSince    time.Time // zero while an uplink exists
	offlineSince time.Time // zero while an uplink reaches the internet
	apSince      time.Time
	retryUntil   time.Time
	lastPortal   time.Time
	lastSeen     time.Time // a request from the box's network
	lastReset    time.Time
	absentSince  time.Time // no Wi-Fi device since
	everRadio    bool      // a Wi-Fi device was there in this run
	apRestarts   int       // in a row, with nobody on the network
	startFails   int       // in a row
	clientMark   string    // clients when last looked
	clientInit   bool
	chipFresh    bool // the chip got new power in this run
	held         bool // the radio was left to a phone at the last step
	networks     []Network
	lastError    string // reason of the last failed join
	lastSSID     string
	lastPSK      string // the password last sent, in memory only, until a join works
	joining      bool
	snap         Snapshot
	coreState    CoreState
}

func newController(n netControl, core func(context.Context) CoreState, box *Box, apAddr netip.Prefix, now func() time.Time) *Controller {
	return &Controller{
		net:     n,
		core:    core,
		box:     box,
		apAddr:  apAddr,
		now:     now,
		joins:   make(chan joinRequest, 1),
		started: now(),
		clients: func() string { return "" },

		phoneSetup: func() bool { return false },
	}
}

// Seen records a request from the box's own network: a phone has joined it.
func (c *Controller) Seen() {
	c.mu.Lock()
	c.lastSeen = c.now()
	c.mu.Unlock()
}

// Run steps every interval, and at once when the page asks to join.
func (c *Controller) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	c.step(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-c.joins:
			c.join(ctx, req)
		case <-t.C:
			c.step(ctx)
		}
	}
}

// RequestJoin queues a join from the page. It refuses a second one while
// the first is pending.
func (c *Controller) RequestJoin(ssid, psk string, saeOnly bool) bool {
	c.mu.Lock()
	if c.joining {
		c.mu.Unlock()
		return false
	}
	c.joining = true
	c.lastSSID = ssid
	c.lastPSK = psk
	c.mu.Unlock()
	select {
	case c.joins <- joinRequest{ssid: ssid, psk: psk, saeOnly: saeOnly}:
		return true
	default:
		c.mu.Lock()
		c.joining = false
		c.mu.Unlock()
		return false
	}
}

// PortalView is what the page shows.
type PortalView struct {
	Box        Box
	Networks   []Network
	Ethernet   *Uplink
	NoInternet bool // the cable gives an address but no internet
	LastError  string
	LastSSID   string
	LastPSK    string // the refused password, so the owner can correct it
	Joining    bool
}

// View records that someone uses the page and returns what it shows.
func (c *Controller) View() PortalView {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastPortal = c.now()
	v := PortalView{
		Networks:  append([]Network(nil), c.networks...),
		LastError: c.lastError,
		LastSSID:  c.lastSSID,
		Joining:   c.joining,
	}
	if c.lastError != "" && !c.joining {
		v.LastPSK = c.lastPSK
	}
	if c.box != nil {
		v.Box = *c.box
	}
	for _, u := range c.snap.Uplinks {
		if u.Kind == "ethernet" {
			u := u
			v.Ethernet = &u
			v.NoInternet = u.Offline
			break
		}
	}
	return v
}

// saeOnly reports whether the last scan saw ssid as WPA3-only.
func (c *Controller) saeOnly(ssid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.networks {
		if n.SSID == ssid {
			return n.SAEOnly
		}
	}
	return false
}

func (c *Controller) step(ctx context.Context) {
	snap, err := c.net.Snapshot(ctx)
	if err != nil {
		slog.Warn("network state unavailable", "err", err)
		return
	}
	core := c.core(ctx)
	now := c.now()
	clients := c.clients()

	online, internet := len(snap.Uplinks) > 0, false
	for _, u := range snap.Uplinks {
		if !u.Offline {
			internet = true
		}
	}

	c.mu.Lock()
	c.snap = snap
	c.coreState = core
	if online {
		c.everOnline = true
		c.lostSince = time.Time{}
	} else if c.lostSince.IsZero() {
		c.lostSince = now
	}
	if internet || !online {
		c.offlineSince = time.Time{}
	} else if c.offlineSince.IsZero() {
		c.offlineSince = now
	}
	if snap.Radio == radioAP && c.apSince.IsZero() {
		c.apSince = now
	}
	if snap.Radio != radioAP {
		c.apSince = time.Time{}
	}
	if snap.Radio == radioAbsent {
		if c.absentSince.IsZero() {
			c.absentSince = now
		}
	} else {
		c.absentSince = time.Time{}
		c.everRadio = true
	}
	if online {
		c.apRestarts = 0
	}
	joined := false
	switch {
	case !c.clientInit || snap.Radio != radioAP:
		c.clientMark, c.clientInit = clients, true
	case clients != c.clientMark:
		c.clientMark = clients
		c.lastSeen = now
		joined = true
	}
	box := c.box
	// How long to wait for a network before opening the box's own. Nothing
	// to wait for without a cable or a saved Wi-Fi network; a box that was
	// online waits out a router's restart.
	grace := lossGrace
	since := c.lostSince
	if !c.everOnline {
		grace = bootGrace
		if c.started.After(since) {
			since = c.started
		}
	}
	if !snap.Cable && len(snap.Saved) == 0 {
		grace = bareGrace
	}
	offlineSince, apSince, retryUntil, lastPortal := c.offlineSince, c.apSince, c.retryUntil, c.lastPortal
	used := lastPortal
	if c.lastSeen.After(used) {
		used = c.lastSeen
	}
	absentSince, everRadio, lastReset, restarts := c.absentSince, c.everRadio, c.lastReset, c.apRestarts
	c.mu.Unlock()
	if joined {
		slog.Info("a phone is on the box's network")
	}

	if box == nil {
		return
	}

	// While a phone sets the box up over Bluetooth, FTW joins the home
	// network itself, and a network that closes or a chip that restarts
	// would cost the phone its try. Nothing is opened, closed or restarted
	// until it is done. A network that is open stays, and is gone when FTW
	// joins the home's. Afterwards a box still without a network opens its
	// own at once: the other way in.
	if c.leaveToPhone() {
		return
	}

	switch snap.Radio {
	case radioAbsent:
		// The Wi-Fi chip was there and is gone: its driver has failed.
		if everRadio && now.Sub(absentSince) >= radioGone && now.Sub(lastReset) >= apUnused {
			c.reset(ctx, "the Wi-Fi device is gone")
		}
		return
	case radioAP:
		// Only a Core that answers as set up closes the network, and only
		// once the home network reaches the internet: a restart or a slow
		// answer during a first setup must not drop the phone.
		if online && internet && core == coreRunning {
			slog.Info("home network reached; closing the box's network", "via", snap.Uplinks[0].Kind)
			c.stopAP(ctx)
			return
		}
		if !internet && len(snap.Saved) > 0 &&
			now.Sub(apSince) >= apCycle && now.Sub(lastPortal) >= portalQuiet {
			// Every second time nobody came, restart the chip instead.
			if !used.After(apSince) && c.unused()%2 == 0 {
				c.reset(ctx, "nobody joined the box's network")
				return
			}
			slog.Info("trying the saved home network again", "networks", len(snap.Saved))
			c.stopAP(ctx)
			if err := c.net.ActivateSaved(ctx); err != nil {
				slog.Warn("saved network did not start", "err", err)
			}
			c.mu.Lock()
			c.retryUntil = now.Add(savedRetry)
			c.mu.Unlock()
			return
		}
		// Only the box's network lets anyone in: check that it does. With
		// a saved network the cycle above opens it again anyway.
		if online || len(snap.Saved) > 0 {
			return
		}
		quiet, from := apUnused, apSince
		if restarts >= 3 {
			quiet = apLater
		}
		if used.After(apSince) {
			quiet, from = apIdle, used
		}
		if now.Sub(from) < quiet {
			return
		}
		c.unused()
		c.reset(ctx, "nobody joined the box's network")
		return
	case radioIdle:
	case radioClient:
		// Joined, but with no address: as good as no network. A Wi-Fi
		// network without internet is kept: FTW reaches the home's
		// equipment through it.
		if online {
			return
		}
	default:
		return // no radio, or a connection is starting
	}
	if now.Before(retryUntil) {
		return
	}
	switch {
	case !online && now.Sub(since) >= grace:
		c.startAP(ctx, "no network")
	case online && core == coreSetup:
		// A new box on a cable still opens its network, so an owner whose
		// phone cannot resolve ftw.local can read the box's address there.
		c.startAP(ctx, "first setup")
	case online && !internet && now.Sub(offlineSince) >= noInternetGrace:
		// The cable gives an address but no internet: offer Wi-Fi instead.
		c.startAP(ctx, "no internet")
	}
}

// leaveToPhone reports whether a phone has the radio, and logs when that
// begins and ends.
func (c *Controller) leaveToPhone() bool {
	held := c.phoneSetup()
	c.mu.Lock()
	changed := held != c.held
	c.held = held
	c.mu.Unlock()
	switch {
	case changed && held:
		slog.Info("a phone is setting the box up over Bluetooth; leaving the Wi-Fi radio to it")
	case changed:
		slog.Info("the phone is done; the Wi-Fi radio is ours again")
	}
	return held
}

func (c *Controller) startAP(ctx context.Context, why string) {
	// The first network of each run goes up on a chip with new power. Right
	// after the box started, the network went up silent twice in four starts
	// on a Pi 4; after new power it never did (9 December 2026).
	c.mu.Lock()
	fresh := c.chipFresh
	c.mu.Unlock()
	if !fresh && c.resetRadio != nil {
		c.reset(ctx, "the first network goes up on a fresh chip")
		return
	}
	networks, err := c.net.Scan(ctx)
	if err != nil {
		slog.Warn("Wi-Fi scan failed", "err", err)
	}
	c.mu.Lock()
	if err == nil {
		c.networks = networks
	}
	box := *c.box
	c.mu.Unlock()
	if err := c.net.StartAP(ctx, box.SSID(), box.WifiPassword, c.apAddr); err != nil {
		slog.Error("the box's network did not start", "err", err)
		c.mu.Lock()
		c.startFails++
		fails := c.startFails
		c.mu.Unlock()
		if fails >= startTries {
			c.reset(ctx, "the box's network did not start")
		}
		return
	}
	clients := c.clients()
	c.mu.Lock()
	c.apSince = c.now()
	c.startFails = 0
	c.clientMark, c.clientInit = clients, true
	c.mu.Unlock()
	slog.Info("the box's network is open", "ssid", box.SSID(), "why", why, "networks", len(networks))
}

// unused counts one more time in a row the box's network went unused.
func (c *Controller) unused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.apRestarts++
	return c.apRestarts
}

// reset restarts the Wi-Fi chip with new power, then leaves the radio
// alone while it comes back; the steps after it open the box's network
// again, as after a power cut.
func (c *Controller) reset(ctx context.Context, why string) {
	if c.resetRadio == nil {
		return
	}
	slog.Warn("restarting the Wi-Fi chip", "why", why)
	c.mu.Lock()
	ap := c.snap.Radio == radioAP
	c.mu.Unlock()
	if ap {
		c.stopAP(ctx)
	}
	if err := c.resetRadio(ctx); err != nil {
		slog.Error("the Wi-Fi chip did not restart", "err", err)
	}
	now := c.now()
	c.mu.Lock()
	c.lastReset = now
	c.retryUntil = now.Add(radioBack)
	c.startFails = 0
	c.chipFresh = true
	c.mu.Unlock()
}

func (c *Controller) stopAP(ctx context.Context) {
	if err := c.net.StopAP(ctx); err != nil {
		slog.Warn("closing the box's network failed", "err", err)
	}
}

func (c *Controller) join(ctx context.Context, req joinRequest) {
	defer func() {
		c.mu.Lock()
		c.joining = false
		c.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return
	case <-time.After(joinDelay):
	}
	slog.Info("joining a home network", "ssid", req.ssid)
	c.stopAP(ctx)
	err := c.net.Join(ctx, req.ssid, req.psk, req.saeOnly)
	if err == nil {
		c.mu.Lock()
		c.lastError = ""
		c.lastPSK = ""
		c.mu.Unlock()
		slog.Info("joined the home network", "ssid", req.ssid)
		return
	}
	reason := reasonOther
	var je *JoinError
	if errors.As(err, &je) {
		reason = je.Reason
	}
	slog.Warn("could not join the home network", "ssid", req.ssid, "reason", reason, "err", err)
	c.mu.Lock()
	c.lastError = reason
	c.retryUntil = time.Time{}
	c.mu.Unlock()
	if c.box != nil {
		c.startAP(ctx, "join failed")
	}
}
