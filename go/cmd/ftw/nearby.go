package main

// Bluetooth setup (proposed, internal/nearby): a new box says over Bluetooth
// that it is here, and hands the phone beside it the pairing link its
// Settings page shows, so nobody opens the box's page first.
//
// Being beside a box stands in for owning it, so the box is findable only
// for a while: for nearbySetupTime after it is powered on, and for the same
// time after its first start, whichever lasts longer. A box left alone with
// no owner is not findable; switching it off and on makes it so again. The
// first-start time is kept across restarts, so a box that restarts while it
// is being set up does not go quiet.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/host"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/internal/cloudlink"
	"github.com/srcfl/ftw/go/internal/nearby"
	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

const (
	// nearbySetupTime is how long a box with no owner can be found over
	// Bluetooth after it is powered on, or after its first start.
	nearbySetupTime = 30 * time.Minute
	// nearbySetupLeftKey holds what is left of a new box's own setup time,
	// in seconds. It lives in the state store, so wiping the box's data
	// makes the box new in this sense too.
	nearbySetupLeftKey = "nearby/setup_left_v1"
	// nearbyKeepEvery is how often the time left is written down.
	nearbyKeepEvery = time.Minute
	// nearbyUplinkSteady is how long the FTW Cloud uplink must have stayed
	// up before a link is handed over: accepting the terms and showing a
	// code both change what the box tells FTW Cloud, and the service lets a
	// new phone in only by a code it has been told of.
	nearbyUplinkSteady = time.Second
	nearbyUplinkLook   = 200 * time.Millisecond
	// nearbyUplinkFirst is how long an ask waits for a linked box's uplink
	// before anything is accepted or shown: an uplink between two tries is
	// worth a moment, and one that is down is no reason to accept terms.
	nearbyUplinkFirst = 4 * time.Second
)

// nearbyStore is the part of the state store the setup time needs.
type nearbyStore interface {
	LoadConfig(key string) (string, bool)
	SaveConfig(key, value string) error
}

// nearbyEnroll is enrolment as the setup service uses it.
type nearbyEnroll interface {
	ClaimStatus() appenroll.ClaimStatus
	MintPairingCode(role string, ttl time.Duration) ([]byte, time.Time, error)
	EnrollmentURL(code []byte, lanHint string) (string, error)
}

// nearbyCloud is the FTW Cloud link as the setup service uses it.
type nearbyCloud interface {
	Status() cloudlink.Status
	Grant(cloudlink.GrantRequest) error
	TakesTun() bool
}

// nearbyBox is this box as the setup service sees it.
type nearbyBox struct {
	name   string
	enroll nearbyEnroll
	cloud  nearbyCloud
	// steady, look and first are nearbyUplinkSteady, nearbyUplinkLook and
	// nearbyUplinkFirst, or a test's own.
	steady, look, first time.Duration
}

// errNearbyNoCloud is a box that cannot reach FTW Cloud, which a phone pairs
// through.
var errNearbyNoCloud = errors.New("FTW Cloud is not reachable from this box")

// nearbyName names a box by the six characters the app names it by once
// paired: the start of its key's digest.
func nearbyName(boxKey []byte) string {
	sum := sha256.Sum256(boxKey)
	return "FTW-" + strings.ToUpper(hex.EncodeToString(sum[:3]))
}

func (b nearbyBox) Name() string { return b.name }

// New is ADR 0014's box with no owner: no house password and no agent,
// phone or watch, now or since its claim was last reset.
func (b nearbyBox) New() bool { return b.enroll.ClaimStatus().Owner == "" }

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
	tick := time.NewTicker(b.look)
	defer tick.Stop()
	var since time.Time
	for {
		if b.cloud.Status().Connected {
			if since.IsZero() {
				since = time.Now()
			}
			if time.Since(since) >= steady {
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

// nearbySetupLeft is how long the box may still be found: what is left of
// the time after power-on or of a new box's own time, whichever is longer.
func nearbySetupLeft(uptime, ownLeft time.Duration) time.Duration {
	return max(nearbySetupTime-uptime, ownLeft, 0)
}

// loadNearbyLeft is what is left of a new box's own setup time. A value
// nobody could have written reads as none.
func loadNearbyLeft(st nearbyStore) time.Duration {
	raw, ok := st.LoadConfig(nearbySetupLeftKey)
	if !ok {
		return 0
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds <= 0 {
		return 0
	}
	return min(time.Duration(seconds)*time.Second, nearbySetupTime)
}

func saveNearbyLeft(st nearbyStore, left time.Duration) {
	if err := st.SaveConfig(nearbySetupLeftKey, strconv.Itoa(int(max(left, 0)/time.Second))); err != nil {
		slog.Warn("nearby: could not keep the setup time left", "err", err)
	}
}

// spendNearbyTime writes down what is left of a new box's own setup time as
// it passes, so a restart does not hand the time back, and ends it at once
// when the box gets an owner.
func spendNearbyTime(ctx context.Context, st nearbyStore, box nearby.Box, left time.Duration, every time.Duration) {
	started := time.Now()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now := left - time.Since(started)
		if !box.New() {
			now = 0
		}
		saveNearbyLeft(st, now)
		if now <= 0 {
			return
		}
	}
}

// startNearby puts a new box on the air for its setup time. It does nothing
// on a box that cannot pair a phone through FTW Cloud, on one with no
// Bluetooth to speak of, and once the setup time has passed.
func startNearby(ctx context.Context, st nearbyStore, enroll *appenroll.Identity, link *cloudlink.Link, appLinkOn bool) {
	if st == nil || enroll == nil || link == nil || !appLinkOn || !link.Available() {
		return
	}
	radio := nearby.SystemRadio(slog.Default())
	if radio == nil {
		return
	}
	own := loadNearbyLeft(st)
	if enroll.Fresh() {
		own = nearbySetupTime
		saveNearbyLeft(st, own)
	}
	// An uptime nobody can read counts as long: the box is then findable
	// only on its own time.
	uptime := nearbySetupTime
	if seconds, err := host.UptimeWithContext(ctx); err == nil {
		uptime = time.Duration(seconds) * time.Second
	}
	left := nearbySetupLeft(uptime, own)
	if left <= 0 {
		return
	}
	box := nearbyBox{name: nearbyName(enroll.StaticKey().Public()), enroll: enroll, cloud: link,
		steady: nearbyUplinkSteady, look: nearbyUplinkLook, first: nearbyUplinkFirst}
	go nearby.Run(ctx, box, radio, time.Now().Add(left), slog.Default())
	if own > 0 {
		go spendNearbyTime(ctx, st, box, own, nearbyKeepEvery)
	}
}
