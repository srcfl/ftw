package main

import (
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/internal/cloudlink"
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

// nearbyTestStore is the state store's key and value, in memory.
type nearbyTestStore struct {
	mu     sync.Mutex
	values map[string]string
	writes []string
}

func (s *nearbyTestStore) LoadConfig(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.values[key]
	return v, ok
}

func (s *nearbyTestStore) SaveConfig(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	s.writes = append(s.writes, value)
	return nil
}

func (s *nearbyTestStore) written() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.writes)
}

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
	return nearbyBox{name: nearbyName(enroll.StaticKey().Public()), enroll: enroll, cloud: cloud,
		steady: 30 * time.Millisecond, look: 5 * time.Millisecond, first: 40 * time.Millisecond}, enroll
}

func up() bool { return true }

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
	// says of itself: the link waits for it to come back and stay.
	var mu sync.Mutex
	looks := 0
	cloud := &nearbyTestCloud{accepted: true, tun: true, connected: func() bool {
		mu.Lock()
		defer mu.Unlock()
		looks++
		return looks != 3
	}}
	box, _ := nearbyTestBox(t, cloud, true)
	started := time.Now()
	if _, err := box.PairingLink(context.Background()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took < box.steady {
		t.Fatalf("handed over after %s, before the uplink had stayed up for %s", took, box.steady)
	}
	mu.Lock()
	defer mu.Unlock()
	if looks < 6 {
		t.Fatalf("looked %d times: the drop was not waited out", looks)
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

func TestNearbySetupTimeIsPowerOnOrTheBoxsOwnWhicheverIsLonger(t *testing.T) {
	m := time.Minute
	for _, c := range []struct{ uptime, own, want time.Duration }{
		{0, 0, 30 * m},                  // just powered on
		{10 * m, 0, 20 * m},             // ten minutes in
		{2 * time.Hour, 0, 0},           // long running, long installed: not findable
		{2 * time.Hour, 12 * m, 12 * m}, // installed a while ago on a host that was already up
		{5 * m, 12 * m, 25 * m},
		{45 * m, -m, 0},
	} {
		if got := nearbySetupLeft(c.uptime, c.own); got != c.want {
			t.Errorf("uptime %s, own %s: %s, want %s", c.uptime, c.own, got, c.want)
		}
	}
}

func TestNearbySetupTimeIsKeptAndRead(t *testing.T) {
	st := &nearbyTestStore{}
	if got := loadNearbyLeft(st); got != 0 {
		t.Fatalf("nothing kept reads as %s", got)
	}
	saveNearbyLeft(st, 17*time.Minute+30*time.Second)
	if got := loadNearbyLeft(st); got != 17*time.Minute+30*time.Second {
		t.Fatalf("%s", got)
	}
	// Nothing reads as more than the setup time, and nonsense reads as none.
	for raw, want := range map[string]time.Duration{
		"999999": nearbySetupTime, "-5": 0, "soon": 0, "": 0, "0": 0,
	} {
		st.values[nearbySetupLeftKey] = raw
		if got := loadNearbyLeft(st); got != want {
			t.Errorf("%q: %s, want %s", raw, got, want)
		}
	}
	saveNearbyLeft(st, -time.Minute)
	if st.values[nearbySetupLeftKey] != "0" {
		t.Fatalf("time below none kept as %q", st.values[nearbySetupLeftKey])
	}
}

func TestNearbySetupTimeIsSpentAsItPassesAndEndsWithAnOwner(t *testing.T) {
	// Time passes: what is left goes down to none, and the writing stops.
	st := &nearbyTestStore{}
	done := make(chan struct{})
	go func() {
		spendNearbyTime(context.Background(), st, nearbyBox{enroll: nearbyOwner("")}, 2*time.Second, 400*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the setup time never ran out")
	}
	writes := st.written()
	if len(writes) < 3 || writes[len(writes)-1] != "0" {
		t.Fatalf("kept %v", writes)
	}
	for i := 1; i < len(writes); i++ {
		if len(writes[i]) > len(writes[i-1]) || (len(writes[i]) == len(writes[i-1]) && writes[i] > writes[i-1]) {
			t.Fatalf("the time left went up: %v", writes)
		}
	}

	// An owner arrives: the rest of the time is given up at the next look.
	st = &nearbyTestStore{}
	done = make(chan struct{})
	go func() {
		spendNearbyTime(context.Background(), st, nearbyBox{enroll: nearbyOwner(appenroll.ClaimOwnerDevice)}, time.Hour, 20*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("an owned box kept its setup time")
	}
	if writes := st.written(); len(writes) != 1 || writes[0] != "0" {
		t.Fatalf("kept %v", writes)
	}
}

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
