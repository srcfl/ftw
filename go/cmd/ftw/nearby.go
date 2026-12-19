package main

// Bluetooth setup (proposed, internal/nearby): a box says over Bluetooth
// that it is here. A new box hands the phone beside it the pairing link its
// Settings page shows, so nobody opens the box's page first. An owner's
// phone can send the box back to how it came, a factory reset.
//
// The service is on the air for as long as Core runs, whatever network the
// box has and whether or not it has an owner. What it does for whom is the
// desk's to decide: a pairing link only while the box has no owner, a reset
// only for a phone that proves it is an owner's.
//
// A new box with no network takes one from the phone beside it: the network
// iOS shares with the box, or one typed by hand. The box joins it through
// NetworkManager (internal/boxwifi), as the box image's network service
// does.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/internal/boxwifi"
	"github.com/srcfl/ftw/go/internal/cloudlink"
	"github.com/srcfl/ftw/go/internal/nearby"
	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

const (
	// nearbyUplinkSteady is how long the FTW Cloud uplink must have stayed
	// up before a link is handed over: accepting the terms and showing a
	// code both change what the box tells FTW Cloud, and the service lets a
	// new phone in only by a code it has been told of.
	nearbyUplinkSteady = time.Second
	nearbyUplinkLook   = 200 * time.Millisecond
	// nearbyUplinkFirst is how long an ask waits for a linked box's uplink
	// before anything is accepted or shown: an uplink between two tries is
	// worth a moment, and one that is down is no reason to accept terms.
	// The phone asks a moment after the box joined its network, and the
	// uplink needs a few seconds to come up on it.
	nearbyUplinkFirst = 8 * time.Second
)

// nearbyEnroll is enrolment as the setup service uses it.
type nearbyEnroll interface {
	ClaimStatus() appenroll.ClaimStatus
	MintPairingCode(role string, ttl time.Duration) ([]byte, time.Time, error)
	EnrollmentURL(code []byte, lanHint string) (string, error)
	OwnerSecret(appStatic []byte) ([]byte, bool)
}

// nearbyCloud is the FTW Cloud link as the setup service uses it.
type nearbyCloud interface {
	Status() cloudlink.Status
	// Redial ends the uplink's pause before its next dial.
	Redial()
	Grant(cloudlink.GrantRequest) error
	TakesTun() bool
}

// nearbyNet is the box's network as the setup service uses it.
type nearbyNet interface {
	Online() bool
	Down() bool
	Join(ctx context.Context, ssid, psk string, hidden, saeOnly bool) error
}

// nearbyBox is this box as the setup service sees it.
type nearbyBox struct {
	// key is the box's static public key, and name the six characters of
	// its digest the app names the box by.
	key    []byte
	name   string
	enroll nearbyEnroll
	cloud  nearbyCloud
	// reset carries out a factory reset.
	reset factoryReset
	// net joins the networks a phone gives, and says whether the box is
	// online. Nil on a box that cannot join one.
	net nearbyNet
	// steady, look and first are nearbyUplinkSteady, nearbyUplinkLook and
	// nearbyUplinkFirst, or a test's own.
	steady, look, first time.Duration
	// now is the clock awaitUplink measures steady by; nil is time.Now.
	now func() time.Time
}

// errNearbyNoCloud is a box that cannot reach FTW Cloud, which a phone pairs
// through; the phone is told so in its own word.
var errNearbyNoCloud = nearby.ErrNoCloud

// nearbyName names a box by the six characters the app names it by once
// paired: the start of its key's digest.
func nearbyName(boxKey []byte) string {
	sum := sha256.Sum256(boxKey)
	return "FTW-" + strings.ToUpper(hex.EncodeToString(sum[:3]))
}

func (b nearbyBox) Name() string { return b.name }

func (b nearbyBox) Key() []byte { return b.key }

// New is ADR 0014's box with no owner: no house password and no agent,
// phone or watch, now or since its claim was last reset.
func (b nearbyBox) New() bool { return b.enroll.ClaimStatus().Owner == "" }

// OwnerSecret is the secret the box shares with a phone paired as an owner.
func (b nearbyBox) OwnerSecret(phoneKey []byte) ([]byte, bool) {
	return b.enroll.OwnerSecret(phoneKey)
}

// FactoryReset makes the reset certain and returns the step that ends this
// run.
func (b nearbyBox) FactoryReset(ctx context.Context) (func(), error) {
	return b.reset.request(ctx, "an owner's phone over Bluetooth")
}

// Online is a box with a way out to the internet: the network says so, or
// FTW Cloud's uplink is up, which proves one. A box whose network is gone
// is not online whatever the uplink says: it takes the uplink up to a
// minute to notice, and a phone beside the box would be told the box is
// online and go on to pair with it, with no way to FTW Cloud.
func (b nearbyBox) Online() bool {
	if b.net != nil {
		if b.net.Online() {
			return true
		}
		if b.net.Down() {
			return false
		}
	}
	return b.cloud != nil && b.cloud.Status().Connected
}

// JoinWifi joins the network a phone gave, and says why not in the words
// the phone reads.
func (b nearbyBox) JoinWifi(ctx context.Context, w nearby.Wifi) error {
	if b.net == nil {
		return &nearby.JoinError{Reason: nearby.WifiFailed, Err: errors.New("this box cannot join a network here")}
	}
	err := b.net.Join(ctx, w.SSID, w.Password, w.Hidden, w.SAEOnly)
	if err == nil {
		// The uplink has been pausing ever longer between dials while the
		// box had no network. It has one now, and the phone asks for its
		// pairing link in a moment: dial at once.
		if b.cloud != nil {
			b.cloud.Redial()
		}
		return nil
	}
	reason := nearby.WifiFailed
	var je *boxwifi.JoinError
	if errors.As(err, &je) {
		switch je.Reason {
		case boxwifi.ReasonPassword:
			reason = nearby.WifiPassword
		case boxwifi.ReasonNotFound:
			reason = nearby.WifiNotFound
		case boxwifi.ReasonAddress:
			reason = nearby.WifiAddress
		}
	}
	return &nearby.JoinError{Reason: reason, Err: err}
}

// PairingLink makes an owner's pairing link, as the box's Settings page does
// for its QR: the FTW Cloud terms first, when they are not yet accepted,
// since pairing accepts them (docs/pairing.md) and the app says so under its
// Connect button; then a code, and the link that carries it. It returns once
// FTW Cloud has had a moment to hear of the code.
func (b nearbyBox) PairingLink(ctx context.Context) (string, error) {
	// A box that is linked and cannot reach FTW Cloud could not pair a
	// phone: it says so before the terms are accepted for nothing. A box
	// that is not linked yet links when it accepts them, below.
	if b.cloud.Status().Link == "on" {
		soon, done := context.WithTimeout(ctx, b.first)
		err := b.awaitUplink(soon, 0)
		done()
		if err != nil {
			return "", err
		}
	}
	if !b.cloud.Status().CloudTermsAccepted {
		err := b.cloud.Grant(cloudlink.GrantRequest{
			Scopes: protocol.CloudScopes, Policy: cloudwire.CloudTermsPolicy, By: "nearby",
		})
		if err != nil {
			return "", err
		}
	}
	// A phone reaches the box through FTW Cloud's tunnel and nothing else.
	if !b.cloud.TakesTun() {
		return "", errors.New("this box does not take phones through FTW Cloud")
	}
	code, _, err := b.enroll.MintPairingCode(apiauth.RoleOwner, appenroll.PairingTTL)
	if err != nil {
		return "", err
	}
	// No LAN hint: nothing over Bluetooth says which network the phone is
	// on, and the hint is advisory.
	link, err := b.enroll.EnrollmentURL(code, "")
	if err != nil {
		return "", err
	}
	// Only a link that names the home tells a new phone where to dial.
	if !strings.HasPrefix(link, appenroll.PayloadOrigin+appenroll.PayloadPath+"#"+appenroll.PayloadVersionHome+".") {
		return "", errors.New("the box is not linked to FTW Cloud, so a phone could not reach it")
	}
	if err := b.awaitUplink(ctx, b.steady); err != nil {
		return "", err
	}
	return link, nil
}

// awaitUplink waits until the uplink to FTW Cloud has stayed up for steady,
// or ctx ends: a box with no way out makes no promise a phone cannot keep.
func (b nearbyBox) awaitUplink(ctx context.Context, steady time.Duration) error {
	now := b.now
	if now == nil {
		now = time.Now
	}
	tick := time.NewTicker(b.look)
	defer tick.Stop()
	var since time.Time
	for {
		if b.cloud.Status().Connected {
			if since.IsZero() {
				since = now()
			}
			if now().Sub(since) >= steady {
				return nil
			}
		} else {
			since = time.Time{}
		}
		select {
		case <-ctx.Done():
			return errNearbyNoCloud
		case <-tick.C:
		}
	}
}

// nearbyAlwaysOn names the setting that keeps Bluetooth setup on the air
// for as long as Core runs, in place of the minute and a half after it
// starts: for a test box, which the agents that test against it must reach
// at any hour. scripts/testbox.sh install sets it; a box in a home never
// has it.
const nearbyAlwaysOn = "FTW_NEARBY_ALWAYS_ON"

// nearbyOwnsBluetoothVar names the setting that says this computer's
// Bluetooth is the box's alone, so a new box forgets every Bluetooth bond
// the computer holds (nearby.BlueZ.OwnsBluetooth). deploy/balena sets it:
// balenaOS runs the box and nothing else, and its BlueZ cannot be told to
// let a phone pair anew. A computer its owner also uses never has it.
const nearbyOwnsBluetoothVar = "FTW_NEARBY_OWNS_BLUETOOTH"

// nearbySetupLockVar names a file the box creates while a phone sets it up
// and removes when that is over. deploy/balena points it at balena's update
// lock (/tmp/balena/updates.lock): while the file is there balena's
// supervisor neither restarts the box's service nor reboots the computer.
// It did both ten seconds after a new box first got a network, in the
// middle of its first setup (a Raspberry Pi 4, 15 December 2026). Not set,
// nothing is held back.
const nearbySetupLockVar = "FTW_SETUP_LOCK"

// nearbySetupLock is what nearby.Run tells of a setup, or nil with no file named.
func nearbySetupLock(getenv func(string) string, log *slog.Logger) func(bool) {
	path := strings.TrimSpace(getenv(nearbySetupLockVar))
	if path == "" {
		return nil
	}
	lock := &setupLock{path: path, log: log}
	lock.clearStale()
	return lock.hold
}

// nearbyClearedFile is the mark, beside config.yaml, that the box has
// forgotten the computer's earlier Bluetooth bonds in this life
// (nearby.BlueZ.Cleared). A factory reset removes it with the rest.
const nearbyClearedFile = "bluetooth-cleared"

func nearbyOwnsBluetooth(getenv func(string) string) bool {
	on, err := strconv.ParseBool(strings.TrimSpace(getenv(nearbyOwnsBluetoothVar)))
	return err == nil && on
}

// nearbyAwake is how long Bluetooth setup stays on the air with no phone
// there: nearby.Awake, or for ever where nearbyAlwaysOn says so.
func nearbyAwake(getenv func(string) string) time.Duration {
	if on, err := strconv.ParseBool(strings.TrimSpace(getenv(nearbyAlwaysOn))); err == nil && on {
		return 0
	}
	return nearby.Awake
}

// startNearby puts the box on the air as Core starts: for a minute and a
// half with no phone there, and for as long as one is. It does nothing on a
// box that cannot pair a phone through FTW Cloud, or on a computer whose
// Bluetooth Core cannot speak to.
func startNearby(ctx context.Context, enroll *appenroll.Identity, link *cloudlink.Link, appLinkOn bool, reset factoryReset) {
	if enroll == nil || link == nil || !appLinkOn || !link.Available() {
		return
	}
	radio := nearby.SystemRadio(slog.Default(), nearbyOwnsBluetooth(os.Getenv), filepath.Join(reset.dir, nearbyClearedFile))
	if radio == nil {
		return
	}
	key := enroll.StaticKey().Public()
	reset.cloud = link
	box := nearbyBox{key: key, name: nearbyName(key), enroll: enroll, cloud: link, reset: reset, net: boxwifi.System(),
		steady: nearbyUplinkSteady, look: nearbyUplinkLook, first: nearbyUplinkFirst}
	go nearby.Run(ctx, box, radio, slog.Default(), nearbyAwake(os.Getenv), nearbySetupLock(os.Getenv, slog.Default()))
}
