package cloudlink

import (
	"errors"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// A fix case carries cloud.key's signature for this home only while the box
// is linked, under a type no uplink message uses.
func TestCommunityCaseSignatureNeedsALiveLink(t *testing.T) {
	svc := newFakeService(t)
	h := newHarness(t, svc)
	if _, _, err := h.link.SignCommunityCase([]byte("case")); !errors.Is(err, ErrNotLinked) {
		t.Fatal("an unlinked box signed a case", err)
	}
	h.setRoster(func(r *fakeRosterState) { r.tun = true })
	pk, sig, err := h.link.SignCommunityCase([]byte("case"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := protocol.ParseApprovalKey(pk)
	if err != nil {
		t.Fatal(err)
	}
	home := cloudwire.HomeID(pk)
	envelope := cloudwire.Envelope{T: protocol.CommunityCaseSignTag, B: []byte("case"), Sig: sig}
	if home != h.link.Home() || cloudwire.Verify(pub, home, envelope) != nil {
		t.Fatal("the case signature does not verify for this home")
	}
	envelope.T = cloudwire.MsgLive
	if cloudwire.Verify(pub, home, envelope) == nil {
		t.Fatal("a case signature verified as an uplink message")
	}
	h.nextRoster(t)
	h.setRoster(func(r *fakeRosterState) { r.gone = true })
	svc.waitFor(cloudwire.MsgBye, 3*time.Second)
	if _, _, err := h.link.SignCommunityCase([]byte("case")); !errors.Is(err, ErrNotLinked) {
		t.Fatal("a box signed a case while its link ends", err)
	}
}
