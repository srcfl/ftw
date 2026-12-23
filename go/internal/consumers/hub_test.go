package consumers

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"testing"
	"time"
)

// memStore is the box's config store, in memory.
type memStore map[string]string

func (m memStore) LoadConfig(key string) (string, bool) { v, ok := m[key]; return v, ok }
func (m memStore) SaveConfig(key, value string) error   { m[key] = value; return nil }

// rig is a hub with a sauna measured by its Shelly, sampled each minute.
type rig struct {
	hub     *Hub
	tracker *Tracker
	now     time.Time
	read    map[string]float64
	lag     time.Duration // how old a reading is when it is sampled
	site    *[3]float64
}

func newRig(t *testing.T, cfgs ...Config) *rig {
	t.Helper()
	r := &rig{hub: NewHub(memStore{}), now: time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC), read: map[string]float64{}}
	r.tracker = NewTracker(r.hub, func(driver, _ string) (Reading, bool) {
		w, ok := r.read[driver]
		return Reading{W: w, At: r.now.Add(-r.lag)}, ok
	}, func() ([3]float64, time.Time, bool) {
		if r.site == nil {
			return [3]float64{}, time.Time{}, false
		}
		return *r.site, r.now, true
	})
	if len(cfgs) == 0 {
		cfgs = []Config{{Name: "bastu", Kind: KindSauna, OnW: 500, Phases: []int{1}}}
	}
	r.tracker.SetMeters(cfgs)
	return r
}

// run samples each minute for d, w(minute) giving the sauna's draw.
func (r *rig) run(d time.Duration, w func(minute int) float64) {
	for m := 0; m < int(d/time.Minute); m++ {
		if w != nil {
			r.read["bastu"] = w(m)
		}
		r.tracker.Sample(r.now)
		r.now = r.now.Add(time.Minute)
	}
	r.tracker.Sample(r.now)
}

func TestAQuarterIsTheMeanOfWhatWasMeasured(t *testing.T) {
	r := newRig(t)
	start := r.now.UnixMilli()
	r.run(15*time.Minute, func(m int) float64 {
		if m < 5 {
			return 6000
		}
		return 0
	})
	q, _ := r.hub.QuarterParts(start, r.now)
	if len(q) != 1 || q[0].Name != "bastu" || math.Abs(q[0].W-2000) > 1e-6 || q[0].Announced {
		t.Fatalf("quarter = %+v, want a third of 6 kW", q)
	}
	if q[0].PhaseW != nil {
		t.Fatalf("a reading without phases has phases: %v", q[0].PhaseW)
	}
}

func TestAQuarterWithAGapIsNotLearned(t *testing.T) {
	r := newRig(t)
	start := r.now.UnixMilli()
	r.run(15*time.Minute, func(m int) float64 {
		if m >= 5 && m < 10 {
			delete(r.read, "bastu")
			return math.NaN() // not read: the key is gone
		}
		return 6000
	})
	// The NaN above is never read; the deleted key makes the reading lost.
	if q, _ := r.hub.QuarterParts(start, r.now); len(q) != 0 {
		t.Fatalf("a quarter missing five minutes was kept: %+v", q)
	}
}

func TestTheHouseholdPhasesAreMeasuredByQuarter(t *testing.T) {
	r := newRig(t)
	r.site = &[3]float64{3000, 500, 700}
	start := r.now.UnixMilli()
	r.run(15*time.Minute, func(int) float64 { return 0 })
	_, site := r.hub.QuarterParts(start, r.now)
	if site == nil || math.Abs(site[0]-3000) > 1e-6 || math.Abs(site[2]-700) > 1e-6 {
		t.Fatalf("household phases = %v", site)
	}
}

func TestAFinishedRunIsRecordedOnce(t *testing.T) {
	r := newRig(t)
	r.run(time.Minute, func(int) float64 { return 2 })
	start := r.now
	r.run(45*time.Minute, func(int) float64 { return 6000 })
	r.run(OffGrace+time.Minute, func(int) float64 { return 2 })
	runs := r.hub.PendingRuns()
	if len(runs) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	run := runs[0]
	if run.StartMs != start.UnixMilli() || run.EndMs != start.Add(45*time.Minute).UnixMilli() {
		t.Fatalf("run %s–%s", time.UnixMilli(run.StartMs).UTC(), time.UnixMilli(run.EndMs).UTC())
	}
	if math.Abs(run.EnergyWh-4500) > 1 || len(run.ProfileW) != 9 || run.ProfileW[0] != 6000 || run.ProfileW[8] != 6000 {
		t.Fatalf("energy %.0f Wh, profile %v", run.EnergyWh, run.ProfileW)
	}
	r.hub.LearnedRuns(runs)
	if left := r.hub.PendingRuns(); len(left) != 0 {
		t.Fatalf("a learned run is still pending: %+v", left)
	}
}

func TestAThermostatPauseDoesNotEndARun(t *testing.T) {
	r := newRig(t)
	r.run(time.Minute, func(int) float64 { return 0 })
	// 6 kW with a five-minute pause every quarter, for an hour.
	r.run(time.Hour, func(m int) float64 {
		if m%15 >= 10 {
			return 0
		}
		return 6000
	})
	r.run(OffGrace+time.Minute, func(int) float64 { return 0 })
	runs := r.hub.PendingRuns()
	if len(runs) != 1 || runs[0].EndMs-runs[0].StartMs != (55*time.Minute).Milliseconds() {
		t.Fatalf("runs = %+v, want one of 55 minutes", runs)
	}
}

func TestARunWhoseReadingIsLostIsNotRecorded(t *testing.T) {
	r := newRig(t)
	r.run(20*time.Minute, func(int) float64 { return 6000 })
	delete(r.read, "bastu")
	r.run(30*time.Minute, nil)
	if runs := r.hub.PendingRuns(); len(runs) != 0 {
		t.Fatalf("a run of unknown end was recorded: %+v", runs)
	}
	if st := r.hub.Statuses(r.now); st[0].Live != nil {
		t.Fatalf("a lost reading still shows live: %+v", st[0].Live)
	}
}

// What is left of a run after a restart or a lost reading would teach that
// runs are shorter than they are.
func TestARunWhoseStartWasNotSeenIsNotRecorded(t *testing.T) {
	on := func(int) float64 { return 6000 }
	off := func(int) float64 { return 2 }

	restarted := newRig(t)
	restarted.run(20*time.Minute, on)
	if st := restarted.hub.Statuses(restarted.now); st[0].Live == nil || !st[0].Live.Running {
		t.Fatalf("a sauna that is on does not run: %+v", st[0].Live)
	}
	restarted.run(OffGrace+time.Minute, off)
	if runs := restarted.hub.PendingRuns(); len(runs) != 0 {
		t.Fatalf("the rest of a run was recorded after a restart: %+v", runs)
	}

	lost := newRig(t)
	lost.run(time.Minute, off)
	lost.run(30*time.Minute, on)
	delete(lost.read, "bastu")
	lost.run(5*time.Minute, nil)
	lost.run(20*time.Minute, on)
	lost.run(OffGrace+time.Minute, off)
	if runs := lost.hub.PendingRuns(); len(runs) != 0 {
		t.Fatalf("the rest of a run was recorded after a lost reading: %+v", runs)
	}
	// The next run, seen from its start, counts.
	lost.run(45*time.Minute, on)
	lost.run(OffGrace+time.Minute, off)
	if runs := lost.hub.PendingRuns(); len(runs) != 1 || runs[0].EndMs-runs[0].StartMs != (45*time.Minute).Milliseconds() {
		t.Fatalf("runs = %+v, want one of 45 minutes", runs)
	}
}

// Drivers poll on their own clock, so a reading can arrive between the
// sample's time and the moment it is read. It is a reading of now. One from
// well ahead is a clock that was set back, and says nothing.
func TestAReadingThatArrivesDuringTheSampleCounts(t *testing.T) {
	for _, tc := range []struct {
		ahead time.Duration
		live  bool
	}{{3 * time.Millisecond, true}, {time.Second, true}, {time.Minute, false}} {
		now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
		hub := NewHub(memStore{})
		tracker := NewTracker(hub, func(string, string) (Reading, bool) {
			return Reading{W: 6000, At: now.Add(tc.ahead)}, true
		}, func() ([3]float64, time.Time, bool) {
			return [3]float64{3000, 500, 700}, now.Add(tc.ahead), true
		})
		tracker.SetMeters([]Config{{Name: "bastu", Kind: KindSauna}})
		start := now
		for ; now.Sub(start) < 15*time.Minute; now = now.Add(10 * time.Second) {
			tracker.Sample(now)
			if live := hub.Statuses(now)[0].Live; (live != nil) != tc.live {
				t.Fatalf("a reading %s ahead: live %+v, want %v", tc.ahead, live, tc.live)
			}
		}
		tracker.Sample(now)
		parts, site := hub.QuarterParts(start.UnixMilli(), now)
		if (len(parts) == 1) != tc.live || (site != nil) != tc.live {
			t.Fatalf("a reading %s ahead: quarter %+v, household %v, want them %v", tc.ahead, parts, site, tc.live)
		}
	}
}

// The forecast must take a run that has just begun. A driver's reading is
// always a little older than the sample that finds the run, and the worker
// refuses a run that begins after the time it was seen, with every part.
func TestARunIsSeenAsOfNow(t *testing.T) {
	r := newRig(t)
	r.lag = 8 * time.Second
	r.run(time.Minute, func(int) float64 { return 2 })
	r.read["bastu"] = 6000
	r.tracker.Sample(r.now)
	for _, d := range []time.Duration{0, 5 * time.Second, 40 * time.Second} {
		at := r.now.Add(d)
		_, live, _ := r.hub.Now(at)
		if len(live) != 1 || !live[0].Running || live[0].AtMs != at.UnixMilli() || live[0].RunStartMs > live[0].AtMs {
			t.Fatalf("%s into the run: %+v", d, live)
		}
		if want := 6000 * d.Hours(); math.Abs(live[0].RunEnergyWh-want) > 0.01 {
			t.Fatalf("%s into the run: %.2f Wh, want %.2f", d, live[0].RunEnergyWh, want)
		}
	}
	// What the page shows keeps the reading's own time.
	if st := r.hub.Statuses(r.now); st[0].Live == nil || st[0].Live.AtMs != r.now.Add(-r.lag).UnixMilli() {
		t.Fatalf("live = %+v", st[0].Live)
	}
}

// A driver that misses a poll, or that the watchdog calls offline for a
// moment, has not lost the sauna: its last reading holds until it is too old.
func TestAShortDropDoesNotCutARun(t *testing.T) {
	r := newRig(t)
	r.run(time.Minute, func(int) float64 { return 2 })
	start := r.now.UnixMilli()
	r.run(20*time.Minute, func(int) float64 { return 6000 })
	delete(r.read, "bastu")
	r.run(time.Minute, nil)
	if live := r.hub.Statuses(r.now)[0].Live; live == nil || !live.Running || live.AtMs >= r.now.UnixMilli() {
		t.Fatalf("live = %+v, want the last reading with its own time", live)
	}
	r.run(24*time.Minute, func(int) float64 { return 6000 })
	r.run(OffGrace+time.Minute, func(int) float64 { return 2 })
	runs := r.hub.PendingRuns()
	if len(runs) != 1 || runs[0].StartMs != start || runs[0].EndMs-start != (45*time.Minute).Milliseconds() {
		t.Fatalf("runs = %+v, want one of 45 minutes", runs)
	}
}

func TestAPartThatNeverRestsHasNoRun(t *testing.T) {
	r := newRig(t, Config{Name: "bastu", Kind: KindHeatPump, OnW: 300})
	r.run(time.Minute, func(int) float64 { return 0 })
	r.run(49*time.Hour, func(int) float64 { return 1500 })
	r.run(OffGrace+time.Minute, func(int) float64 { return 0 })
	if runs := r.hub.PendingRuns(); len(runs) != 0 {
		t.Fatalf("a 49-hour run was recorded: %d", len(runs))
	}
}

func TestReportRefusesWhatItCannotTake(t *testing.T) {
	r := newRig(t)
	w := 6000.0
	if _, err := r.hub.Report("bastu", Input{PowerW: &w}, r.now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a driver-measured part took a reported draw: %v", err)
	}
	if _, err := r.hub.Report("bastu", Input{Forecast: []Window{{StartMs: r.now.UnixMilli(), EndMs: r.now.Add(time.Hour).UnixMilli(), W: 6000}}}, r.now); err != nil {
		t.Fatalf("a driver-measured part refused its own forecast: %v", err)
	}
	for i := 1; i < MaxParts; i++ {
		if _, err := r.hub.Report(string(rune('a'+i)), Input{Kind: "other"}, r.now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.hub.Report("one-too-many", Input{Kind: "other"}, r.now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a part past %d was taken: %v", MaxParts, err)
	}
}

func TestQuartersAnOwnForecastCoveredAreAnnounced(t *testing.T) {
	r := newRig(t)
	start := r.now.UnixMilli()
	in := Input{Forecast: []Window{{StartMs: start, EndMs: start + quarterMs, W: 6000}}}
	if _, err := r.hub.Report("bastu", in, r.now); err != nil {
		t.Fatal(err)
	}
	r.run(30*time.Minute, func(m int) float64 {
		if m < 15 {
			return 6000
		}
		return 0
	})
	first, _ := r.hub.QuarterParts(start, r.now)
	second, _ := r.hub.QuarterParts(start+quarterMs, r.now)
	if len(first) != 1 || !first[0].Announced || len(second) != 1 || second[0].Announced {
		t.Fatalf("first %+v, second %+v", first, second)
	}
}

func TestCoresOwnForecastIsThePartsWindows(t *testing.T) {
	r := newRig(t)
	r.hub.SetSitePhases(3)
	h := r.now.UnixMilli()
	hour := time.Hour.Milliseconds()
	in := Input{Kind: "ev_charger", ForecastUntilMs: h + 4*hour,
		Forecast: []Window{{StartMs: h + hour, EndMs: h + hour + hour/2, W: 11000}}}
	if _, err := r.hub.Report("laddbox", in, r.now); err != nil {
		t.Fatal(err)
	}
	r.read["bastu"] = 6000
	r.tracker.Sample(r.now) // a running sauna: Core alone does not guess its run
	spans := []Span{{h, h + hour}, {h + hour, h + 2*hour}, {h + 2*hour, h + 3*hour}}
	f := r.hub.Forecast(r.now, spans)
	if f[0].PartsW != 0 || f[2].PartsW != 0 {
		t.Fatalf("outside its windows: %.0f W, %.0f W", f[0].PartsW, f[2].PartsW)
	}
	if f[1].PartsW != 5500 || f[1].UnknownPhaseW != 5500 || f[1].ByName["laddbox"] != 5500 || f[1].HabitW != 0 {
		t.Fatalf("half an hour of 11 kW = %+v", f[1])
	}
	if f[1].Source != "core" || f[1].SitePhases != 3 || f[1].ImbalanceW(2000) > 1e-6 {
		t.Fatalf("source %q, site phases %d, imbalance %.0f", f[1].Source, f[1].SitePhases, f[1].ImbalanceW(2000))
	}
}

func TestADeclaredPhaseCarriesItsDraw(t *testing.T) {
	r := newRig(t)
	h := r.now.UnixMilli()
	in := Input{Phases: []int{2}, Forecast: []Window{{StartMs: h, EndMs: h + time.Hour.Milliseconds(), W: 7000}}}
	if _, err := r.hub.Report("laddbox", in, r.now); err != nil {
		t.Fatal(err)
	}
	f := r.hub.Forecast(r.now, []Span{{h, h + time.Hour.Milliseconds()}})
	if f[0].PhaseW != [3]float64{0, 7000, 0} || f[0].UnknownPhaseW != 0 {
		t.Fatalf("phases = %v, unknown %.0f", f[0].PhaseW, f[0].UnknownPhaseW)
	}
	if got := f[0].ImbalanceW(3000); math.Abs(got-14000) > 1e-6 {
		t.Fatalf("imbalance = %.0f W, want 3·(8000 − 10000/3)", got)
	}
}

func TestPartIDKeepsAPlainNameAndHashesTheRest(t *testing.T) {
	if PartID("bastu") != "bastu" {
		t.Fatal("a plain name changed")
	}
	id := PartID("Bastu hus")
	if id != PartID("Bastu hus") || !regexp.MustCompile(`^part-[0-9a-f]{16}$`).MatchString(id) || id == PartID("Bastu hu") {
		t.Fatalf("id = %q", id)
	}
}

func TestReportedPartsAreKnownAfterARestart(t *testing.T) {
	store := memStore{}
	hub := NewHub(store)
	now := time.Now()
	if _, err := hub.Report("laddbox", Input{Kind: "ev_charger", Phases: []int{1, 2, 3}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Report("bastu", Input{Kind: "other"}, now); err != nil {
		t.Fatal(err)
	}
	again := NewHub(store)
	again.Configure([]Config{{Name: "bastu", Kind: KindSauna}})
	specs := again.Specs()
	if len(specs) != 2 || specs[0].Name != "bastu" || specs[0].Kind != KindSauna ||
		specs[1].Name != "laddbox" || specs[1].Kind != KindEVCharger || len(specs[1].Phases) != 3 {
		t.Fatalf("restored %+v; the configured sauna wins", specs)
	}
	again.Clear("laddbox", true, now)
	// The sauna is configured now, so the store keeps only reported parts:
	// none, once the charger is forgotten.
	if specs := NewHub(store).Specs(); len(specs) != 0 {
		t.Fatalf("a forgotten part came back: %+v", specs)
	}
}

func TestTheLearnedStatusFollowsThePart(t *testing.T) {
	r := newRig(t)
	minutes := 52.0
	r.hub.SetLearned(map[string]LearnedStatus{"bastu": {Runs: 4, TypicalMinutes: &minutes}}, &RestPhases{Share: [3]float64{0.5, 0.25, 0.25}, Quarters: 300})
	h := r.now.UnixMilli()
	r.hub.SetNext(map[string][]Window{"bastu": {{StartMs: h - 1, EndMs: h + 1000, W: 6000}, {StartMs: h + 25*time.Hour.Milliseconds(), EndMs: h + 26*time.Hour.Milliseconds(), W: 1}}})
	st := r.hub.Statuses(r.now)
	if len(st) != 1 || st[0].Learned == nil || st[0].Learned.Runs != 4 || len(st[0].Next) != 1 {
		t.Fatalf("status = %+v", st)
	}
	if rest := r.hub.Rest(); rest == nil || rest.Share[0] != 0.5 {
		t.Fatalf("rest = %+v", rest)
	}
}

func TestAConfiguredPartGoesBeforeReportedOnes(t *testing.T) {
	store := memStore{}
	hub := NewHub(store)
	now := time.Now()
	for i := range MaxParts {
		if _, err := hub.Report(fmt.Sprintf("reported-%02d", i), Input{}, now); err != nil {
			t.Fatal(err)
		}
	}
	hub.Configure([]Config{{Name: "bastu", Kind: KindSauna}})
	specs := hub.Specs()
	if len(specs) != MaxParts || specs[0].Name != "bastu" {
		t.Fatalf("specs = %+v; the configured sauna must be listed", specs)
	}
	for _, s := range specs {
		if s.Name == fmt.Sprintf("reported-%02d", MaxParts-1) {
			t.Fatal("the last reported part by name should make room")
		}
	}
	// The record left behind no longer holds the part forgotten.
	if specs := NewHub(store).Specs(); len(specs) != MaxParts-1 {
		t.Fatalf("restored %d reported parts", len(specs))
	}
}

func TestOnlyANewForecastReplans(t *testing.T) {
	hub := NewHub(nil)
	var reasons []string
	hub.SetOnChange(func(r string) { reasons = append(reasons, r) })
	now := time.Now()
	at := now.Add(time.Hour).UnixMilli()
	in := Input{Forecast: []Window{{StartMs: at, EndMs: at + 3_600_000, W: 11_000}}}
	for range 3 {
		if _, err := hub.Report("laddbox", in, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(10 * time.Second)
	}
	in.Forecast[0].W = 7_000
	if _, err := hub.Report("laddbox", in, now); err != nil {
		t.Fatal(err)
	}
	if len(reasons) != 2 {
		t.Fatalf("replans %v; a repeated forecast must not replan", reasons)
	}
}

func TestAStoredMessageIsNotALiveDraw(t *testing.T) {
	hub := NewHub(nil)
	now := time.Now()
	if err := hub.ReportJSON("nibe", []byte(`{"kind":"heat_pump","power_w":2800}`), true, now); err != nil {
		t.Fatal(err)
	}
	st := hub.Statuses(now)
	if len(st) != 1 || st[0].Kind != KindHeatPump || st[0].Live != nil {
		t.Fatalf("status = %+v; the part is known, its old draw is not live", st)
	}
	if err := hub.ReportJSON("nibe", []byte(`{"power_w":2800}`), false, now); err != nil {
		t.Fatal(err)
	}
	if st := hub.Statuses(now); st[0].Live == nil {
		t.Fatalf("status = %+v; a fresh message is live", st)
	}
}

// A run longer than its profile still records all of its energy.
func TestALongRunKeepsAllItsEnergy(t *testing.T) {
	r := newRig(t, Config{Name: "bastu", Kind: KindWaterHeater, OnW: 500})
	r.run(time.Minute, func(int) float64 { return 0 })
	r.run(8*time.Hour, func(int) float64 { return 1000 })
	r.run(OffGrace+time.Minute, func(int) float64 { return 0 })
	runs := r.hub.PendingRuns()
	if len(runs) != 1 || math.Abs(runs[0].EnergyWh-8000) > 1 || len(runs[0].ProfileW) != MaxProfileSteps {
		t.Fatalf("runs = %+v", runs)
	}
}

// A forecast that ends inside a quarter still announces it.
func TestAQuarterStaysAnnouncedWhenItsForecastEnds(t *testing.T) {
	r := newRig(t)
	start := r.now.UnixMilli()
	in := Input{Forecast: []Window{{StartMs: start, EndMs: start + 5*60_000, W: 6000}}}
	if _, err := r.hub.Report("bastu", in, r.now); err != nil {
		t.Fatal(err)
	}
	r.run(30*time.Minute, func(int) float64 { return 6000 })
	first, _ := r.hub.QuarterParts(start, r.now)
	second, _ := r.hub.QuarterParts(start+quarterMs, r.now)
	if len(first) != 1 || !first[0].Announced || len(second) != 1 || second[0].Announced {
		t.Fatalf("first %+v, second %+v", first, second)
	}
}

// Core's fallback is what the parts' status shows when the plan counts it.
func TestThePlansFallbackIsThePartsNext(t *testing.T) {
	hub := NewHub(nil)
	now := time.Now()
	at := now.Add(time.Hour).UnixMilli()
	in := Input{Forecast: []Window{{StartMs: at, EndMs: at + 3_600_000, W: 11_000}}}
	if _, err := hub.Report("laddbox", in, now); err != nil {
		t.Fatal(err)
	}
	hub.PlanForecast(now, []Span{{StartMs: at, EndMs: at + 3_600_000}})
	st := hub.Statuses(now)
	if len(st) != 1 || len(st[0].Next) != 1 || st[0].Next[0].W != 11_000 {
		t.Fatalf("status = %+v", st)
	}
}

// A car that keeps its battery warm draws a few hundred watts through the
// charger. That is no charge, and must not teach the forecast that a charge
// is short and weak.
func TestEachKindHasItsOwnRunningThreshold(t *testing.T) {
	h := NewHub(nil)
	at := time.UnixMilli(20_000 * 86_400_000)
	report := func(name, kind string, w float64) Status {
		t.Helper()
		st, err := h.Report(name, Input{Kind: kind, PowerW: &w}, at)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	for _, c := range []struct {
		kind    string
		w       float64
		running bool
	}{
		{"ev_charger", 300, false}, {"ev_charger", 1380, true},
		{"sauna", 60, false}, {"sauna", 3000, true},
		{"heat_pump", 90, false}, {"heat_pump", 500, true},
		{"water_heater", 20, false}, {"water_heater", 1000, true},
		{"stove", 150, true}, {"", 150, true},
	} {
		if st := report("k-"+c.kind, c.kind, c.w); running(st) != c.running {
			t.Errorf("%s at %.0f W: running %v, want %v", c.kind, c.w, running(st), c.running)
		}
	}
	// A part that first reports and then says what it is.
	report("laddbox", "", 300)
	if st := report("laddbox", "ev_charger", 300); running(st) {
		t.Error("300 W counts as a charge after the part said that it is a charger")
	}
	// The configuration's own threshold wins.
	h.Configure([]Config{{Name: "bastu", Kind: KindSauna, OnW: 50}})
	h.Observe("bastu", 60, nil, at, at, time.Minute)
	for _, st := range h.Statuses(at) {
		if st.Name == "bastu" && !running(st) {
			t.Error("the configured threshold did not win")
		}
	}
}

func running(st Status) bool { return st.Live != nil && st.Live.Running }

// A sauna that is called off: an empty forecast takes the announcement back
// and leaves the rest of what the part said.
func TestAnEmptyForecastTakesTheAnnouncementBack(t *testing.T) {
	h := NewHub(nil)
	replans := 0
	h.SetOnChange(func(string) { replans++ })
	at := time.UnixMilli(20_000 * 86_400_000)
	span := []Span{{at.Add(time.Hour).UnixMilli(), at.Add(2 * time.Hour).UnixMilli()}}
	send := func(body string) {
		t.Helper()
		if err := h.ReportJSON("bastu", []byte(body), false, at); err != nil {
			t.Fatal(err)
		}
	}
	send(fmt.Sprintf(`{"kind":"sauna","forecast":[{"start_ms":%d,"end_ms":%d,"w":6000}]}`, span[0].StartMs, span[0].EndMs))
	if w := h.Forecast(at, span)[0].PartsW; w != 6000 || replans != 1 {
		t.Fatalf("announced: %.0f W, %d replans", w, replans)
	}
	send(`{"power_w":0}`) // says nothing of the forecast
	if w := h.Forecast(at, span)[0].PartsW; w != 6000 || replans != 1 {
		t.Fatalf("a reading changed the announcement: %.0f W, %d replans", w, replans)
	}
	send(`{"forecast":[]}`)
	if w := h.Forecast(at, span)[0].PartsW; w != 0 || replans != 2 {
		t.Fatalf("called off: %.0f W, %d replans", w, replans)
	}
	send(`{"forecast":[]}`)
	if st := h.Statuses(at); replans != 2 || len(st) != 1 || st[0].Kind != KindSauna || st[0].Live == nil || st[0].OwnForecast != nil {
		t.Fatalf("after calling off twice: %d replans, %+v", replans, st)
	}
}
