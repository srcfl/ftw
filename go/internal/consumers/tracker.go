package consumers

import (
	"context"
	"math"
	"sync"
	"time"
)

// Meter is a configured driver that measures one consumer.
type Meter struct {
	// Name is the driver's name and the consumer's.
	Name string
	Kind Kind
	// RunMinutes is how long a session usually lasts once it starts.
	RunMinutes int
	// OnW is the draw at which the consumer counts as running.
	OnW float64
	// PowerMetric names the driver metric that holds its power; empty uses
	// the driver's meter reading.
	PowerMetric string
}

// Defaults for a Meter that leaves them out.
const (
	DefaultRunMinutes = 60
	DefaultOnW        = 100.0
	// OffGrace keeps a session through a pause: a sauna heater or a
	// compressor switches off for minutes while it holds its temperature.
	OffGrace = 10 * time.Minute
	// MaxReadingAge stops a reading from counting as live.
	MaxReadingAge = 2 * time.Minute
	// meanSettles is how long a session runs before its mean draw stands
	// on its own.
	meanSettles = 15 * time.Minute
)

// ReadFunc returns a fresh reading of a driver's power in W, positive when
// it draws, with when it arrived. ok is false when there is none live.
type ReadFunc func(driver, metric string) (w float64, at time.Time, ok bool)

type session struct {
	startMs  int64
	lastOnMs int64
	lastMs   int64
	lastW    float64
	energyWs float64 // W·ms
}

func (s *session) meanW() float64 {
	if s.lastMs <= s.startMs {
		return s.lastW
	}
	return s.energyWs / float64(s.lastMs-s.startMs)
}

// Tracker turns configured meters' readings into measured reports.
type Tracker struct {
	store *Store
	read  ReadFunc

	mu       sync.Mutex
	meters   []Meter
	sessions map[string]*session
}

// NewTracker reads meters through read into store.
func NewTracker(store *Store, read ReadFunc) *Tracker {
	return &Tracker{store: store, read: read, sessions: map[string]*session{}}
}

// SetMeters replaces the configured meters, for example after a config
// reload. A meter that is gone loses its session and its report.
func (t *Tracker) SetMeters(meters []Meter) {
	kinds := make(map[string]Kind, len(meters))
	t.mu.Lock()
	t.meters = append([]Meter(nil), meters...)
	keep := map[string]bool{}
	for _, m := range meters {
		keep[m.Name] = true
		kinds[m.Name] = m.Kind
	}
	for n := range t.sessions {
		if !keep[n] {
			delete(t.sessions, n)
		}
	}
	t.mu.Unlock()
	t.store.SetKinds(kinds)
}

// Sample reads every meter once and updates its report. It asks for a
// replan when a consumer starts or stops.
func (t *Tracker) Sample(now time.Time) {
	t.mu.Lock()
	meters := append([]Meter(nil), t.meters...)
	t.mu.Unlock()
	var edges []string
	for _, m := range meters {
		if edge := t.sampleOne(m, now); edge != "" {
			edges = append(edges, edge)
		}
	}
	if len(edges) > 0 {
		t.store.changed(edges[0])
	}
}

func (t *Tracker) sampleOne(m Meter, now time.Time) string {
	nowMs := now.UnixMilli()
	w, at, ok := t.read(m.Name, m.PowerMetric)
	if ok && (math.IsNaN(w) || math.IsInf(w, 0) || now.Sub(at) > MaxReadingAge) {
		ok = false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	sess := t.sessions[m.Name]
	if !ok {
		// Never fake live: no fresh reading, no report. A session that was
		// running ends, and the plan hears of it.
		t.store.clearMeasured(m.Name)
		if sess != nil {
			delete(t.sessions, m.Name)
			return "consumer_unknown"
		}
		return ""
	}
	if w < 0 || !validW(w) {
		w = max(0, min(w, MaxW))
	}
	onW := m.OnW
	if onW <= 0 {
		onW = DefaultOnW
	}
	run := time.Duration(m.RunMinutes) * time.Minute
	if run <= 0 {
		run = DefaultRunMinutes * time.Minute
	}
	edge := ""
	on := w >= onW
	switch {
	case sess == nil && on:
		sess = &session{startMs: nowMs, lastOnMs: nowMs, lastMs: nowMs, lastW: w}
		t.sessions[m.Name] = sess
		edge = "consumer_on"
	case sess != nil:
		if nowMs > sess.lastMs {
			sess.energyWs += (sess.lastW + w) / 2 * float64(nowMs-sess.lastMs)
			sess.lastMs, sess.lastW = nowMs, w
		}
		if on {
			sess.lastOnMs = nowMs
		} else if nowMs-sess.lastOnMs >= OffGrace.Milliseconds() {
			delete(t.sessions, m.Name)
			sess = nil
			edge = "consumer_off"
		}
	}
	power := w
	r := Report{Name: m.Name, Kind: m.Kind, Source: SourceMeasured, PowerW: &power, AtMs: nowMs,
		ExpiresMs: now.Add(MaxReadingAge).UnixMilli()}
	if sess != nil {
		r.Running, r.SinceMs = true, sess.startMs
		end := max(sess.startMs+run.Milliseconds(), nowMs+defaultMinAhead.Milliseconds())
		// The session's mean holds the heater's pauses. Until it has run a
		// while there is no mean to speak of, so the larger of it and the
		// reading now stands.
		expect := sess.meanW()
		if nowMs-sess.startMs < meanSettles.Milliseconds() && w > expect {
			expect = w
		}
		r.Windows = []Window{{StartMs: nowMs, EndMs: end, W: expect}}
	}
	t.store.setMeasured(r)
	return edge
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
