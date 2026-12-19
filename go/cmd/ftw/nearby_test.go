package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/internal/boxwifi"
	"github.com/srcfl/ftw/go/internal/cloudlink"
	"github.com/srcfl/ftw/go/internal/nearby"
	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// nearbyTestCloud is FTW Cloud's link as a test sets it.
type nearbyTestCloud struct {
	mu       sync.Mutex
	accepted bool
	tun      bool
	// linked says the box holds a link to FTW Cloud before it is asked.
	linked    bool
	connected func() bool
	grantErr  error
	grants    []cloudlink.GrantRequest
	redials   int
}

func (c *nearbyTestCloud) Redial() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.redials++
}

func (c *nearbyTestCloud) Status() cloudlink.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := cloudlink.Status{CloudTermsAccepted: c.accepted, Connected: c.connected != nil && c.connected(), Link: "off"}
	if c.linked || c.accepted {
		st.Link = "on"
	}
	return st
}

func (c *nearbyTestCloud) Grant(req cloudlink.GrantRequest) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.grants = append(c.grants, req)
	if c.grantErr != nil {
		return c.grantErr
	}
	c.accepted = true
	return nil
}

func (c *nearbyTestCloud) TakesTun() bool { return c.tun }

// nearbyTestBox is a new box linked to FTW Cloud, with real enrolment.
func nearbyTestBox(t *testing.T, cloud *nearbyTestCloud, linked bool) (nearbyBox, *appenroll.Identity) {
	t.Helper()
	enroll, err := appenroll.LoadOrCreate(filepath.Join(t.TempDir(), "nova.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := enroll.SetUpClaim(appenroll.ClaimSource{}); err != nil {
		t.Fatal(err)
	}
	if linked {
		home := cloudwire.HomeID([]byte("a cloud key's public point"))
		enroll.SetHome(func() string { return home })
	}
	key := enroll.StaticKey().Public()
	return nearbyBox{key: key, name: nearbyName(key), enroll: enroll, cloud: cloud,
		steady: 30 * time.Millisecond, look: 5 * time.Millisecond, first: 40 * time.Millisecond}, enroll
}

func up() bool { return true }

// Bluetooth setup is on the air for a minute and a half after Core starts.
// Only a box told so, a test box, keeps it on.
func TestNearbyStaysOnTheAirOnlyWhereTheSettingSaysSo(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"": nearby.Awake, "0": nearby.Awake, "false": nearby.Awake, "yes please": nearby.Awake,
		"1": 0, "true": 0, " TRUE ": 0,
	} {
		asked := ""
		got := nearbyAwake(func(name string) string {
			asked = name
			return value
		})
		if got != want {
			t.Errorf("%s=%q: awake %s, want %s", nearbyAlwaysOn, value, got, want)
		}
		if asked != "FTW_NEARBY_ALWAYS_ON" {
			t.Errorf("read %q", asked)
		}
	}
	if nearby.Awake != 90*time.Second {
		t.Errorf("awake for %s, want a minute and a half", nearby.Awake)
	}
}

// Only a computer told so gives a new box the whole of its Bluetooth.
func TestNearbyOwnsBluetoothOnlyWhereTheSettingSaysSo(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "no thanks": false, "1": true, "true": true, " True ": true} {
		asked := ""
		got := nearbyOwnsBluetooth(func(name string) string {
			asked = name
			return value
		})
		if got != want || asked != "FTW_NEARBY_OWNS_BLUETOOTH" {
			t.Errorf("%q: %v (read %q), want %v", value, got, asked, want)
		}
	}
}

func TestNearbyNameIsTheAppsNameForTheBox(t *testing.T) {
	// The app names a paired box by the first three bytes of its key's
	// SHA-256, in capitals (SiteList.fingerprint in srcfl/ftw-app).
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	if got := nearbyName(key); got != "FTW-AE216C" {
		t.Fatalf("%q", got)
	}
}

func TestNearbyLinkAcceptsTheTermsThenShowsAnOwnersCode(t *testing.T) {
	cloud := &nearbyTestCloud{tun: true, connected: up}
	box, enroll := nearbyTestBox(t, cloud, true)
	if !box.New() {
		t.Fatal("a box nobody paired is not new")
	}
	link, err := box.PairingLink(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The terms, as the box's page accepts them before its first code.
	if len(cloud.grants) != 1 || cloud.grants[0].Policy != cloudwire.CloudTermsPolicy ||
		!slices.Equal(cloud.grants[0].Scopes, protocol.CloudScopes) || cloud.grants[0].By != "nearby" {
		t.Fatalf("grants %+v", cloud.grants)
	}
	// The link is the one a QR would carry: v3, this box's key, and the
	// code FTW Cloud's roster now lists.
	const prefix = "https://app.ftw.energy/p#v3."
	if !strings.HasPrefix(link, prefix) {
		t.Fatalf("link %q", link)
	}
	parts := strings.Split(strings.TrimPrefix(link, prefix), ".")
	if len(parts) != 5 {
		t.Fatalf("%d segments after the version", len(parts))
	}
	code, expires, pending := enroll.PendingCode()
	if !pending || parts[1] != base64.RawURLEncoding.EncodeToString(code) {
		t.Fatal("the link does not carry the code the box is waiting for")
	}
	if parts[0] != base64.RawURLEncoding.EncodeToString(enroll.StaticKey().Public()) {
		t.Fatal("the link does not name this box's key")
	}
	if left := time.Until(expires); left > appenroll.PairingTTL || left < appenroll.PairingTTL-time.Minute {
		t.Fatalf("the code lives %s", left)
	}

	// Terms already accepted: the next ask grants nothing again.
	if _, err := box.PairingLink(context.Background()); err != nil || len(cloud.grants) != 1 {
		t.Fatalf("second link: %v, %d grants", err, len(cloud.grants))
	}
}

func TestNearbyLinkIsRefusedWhereAPhoneCouldNotUseIt(t *testing.T) {
	// The terms cannot be saved: no code is shown.
	cloud := &nearbyTestCloud{tun: true, connected: up, grantErr: errors.New("disk full")}
	box, enroll := nearbyTestBox(t, cloud, true)
	if _, err := box.PairingLink(context.Background()); err == nil {
		t.Fatal("a link without the terms")
	}
	if _, _, pending := enroll.PendingCode(); pending {
		t.Fatal("a code was shown without the terms")
	}

	// The box takes no phones through FTW Cloud.
	cloud = &nearbyTestCloud{accepted: true, connected: up}
	box, enroll = nearbyTestBox(t, cloud, true)
	if _, err := box.PairingLink(context.Background()); err == nil {
		t.Fatal("a link from a box that takes no phones")
	}
	if _, _, pending := enroll.PendingCode(); pending {
		t.Fatal("a code was shown by a box that takes no phones")
	}

	// The box is not linked: its link would not say where to dial.
	cloud = &nearbyTestCloud{accepted: true, tun: true, connected: up}
	box, _ = nearbyTestBox(t, cloud, false)
	if _, err := box.PairingLink(context.Background()); err == nil || !strings.Contains(err.Error(), "not linked") {
		t.Fatalf("an unlinked box: %v", err)
	}

	// A linked box that cannot reach FTW Cloud says so before it accepts
	// the terms or shows a code: neither would be of use.
	cloud = &nearbyTestCloud{linked: true, tun: true}
	box, enroll = nearbyTestBox(t, cloud, true)
	if _, err := box.PairingLink(context.Background()); !errors.Is(err, errNearbyNoCloud) {
		t.Fatalf("a linked box with no uplink: %v", err)
	}
	if _, _, pending := enroll.PendingCode(); pending || len(cloud.grants) != 0 {
		t.Fatalf("with no uplink: code shown %v, %d grants", pending, len(cloud.grants))
	}

	// A box not linked before links when it accepts the terms; if FTW
	// Cloud then stays out of reach, the ask ends with its patience.
	cloud = &nearbyTestCloud{tun: true}
	box, _ = nearbyTestBox(t, cloud, true)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, err := box.PairingLink(ctx); !errors.Is(err, errNearbyNoCloud) {
		t.Fatalf("no uplink after the terms: %v", err)
	}
	if len(cloud.grants) != 1 {
		t.Fatalf("%d grants", len(cloud.grants))
	}
}

func TestNearbyLinkWaitsForAnUplinkThatStaysUp(t *testing.T) {
	// The uplink drops once, as it does when the terms change what the box
	// says of itself: the link waits for it to come back and stay. The box's
	// clock moves one look at each look, so a runner that is slow to wake
	// the loop does not make the uplink seem to have stayed up longer.
	var mu sync.Mutex
	looks := 0
	clock := time.Unix(0, 0)
	box, _ := nearbyTestBox(t, nil, true)
	cloud := &nearbyTestCloud{accepted: true, tun: true, connected: func() bool {
		mu.Lock()
		defer mu.Unlock()
		looks++
		clock = clock.Add(box.look)
		return looks != 3
	}}
	box.cloud = cloud
	box.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	if _, err := box.PairingLink(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	// Two looks before the drop (the first wait, and the terms), the drop,
	// then the look it came back on and one look each until it has stayed
	// up for steady.
	if want := 4 + int(box.steady/box.look); looks != want {
		t.Fatalf("looked %d times, want %d: the drop was not waited out", looks, want)
	}
}

func TestNearbyBoxWithAnOwnerIsNotNew(t *testing.T) {
	for owner, isNew := range map[string]bool{
		"": true, appenroll.ClaimOwnerDevice: false, appenroll.ClaimOwnerPassword: false,
	} {
		box := nearbyBox{enroll: nearbyOwner(owner)}
		if box.New() != isNew {
			t.Errorf("owner %q: new %v", owner, box.New())
		}
	}
}

// nearbyOwner is enrolment that only says who owns the box.
type nearbyOwner string

func (o nearbyOwner) ClaimStatus() appenroll.ClaimStatus {
	return appenroll.ClaimStatus{Owner: string(o)}
}

func (nearbyOwner) MintPairingCode(string, time.Duration) ([]byte, time.Time, error) {
	return nil, time.Time{}, errors.New("not in this test")
}

func (nearbyOwner) EnrollmentURL([]byte, string) (string, error) {
	return "", errors.New("not in this test")
}

func (nearbyOwner) OwnerSecret([]byte) ([]byte, bool) { return nil, false }

// nearbyMinted is enrolment that records what it was asked to mint.
type nearbyMinted struct {
	role string
	ttl  time.Duration
	hint string
}

func (*nearbyMinted) ClaimStatus() appenroll.ClaimStatus { return appenroll.ClaimStatus{} }

func (m *nearbyMinted) MintPairingCode(role string, ttl time.Duration) ([]byte, time.Time, error) {
	m.role, m.ttl = role, ttl
	return make([]byte, appenroll.PairingCodeBytes), time.Now().Add(ttl), nil
}

func (m *nearbyMinted) EnrollmentURL(_ []byte, lanHint string) (string, error) {
	m.hint = lanHint
	return "https://app.ftw.energy/p#v3.a.b.c.d.e", nil
}

func (*nearbyMinted) OwnerSecret([]byte) ([]byte, bool) { return nil, false }

func TestNearbyCodeIsTheOwnersCodeOfTheBoxsPage(t *testing.T) {
	// No wider and no longer lived than the QR's, and with no guess at
	// which network the phone is on.
	minted := &nearbyMinted{hint: "unset"}
	box := nearbyBox{enroll: minted, cloud: &nearbyTestCloud{accepted: true, tun: true, connected: up},
		steady: time.Millisecond, look: time.Millisecond, first: time.Second}
	if _, err := box.PairingLink(context.Background()); err != nil {
		t.Fatal(err)
	}
	if minted.role != apiauth.RoleOwner || minted.ttl != appenroll.PairingTTL || minted.hint != "" {
		t.Fatalf("role %q, life %s, hint %q", minted.role, minted.ttl, minted.hint)
	}
}

// The whole of a reset, with real enrolment: a phone pairs as the box's
// owner, proves it over the setup service's desk, and the box is certain to
// start as new. A phone that never paired gets nowhere.
func TestNearbyResetIsForAnOwnersPhoneAndEndsTheRun(t *testing.T) {
	cloud := &nearbyTestCloud{accepted: true, tun: true, connected: up}
	box, enroll := nearbyTestBox(t, cloud, true)
	dir := t.TempDir()
	restarted := 0
	box.reset = factoryReset{dir: dir, native: true, restart: func() { restarted++ }}

	owner, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := enroll.MintPairingCode(apiauth.RoleOwner, appenroll.PairingTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enroll.Authorise(owner.PublicKey().Bytes(), code); err != nil {
		t.Fatal(err)
	}
	if box.New() {
		t.Fatal("a box with a paired phone is still new")
	}

	desk := nearby.NewDesk(box, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	proof := func(phone *ecdh.PrivateKey) []byte {
		t.Helper()
		challenge, _ := desk.Control(ctx, []byte{nearby.Version, 1})
		if len(challenge) != 1+nearby.NonceBytes {
			t.Fatalf("challenge %x", challenge)
		}
		boxKey, err := ecdh.X25519().NewPublicKey(box.Key())
		if err != nil {
			t.Fatal(err)
		}
		shared, err := phone.ECDH(boxKey)
		if err != nil {
			t.Fatal(err)
		}
		tag, err := nearby.ResetTag(shared, challenge[1:], phone.PublicKey().Bytes(), box.Key())
		if err != nil {
			t.Fatal(err)
		}
		return append(append([]byte{nearby.Version, 2}, phone.PublicKey().Bytes()...), tag...)
	}

	stranger, _ := ecdh.X25519().GenerateKey(rand.Reader)
	if reply, after := desk.Control(ctx, proof(stranger)); string(reply[1:]) != nearby.ReasonDenied || after != nil {
		t.Fatalf("a stranger's reset: %x", reply)
	}
	if _, err := os.Stat(filepath.Join(dir, factoryResetMarker)); err == nil {
		t.Fatal("a stranger's ask left the reset marker")
	}

	reply, after := desk.Control(ctx, proof(owner))
	if !bytes.Equal(reply, nearby.Done()) || after == nil {
		t.Fatalf("the owner's reset: %x", reply)
	}
	if _, err := os.Stat(filepath.Join(dir, factoryResetMarker)); err != nil {
		t.Fatalf("no reset marker: %v", err)
	}
	if restarted != 0 {
		t.Fatal("the run ended before the reply left")
	}
	after()
	if restarted != 1 {
		t.Fatalf("restarted %d times", restarted)
	}
}

// nearbyTestNet is the box's network as a test sets it.
type nearbyTestNet struct {
	online bool
	down   bool
	err    error
	joined []string
}

func (n *nearbyTestNet) Online() bool { return n.online }
func (n *nearbyTestNet) Down() bool   { return n.down }

func (n *nearbyTestNet) Join(_ context.Context, ssid, _ string, _, _ bool) error {
	n.joined = append(n.joined, ssid)
	return n.err
}

func TestNearbyBoxIsOnlineByFTWCloudOrItsNetwork(t *testing.T) {
	cloud := &nearbyTestCloud{tun: true}
	box, _ := nearbyTestBox(t, cloud, false)
	if box.Online() {
		t.Fatal("online with no network and no uplink")
	}
	net := &nearbyTestNet{}
	box.net = net
	if box.Online() {
		t.Fatal("online with a network that says it is not")
	}
	net.online = true
	if !box.Online() {
		t.Fatal("offline with a network that says it is online")
	}
	// An uplink to FTW Cloud proves a way out where the network is not
	// sure of one.
	net.online = false
	cloud.connected = up
	if !box.Online() {
		t.Fatal("offline with FTW Cloud's uplink up")
	}
	// A network that is gone is no way out: the uplink has not noticed yet.
	net.down = true
	if box.Online() {
		t.Fatal("online with no network at all, on the word of an uplink that is late")
	}
}

func TestNearbyJoinSaysWhyInThePhonesWords(t *testing.T) {
	cloud := &nearbyTestCloud{tun: true}
	box, _ := nearbyTestBox(t, cloud, false)
	w := nearby.Wifi{SSID: "Fjord", Password: "correct horse"}
	var je *nearby.JoinError
	if err := box.JoinWifi(context.Background(), w); !errors.As(err, &je) || je.Reason != nearby.WifiFailed {
		t.Fatalf("a box that cannot join: %v", err)
	}
	for reason, want := range map[string]string{
		boxwifi.ReasonPassword: nearby.WifiPassword,
		boxwifi.ReasonNotFound: nearby.WifiNotFound,
		boxwifi.ReasonAddress:  nearby.WifiAddress,
		boxwifi.ReasonFailed:   nearby.WifiFailed,
	} {
		net := &nearbyTestNet{err: &boxwifi.JoinError{Reason: reason}}
		box.net = net
		err := box.JoinWifi(context.Background(), w)
		if !errors.As(err, &je) || je.Reason != want || !slices.Equal(net.joined, []string{"Fjord"}) {
			t.Fatalf("%s: %v, joined %v", reason, err, net.joined)
		}
	}
	// No join yet, so nothing told the uplink to dial.
	if cloud.redials != 0 {
		t.Fatalf("the uplink was told to dial %d times after joins that failed", cloud.redials)
	}
	net := &nearbyTestNet{}
	box.net = net
	if err := box.JoinWifi(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	// On its new network the box dials FTW Cloud at once: the phone asks
	// for its pairing link in a moment.
	if cloud.redials != 1 {
		t.Fatalf("the uplink was told to dial %d times after the join, want once", cloud.redials)
	}
}
