package consumers

import (
	"testing"
	"time"
)

// fakeMeter stands in for a Shelly on the sauna or a heat pump's power metric.
type fakeMeter struct {
	w   map[string]float64
	at  map[string]time.Time
	off map[string]bool
}

func (f *fakeMeter) read(driver, metric string) (float64, time.Time, bool) {
	key := driver + "/" + metric
	if f.off[key] {
		return 0, time.Time{}, false
	}
	w, ok := f.w[key]
	return w, f.at[key], ok
}

func (f *fakeMeter) set(key string, w float64, at time.Time) { f.w[key], f.at[key] = w, at }

func newFake() *fakeMeter {
	return &fakeMeter{w: map[string]float64{}, at: map[string]time.Time{}, off: map[string]bool{}}
}

func measured(t *testing.T, s *Store, now time.Time, name string) *Report {
	t.Helper()
	for _, r := range s.Reports(now) {
		if r.Name == name && r.Source == SourceMeasured {
			return &r
		}
	}
	return nil
}

func TestTrackerSaunaSession(t *testing.T) {
	s := NewStore()
	var reasons []string
	s.SetOnChange(func(r string) { reasons = append(reasons, r) })
	f := newFake()
	tr := NewTracker(s, f.read)
	tr.SetMeters([]Meter{{Name: "bastu", Kind: KindSauna, RunMinutes: 90, OnW: 500}})

	now := t0
	f.set("bastu/", 3, now)
	tr.Sample(now)
	if r := measured(t, s, now, "bastu"); r == nil || r.Running || len(r.Windows) != 0 {
		t.Fatalf("idle sauna = %+v", r)
	}
	if len(reasons) != 0 {
		t.Fatalf("idle reading asked for a replan: %v", reasons)
	}

	// The heater starts: a session expected to run 90 minutes at 6 kW.
	now = now.Add(time.Minute)
	f.set("bastu/", 6000, now)
	tr.Sample(now)
	r := measured(t, s, now, "bastu")
	if r == nil || !r.Running || r.SinceMs != now.UnixMilli() {
		t.Fatalf("started sauna = %+v", r)
	}
	if w := r.Windows[0]; w.W != 6000 || w.EndMs != now.Add(90*time.Minute).UnixMilli() {
		t.Fatalf("window = %+v", w)
	}
	if len(reasons) != 1 || reasons[0] != "consumer_on" {
		t.Fatalf("reasons = %v", reasons)
	}
	start := now

	// The thermostat pauses the element: the session holds through the
	// pause, and after a while the expected draw is the session's mean.
	for i := 1; i <= 30; i++ {
		now = start.Add(time.Duration(i) * time.Minute)
		w := 6000.0
		if i%3 == 0 {
			w = 0
		}
		f.set("bastu/", w, now)
		tr.Sample(now)
	}
	r = measured(t, s, now, "bastu")
	if r == nil || !r.Running || r.SinceMs != start.UnixMilli() {
		t.Fatalf("paused sauna lost its session: %+v", r)
	}
	if w := r.Windows[0].W; w < 3500 || w > 4500 {
		t.Fatalf("session mean = %.0f W, want about two thirds of 6 kW", w)
	}
	if len(reasons) != 1 {
		t.Fatalf("a pause asked for a replan: %v", reasons)
	}

	// Off for longer than the grace: the session ends.
	off := now
	for now.Sub(off) < OffGrace {
		now = now.Add(time.Minute)
		f.set("bastu/", 0, now)
		tr.Sample(now)
	}
	r = measured(t, s, now, "bastu")
	if r == nil || r.Running || len(r.Windows) != 0 {
		t.Fatalf("stopped sauna = %+v", r)
	}
	if len(reasons) != 2 || reasons[1] != "consumer_off" {
		t.Fatalf("reasons = %v", reasons)
	}
}

func TestTrackerHeatPumpMetricAndStaleness(t *testing.T) {
	s := NewStore()
	var reasons []string
	s.SetOnChange(func(r string) { reasons = append(reasons, r) })
	f := newFake()
	tr := NewTracker(s, f.read)
	tr.SetMeters([]Meter{{Name: "nibe", Kind: KindHeatPump, PowerMetric: "hp_power_w"}})

	f.set("nibe/hp_power_w", 1800, t0)
	tr.Sample(t0)
	r := measured(t, s, t0, "nibe")
	if r == nil || !r.Running || r.Kind != KindHeatPump || r.Windows[0].EndMs != t0.Add(DefaultRunMinutes*time.Minute).UnixMilli() {
		t.Fatalf("heat pump = %+v", r)
	}

	// The reading goes stale: no report, and the plan hears of it.
	now := t0.Add(MaxReadingAge + time.Second)
	tr.Sample(now)
	if r := measured(t, s, now, "nibe"); r != nil {
		t.Fatalf("a stale reading still reports: %+v", r)
	}
	if len(reasons) != 2 || reasons[1] != "consumer_unknown" {
		t.Fatalf("reasons = %v", reasons)
	}

	// A driver that is gone from config takes its report with it.
	f.set("nibe/hp_power_w", 1800, now)
	tr.Sample(now)
	tr.SetMeters(nil)
	if r := measured(t, s, now, "nibe"); r != nil {
		t.Fatalf("a removed meter still reports: %+v", r)
	}
}

func TestTrackerWithoutReadingNeverReports(t *testing.T) {
	s := NewStore()
	f := newFake()
	f.off["bastu/"] = true
	tr := NewTracker(s, f.read)
	tr.SetMeters([]Meter{{Name: "bastu", Kind: KindSauna}})
	tr.Sample(t0)
	if got := s.Reports(t0); len(got) != 0 {
		t.Fatalf("reports = %+v", got)
	}
}
