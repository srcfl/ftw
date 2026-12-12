package appuplink

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

const phoneLinkHome = "fjzyr67buzpyncqmjliwgezvde"

// An assistant's phone link, end to end: FTW Cloud's roster lists only its
// hash, a new phone pairs through the tunnel with the code from the link and
// becomes an owner added by the assistant, and the link opens nothing a second
// time.
func TestAPhoneLinkPairsAnOwnerThroughTheTunnelOnce(t *testing.T) {
	r := newTunRig(t)
	r.enroll.SetHome(func() string { return phoneLinkHome })
	link, _, err := r.enroll.MintPhoneLink()
	if err != nil {
		t.Fatal(err)
	}
	_, fragment, _ := strings.Cut(link, "#")
	parts := strings.Split(fragment, ".")
	if len(parts) != 6 || parts[0] != appenroll.PayloadVersionHome {
		t.Fatalf("link %q", link)
	}
	code, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}

	roster := CloudRoster{Enroll: r.enroll, Tunnel: true}.Snapshot(phoneLinkHome)
	if len(roster.Pending) != 1 || !bytes.Equal(roster.Pending[0].Hash, cloudwire.PairingHash(phoneLinkHome, code)) {
		t.Fatalf("the roster lists %+v", roster.Pending)
	}
	if d := time.Until(roster.Pending[0].Expires); d <= 0 || d > appenroll.PhoneLinkTTL {
		t.Fatalf("the roster's entry ends in %s", d)
	}

	app, err := newAppClient()
	if err != nil {
		t.Fatal(err)
	}
	dev := cloudwire.DeviceID(app.staticPublic())
	r.open(t, app, dev, 3, code)
	r.hello(t, app, dev, 3)
	if g, ok := r.enroll.GrantFor(dev); !ok || g.Role != apiauth.RoleOwner {
		t.Fatalf("the phone holds %+v", g)
	}
	if devices := r.enroll.Devices(); len(devices) != 1 || devices[0].Via != appenroll.ViaAssistant {
		t.Fatalf("the box lists %+v", devices)
	}
	if roster := (CloudRoster{Enroll: r.enroll, Tunnel: true}).Snapshot(phoneLinkHome); len(roster.Pending) != 0 {
		t.Fatalf("a spent link stays in the roster: %+v", roster.Pending)
	}

	second, err := newAppClient()
	if err != nil {
		t.Fatal(err)
	}
	m1, err := second.message1(r.enroll.StaticKey().Public(), code)
	if err != nil {
		t.Fatal(err)
	}
	r.tunnel.Deliver(cloudwire.Tun{Dev: cloudwire.DeviceID(second.staticPublic()), Sid: 4, D: m1})
	r.silent(t, 400*time.Millisecond)
	if r.enroll.AuthorisedCount() != 1 {
		t.Fatal("the link paired a second phone")
	}
	if _, _, err := r.enroll.MintPhoneLink(); err == nil {
		t.Fatal("the box made a phone link with a phone paired")
	}
}
