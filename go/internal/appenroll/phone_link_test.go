package appenroll

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
)

// linkCode reads the pairing code out of a v3 link and checks its shape.
func linkCode(t *testing.T, url string) []byte {
	t.Helper()
	before, fragment, _ := strings.Cut(url, "#")
	if before != PayloadOrigin+PayloadPath {
		t.Fatalf("link %q", url)
	}
	parts := strings.Split(fragment, ".")
	if len(parts) != 6 || parts[0] != PayloadVersionHome || string(mustDecode(t, parts[5])) != testHome {
		t.Fatalf("not a v3 link for the home: %q", url)
	}
	if hint := mustDecode(t, parts[3]); len(hint) != 0 {
		t.Fatalf("the link names a LAN address: %q", hint)
	}
	return mustDecode(t, parts[2])
}

// An assistant's link is an owner's QR code that lives five minutes, enters
// FTW Cloud's roster as any QR code does, works once and lists the phone as
// added by the assistant, also after a restart.
func TestAPhoneLinkPairsTheFirstOwnerOnce(t *testing.T) {
	id, keyPath := newIdentity(t)
	id.SetHome(func() string { return testHome })
	now := time.Now()
	id.now = func() time.Time { return now }

	url, expires, err := id.MintPhoneLink()
	if err != nil {
		t.Fatal(err)
	}
	if !expires.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("expires %v, want five minutes on", expires)
	}
	code := linkCode(t, url)
	pending, _, ok := id.PendingCode()
	if !ok || !bytes.Equal(pending, code) {
		t.Fatal("the link's code is not the one FTW Cloud's roster lists")
	}

	phone := appKey(t)
	grant, err := id.Authorise(phone, code)
	if err != nil || grant.Role != apiauth.RoleOwner {
		t.Fatalf("redeemed as %+v: %v", grant, err)
	}
	if _, err := id.Authorise(appKey(t), code); !errors.Is(err, ErrBadPairing) {
		t.Fatalf("a second phone with the same link: %v", err)
	}

	again, err := LoadOrCreate(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	devices := again.Devices()
	if len(devices) != 1 || devices[0].Via != ViaAssistant || devices[0].Role != apiauth.RoleOwner {
		t.Fatalf("after a restart the box lists %+v", devices)
	}
}

// The link stops working after five minutes, like any expired code.
func TestAPhoneLinkEndsAfterFiveMinutes(t *testing.T) {
	id, _ := newIdentity(t)
	id.SetHome(func() string { return testHome })
	now := time.Now()
	id.now = func() time.Time { return now }
	url, _, err := id.MintPhoneLink()
	if err != nil {
		t.Fatal(err)
	}
	id.now = func() time.Time { return now.Add(PhoneLinkTTL) }
	if _, err := id.Authorise(appKey(t), linkCode(t, url)); !errors.Is(err, ErrBadPairing) {
		t.Fatalf("a link at five minutes: %v", err)
	}
}

// One slot: the page's next code replaces the link, and the link replaced
// the page's code before it.
func TestAPhoneLinkSharesTheOneSlot(t *testing.T) {
	id, _ := newIdentity(t)
	id.SetHome(func() string { return testHome })
	page, _, err := id.MintPairingCodeVia(apiauth.RoleOwner, PairingTTL, ViaPage)
	if err != nil {
		t.Fatal(err)
	}
	url, _, err := id.MintPhoneLink()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := id.Authorise(appKey(t), page); !errors.Is(err, ErrBadPairing) {
		t.Fatalf("the page's code outlived the link: %v", err)
	}
	if _, _, err := id.MintPairingCodeVia(apiauth.RoleOwner, PairingTTL, ViaPage); err != nil {
		t.Fatal(err)
	}
	if _, err := id.Authorise(appKey(t), linkCode(t, url)); !errors.Is(err, ErrBadPairing) {
		t.Fatalf("the link outlived the page's next code: %v", err)
	}
}

// Only the first phone comes by chat. An owner or a viewer counts as a
// phone; an agent does not. A refused link leaves the page's code alone.
func TestAPhoneLinkOnlyForTheFirstPhone(t *testing.T) {
	id, _ := newIdentity(t)
	id.SetHome(func() string { return testHome })
	id.authorised["agent-key"] = &appMeta{role: apiauth.RoleAgent, epoch: firstEpoch, agent: &agentMeta{}}
	if _, _, err := id.MintPhoneLink(); err != nil {
		t.Fatalf("a box with only an agent: %v", err)
	}

	for _, role := range []string{apiauth.RoleOwner, apiauth.RoleViewer} {
		id, _ := newIdentity(t)
		id.SetHome(func() string { return testHome })
		code, _, _ := id.MintPairingCode(apiauth.RoleOwner, PairingTTL)
		key := appKey(t)
		if _, err := id.Authorise(key, code); err != nil {
			t.Fatal(err)
		}
		if role == apiauth.RoleViewer {
			// The owner leaves at the box; its guest stays.
			guest, _, _ := id.MintPairingCode(apiauth.RoleViewer, InviteTTL)
			if _, err := id.Authorise(appKey(t), guest); err != nil {
				t.Fatal(err)
			}
			if _, err := id.Revoke(deviceIDOf(key), AtTheBox); err != nil {
				t.Fatal(err)
			}
		}
		page, _, _ := id.MintPairingCodeVia(apiauth.RoleViewer, InviteTTL, ViaPage)
		if _, _, err := id.MintPhoneLink(); !errors.Is(err, ErrPhonePaired) {
			t.Fatalf("with a paired %s: %v", role, err)
		}
		if pending, _, ok := id.PendingCode(); !ok || !bytes.Equal(pending, page) {
			t.Fatalf("a refused link took the page's code (%s)", role)
		}
	}
}

// Without a home at FTW Cloud the link would be v2, which the iPhone
// refuses. The box says so and leaves the page's code alone.
func TestAPhoneLinkNeedsACloudHome(t *testing.T) {
	id, _ := newIdentity(t)
	page, _, _ := id.MintPairingCode(apiauth.RoleOwner, PairingTTL)
	for _, home := range []func() string{nil, func() string { return "" }, func() string { return "not a home" }} {
		id.SetHome(home)
		if _, _, err := id.MintPhoneLink(); !errors.Is(err, ErrNoCloudHome) {
			t.Fatalf("without a home: %v", err)
		}
	}
	if pending, _, ok := id.PendingCode(); !ok || !bytes.Equal(pending, page) {
		t.Fatal("a refused link took the page's code")
	}
}

// A code says where it came from, and the phone that spends it keeps that.
// A box code typed in keeps its door when the box trades it for a QR token.
// A phone paired before the box kept it has none.
func TestAPhoneKeepsHowItJoined(t *testing.T) {
	id, keyPath := newIdentity(t)
	code, _, _ := id.MintPairingCodeVia(apiauth.RoleOwner, PairingTTL, ViaPage)
	if _, err := id.Authorise(appKey(t), code); err != nil {
		t.Fatal(err)
	}
	invite, _, _ := id.MintPairingCodeVia(apiauth.RoleViewer, InviteTTL, ViaApp)
	if _, err := id.Authorise(appKey(t), invite); err != nil {
		t.Fatal(err)
	}
	spoken, _, _ := id.MintSpokenCodeVia(apiauth.RoleViewer, ViaPage)
	token, _, err := id.RedeemSpokenCode(spoken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := id.Authorise(appKey(t), token); err != nil {
		t.Fatal(err)
	}
	plain, _, _ := id.MintPairingCode(apiauth.RoleViewer, InviteTTL)
	if _, err := id.Authorise(appKey(t), plain); err != nil {
		t.Fatal(err)
	}

	again, err := LoadOrCreate(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, d := range again.Devices() {
		got[d.Role+"/"+d.Via]++
	}
	want := map[string]int{"owner/page": 1, "viewer/app": 1, "viewer/page": 1, "viewer/": 1}
	if len(got) != len(want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
	for k, n := range want {
		if got[k] != n {
			t.Fatalf("listed %v, want %v", got, want)
		}
	}
}

func deviceIDOf(key []byte) string {
	return deviceID(base64.RawURLEncoding.EncodeToString(key))
}
