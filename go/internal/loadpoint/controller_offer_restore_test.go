package loadpoint

import (
	"context"
	"encoding/json"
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
	s.c.SetManualHold("garage", ManualHold{PowerW: 2760, Persistent: true})
	if _, seq := s.tick(t, at.Add(2*time.Second)); seq == refreshed {
		t.Fatal("a cut waited for the minute")
	}

	s.start(s.writes)
	s.c.restoreOffers(at.Add(10*time.Second), s.samples)
	if st, _ := s.m.State("garage"); !st.CommandedKnown || st.CommandedW != 2760 {
		t.Fatalf("after a restart the order is %.0f W, known %v, want 2760 W", st.CommandedW, st.CommandedKnown)
	}
}

// Solar moves the order on every tick. A rise waits for the minute, so a
// restart may credit the fuse with less than the charger was told, never
// more; a cut and a start from a pause are written at once.
func TestOrderThatFollowsSolarIsWrittenOnCutsOnly(t *testing.T) {
	s := newOfferSite(t)
	s.c.SetManualHold("garage", ManualHold{PowerW: 0, Persistent: true})
	start := time.Now()
	_, seq := s.tick(t, start)
	order := func(at time.Time, w float64) (float64, bool) {
		t.Helper()
		s.c.SetManualHold("garage", ManualHold{PowerW: w, Persistent: true})
		raw, next := s.tick(t, at)
		wrote := next != seq
		seq = next
		var saved savedOffer
		if err := json.Unmarshal([]byte(raw), &saved); err != nil {
			t.Fatalf("saved order %q: %v", raw, err)
		}
		return saved.PowerW, wrote
	}
	if w, wrote := order(start.Add(2*time.Second), 4140); !wrote || w != 4140 {
		t.Fatalf("a start from a pause saved %.0f W, written %v; want 4140 W at once", w, wrote)
	}
	writes := 0
	steps := []float64{4830, 5520, 4830, 6210, 6900, 5520, 6210, 6900, 7590, 6900}
	for i, w := range steps {
		saved, wrote := order(start.Add(time.Duration(i+2)*2*time.Second), w)
		if wrote {
			writes++
		}
		if saved > w {
			t.Fatalf("tick %d: saved %.0f W over the %.0f W the charger was told", i, saved, w)
		}
	}
	if writes != 0 {
		t.Fatalf("%d writes while the order stayed above the saved one, want none", writes)
	}
	if saved, wrote := order(start.Add(30*time.Second), 2760); !wrote || saved != 2760 {
		t.Fatalf("a cut saved %.0f W, written %v; want 2760 W at once", saved, wrote)
	}
	if saved, wrote := order(start.Add(70*time.Second), 6900); !wrote || saved != 6900 {
		t.Fatalf("after the minute the order saved %.0f W, written %v; want 6900 W", saved, wrote)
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

// In auto, as surplus orders it, a rise across the split keeps the mode name
// "auto" but moves the car from one phase to three. It is written at once,
// so a restart restores three phases.
func TestRiseAcrossThePhaseSplitIsWrittenAtOnce(t *testing.T) {
	s := newOfferSite(t)
	cfg, sample := holdLoadpoint(), s.samples["easee"]
	save := func(at time.Time, w float64, phases int) uint64 {
		t.Helper()
		s.m.setCommandedPhases(cfg.ID, phases)
		s.c.saveOffer(at, cfg, sample, w, "auto", "surplus")
		if err := s.writes.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		_, seq, _ := s.writes.CommittedConfig(offerKey("easee:A"))
		return seq
	}
	start := time.Now()
	first := save(start, 2760, 1)
	if seq := save(start.Add(2*time.Second), 3450, 1); seq != first {
		t.Fatal("setup: a rise on one phase was written at once")
	}
	if seq := save(start.Add(4*time.Second), 6900, 3); seq == first {
		t.Fatal("a rise from one phase to three waited for the minute")
	}
	s.start(s.writes)
	s.c.restoreOffers(start.Add(6*time.Second), s.samples)
	if st, _ := s.m.State("garage"); st.CommandedW != 6900 || st.CommandedPhases != 3 {
		t.Fatalf("after a restart %.0f W on %d phases, want 6900 W on 3", st.CommandedW, st.CommandedPhases)
	}
}

// A clean stop writes a rise that waited for the minute.
func TestCleanStopSavesARiseThatWaited(t *testing.T) {
	s := newOfferSite(t)
	s.c.SetManualHold("garage", ManualHold{PowerW: 4140, Persistent: true})
	start := time.Now()
	_, first := s.tick(t, start)
	s.c.SetManualHold("garage", ManualHold{PowerW: 6900, Persistent: true})
	if _, seq := s.tick(t, start.Add(2*time.Second)); seq != first {
		t.Fatal("setup: the rise was written at once")
	}
	s.c.SaveOffersOnStop()
	if err := s.writes.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.start(s.writes)
	s.c.restoreOffers(start.Add(4*time.Second), s.samples)
	if st, _ := s.m.State("garage"); st.CommandedW != 6900 {
		t.Fatalf("after a clean stop the order is %.0f W, want 6900 W", st.CommandedW)
	}
}
