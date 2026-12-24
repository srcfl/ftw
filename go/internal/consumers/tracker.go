package consumers

import (
	"context"
	"math"
	"sync"
	"time"
)

// MaxReadingAge stops a driver's reading from counting as live. The slowest
// heat pump drivers read once a minute; one missed poll loses nothing.
const MaxReadingAge = 3 * time.Minute

// readingAhead is how far past a sample's own time a reading may lie. The
// drivers poll on their own, so one can arrive while the sample is read.
// Further ahead, the clock was set back and the reading's age is unknown.
const readingAhead = 5 * time.Second

// readingTime is when a reading counts as taken in the sample at now; ok is
// false when it is not live.
func readingTime(at, now time.Time) (time.Time, bool) {
	if at.After(now) {
		return now, at.Sub(now) <= readingAhead
	}
	return at, now.Sub(at) <= MaxReadingAge
}

// Reading is a configured part's power from its driver, positive when it
// draws, with its phases when the driver reports them.
type Reading struct {
	W      float64
	PhaseW []float64
	At     time.Time
}

// ReadFunc returns a configured part's live reading; ok is false when
// there is none.
type ReadFunc func(driver, metric string) (r Reading, ok bool)

// SiteFunc returns the household's draw on each phase and when it was read;
// ok is false when it is not known.
type SiteFunc func() (phaseW [3]float64, at time.Time, ok bool)

// Tracker reads the configured parts' drivers and the household's phases
// into the hub and moves the hub on.
type Tracker struct {
	hub  *Hub
	read ReadFunc
	site SiteFunc

	mu     sync.Mutex
	meters []Config
}

// NewTracker reads drivers through read, and the household's phases
// through site (nil: not known), into hub.
func NewTracker(hub *Hub, read ReadFunc, site SiteFunc) *Tracker {
	return &Tracker{hub: hub, read: read, site: site}
}

// SetMeters replaces the configured parts, for example after a config
// reload.
func (t *Tracker) SetMeters(meters []Config) {
	t.mu.Lock()
	t.meters = append([]Config(nil), meters...)
	t.mu.Unlock()
	t.hub.Configure(meters)
}

// Sample reads every configured part once, then moves the hub to now.
func (t *Tracker) Sample(now time.Time) {
	t.mu.Lock()
	meters := append([]Config(nil), t.meters...)
	t.mu.Unlock()
	for _, m := range meters {
		r, ok := t.read(m.Name, m.PowerMetric)
		at, fresh := readingTime(r.At, now)
		if !ok || !fresh || math.IsNaN(r.W) || math.IsInf(r.W, 0) {
			t.hub.Lost(m.Name, now)
			continue
		}
		t.hub.Observe(m.Name, r.W, r.PhaseW, at, now, MaxReadingAge)
	}
	if t.site != nil {
		phaseW, read, ok := t.site()
		at, fresh := readingTime(read, now)
		ok = ok && fresh
		for _, w := range phaseW {
			ok = ok && !math.IsNaN(w) && !math.IsInf(w, 0)
		}
		t.hub.ObserveSite(phaseW, ok, at, now, MaxReadingAge)
	}
	t.hub.Tick(now)
}

// Run samples every interval until ctx ends.
func (t *Tracker) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			t.Sample(now)
		}
	}
}
