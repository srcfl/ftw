package loadpoint

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// offerSite is one charger on the store main.go gives the manager, which
// accepts a write before it commits it.
type offerSite struct {
	c       *Controller
	m       *Manager
	writes  *state.ControlWrites
	samples map[string]EVSample
}

func newOfferSite(t *testing.T) *offerSite {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	writes, err := st.NewEVControlWrites()
	if err != nil {
		t.Fatal(err)
	}
	s := &offerSite{writes: writes, samples: map[string]EVSample{"easee": {Connected: true, RequestActive: true,
		ConnectionGeneration: 1, DeviceID: "easee:A", SessionID: "s1"}}}
	s.start(writes)
	return s
}

// start is Core starting on what the store holds.
func (s *offerSite) start(store SessionStore) {
	s.m = NewManager()
	s.m.Load([]Config{holdLoadpoint()})
	s.m.SetSessionStore(store)
	s.c = NewController(s.m,
		func(time.Time) (Directive, bool) { return Directive{}, false },
		func(driver string) (EVSample, bool) { sample, ok := s.samples[driver]; return sample, ok },
		(&fakeSender{}).Send)
	s.c.SetSiteFuse(SiteFuse{MaxAmps: 16, Voltage: 230, PhaseCnt: 3})
}

// tick runs one control tick and returns the saved order and the number of
// the write that committed it.
func (s *offerSite) tick(t *testing.T, at time.Time) (string, uint64) {
	t.Helper()
	s.c.Tick(context.Background(), at)
	if err := s.writes.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved, seq, _ := s.writes.CommittedConfig(offerKey("easee:A"))
	return saved, seq
}

func TestSavedOrderIsWrittenOnceAMinuteWhileItHolds(t *testing.T) {
	s := newOfferSite(t)
	s.c.SetManualHold("garage", ManualHold{PowerW: 4140, Persistent: true})
	start := time.Now()
	_, first := s.tick(t, start)
	if first == 0 {
		t.Fatal("the first order was not saved")
	}
	at := start
	for at = start.Add(2 * time.Second); at.Before(start.Add(time.Minute)); at = at.Add(2 * time.Second) {
		sample := s.samples["easee"]
		sample.SessionWh += 2
		s.samples["easee"] = sample
		if _, seq := s.tick(t, at); seq != first {
			t.Fatalf("the same order was written again after %v", at.Sub(start))
		}
	}
	_, refreshed := s.tick(t, at)
	if refreshed == first {
		t.Fatal("the order was not refreshed after a minute")
	}
	s.c.SetManualHold("garage", ManualHold{PowerW: 6900, Persistent: true})
	if _, seq := s.tick(t, at.Add(2*time.Second)); seq == refreshed {
		t.Fatal("a new order waited for the minute")
	}

	s.start(s.writes)
	s.c.restoreOffers(at.Add(10*time.Second), s.samples)
	if st, _ := s.m.State("garage"); !st.CommandedKnown || st.CommandedW != 6900 {
		t.Fatalf("after a restart the order is %.0f W, known %v, want 6900 W", st.CommandedW, st.CommandedKnown)
	}
}

func TestUnplugClearsTheSavedOrder(t *testing.T) {
	s := newOfferSite(t)
	s.c.SetManualHold("garage", ManualHold{PowerW: 4140, Persistent: true})
	now := time.Now()
	if saved, _ := s.tick(t, now); saved == "" || saved == "{}" {
		t.Fatalf("saved order %q before the unplug", saved)
	}
	s.samples["easee"] = EVSample{ConnectionGeneration: 1, DeviceID: "easee:A"}
	if saved, _ := s.tick(t, now.Add(2*time.Second)); saved != "{}" {
		t.Fatalf("saved order %q after the unplug, want it cleared", saved)
	}
}

// refusingStore refuses the next writes, as a full write queue does.
type refusingStore struct {
	*state.ControlWrites
	refuse int
}

func (s *refusingStore) SaveConfig(key, value string) error {
	if s.refuse > 0 {
		s.refuse--
		return errors.New("queue full")
	}
	return s.ControlWrites.SaveConfig(key, value)
}

func TestRefusedOrderWritesAreTriedAgain(t *testing.T) {
	s := newOfferSite(t)
	store := &refusingStore{ControlWrites: s.writes}
	s.start(store)
	now := time.Now()
	cfg, plugged := holdLoadpoint(), s.samples["easee"]
	saved := func() string {
		t.Helper()
		if err := s.writes.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		v, _, _ := s.writes.CommittedConfig(offerKey("easee:A"))
		return v
	}

	store.refuse = 1
	s.c.saveOffer(now, cfg, plugged, 4140, "3p", "manual_hold")
	s.c.saveOffer(now, cfg, plugged, 4140, "3p", "manual_hold")
	if v := saved(); v == "" {
		t.Fatal("a refused order was not saved on the next tick")
	}
	s.samples["easee"] = EVSample{DeviceID: "easee:A"}
	store.refuse = 1
	s.c.restoreOffers(now, s.samples)
	s.c.restoreOffers(now, s.samples)
	if v := saved(); v != "{}" {
		t.Fatalf("saved order %q after a refused clear, want it cleared on the next tick", v)
	}
}
