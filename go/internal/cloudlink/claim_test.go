package cloudlink

import (
	"bytes"
	"crypto/ecdsa"
	"os"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// claimRoster is a new box with no device: it may wait for its owner, with
// or without a lock from wrong codes.
type claimRoster struct {
	fakeRoster
	claim *claimState
}

type claimState struct {
	lookup    []byte
	unclaimed bool
}

func (r claimRoster) Snapshot(string) RosterSnapshot {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	return RosterSnapshot{Noise: r.Noise(), Claim: bytes.Clone(r.claim.lookup), Unclaimed: r.claim.unclaimed}
}

func newClaimHarness(t *testing.T, svc *fakeService, tunnel bool) (*harness, *claimState) {
	t.Helper()
	c := &claimState{}
	h := newHarnessWith(t, svc, []*ecdsa.PublicKey{&svc.key.PublicKey}, nil, func(o *Options) {
		o.Roster = claimRoster{fakeRoster: fakeRoster{state: o.Roster.(fakeRoster).state}, claim: c}
		if !tunnel {
			o.Tunnel = nil
		}
	})
	return h, c
}

func (h *harness) setClaim(c *claimState, lookup []byte, unclaimed bool) {
	h.setRoster(func(*fakeRosterState) { c.lookup, c.unclaimed = lookup, unclaimed })
}

func (h *harness) ending() bool {
	h.link.mu.Lock()
	defer h.link.mu.Unlock()
	return h.link.link != nil && h.link.link.Ending
}

// A new box waits for its owner on FTW Cloud (ADR 0014): it links with no
// grant, its roster carries the lookup and nothing about the home, and the
// link stays through a lock from wrong codes.
func TestAWaitingBoxLinksForItsClaim(t *testing.T) {
	svc := newFakeService(t)
	h, c := newClaimHarness(t, svc, true)
	lookup := []byte{0x3d, 0x1a, 0xa2}
	h.setClaim(c, lookup, true)
	r := h.nextRoster(t)
	if r.Claim == nil || !bytes.Equal(r.Claim.Lookup, lookup) || len(r.Devices) != 0 || len(r.Grant.ID) != 0 || len(r.Grant.Purposes) != 0 {
		t.Fatalf("roster %+v", r)
	}
	if st := h.link.Status(); st.Link != "on" || st.Home == "" {
		t.Fatalf("status %+v", st)
	}
	h.link.endIfIdle()
	if h.ending() {
		t.Fatal("the link began to end while the box waits for its owner")
	}

	// Locked: no claim in the roster, the link stays.
	h.setClaim(c, nil, true)
	if r := h.nextRoster(t); r.Claim != nil {
		t.Fatalf("locked box lists its claim: %+v", r.Claim)
	}
	h.link.endIfIdle()
	if h.ending() {
		t.Fatal("the link began to end during a lock")
	}
	svc.mu.Lock()
	for _, env := range svc.got {
		if env.T == cloudwire.MsgLive || env.T == cloudwire.MsgStats {
			svc.mu.Unlock()
			t.Fatalf("a waiting box sent %s", env.T)
		}
	}
	svc.mu.Unlock()

	// Claimed, or the owner turned the link off: nothing needs the link.
	h.setClaim(c, nil, false)
	h.link.endIfIdle()
	if !h.ending() {
		t.Fatal("the link stayed with nothing to wait for")
	}
}

// With the app link off a claim cannot reach the box, so it waits in vain
// and must not link.
func TestAWaitingBoxThatTakesNoTunDoesNotLink(t *testing.T) {
	svc := newFakeService(t)
	h, c := newClaimHarness(t, svc, false)
	h.setClaim(c, []byte{1, 2, 3}, true)
	time.Sleep(300 * time.Millisecond)
	svc.mu.Lock()
	conns := svc.conns
	svc.mu.Unlock()
	if conns != 0 {
		t.Fatalf("dialled FTW Cloud %d times", conns)
	}
	if _, err := os.Stat(h.keyPath); !os.IsNotExist(err) {
		t.Fatal("cloud.key exists for a claim the box cannot take")
	}
}
