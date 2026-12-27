package main

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/energyforecast"
	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/modelstate"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestForecastOccupancySnapshotSurvivesIntentChange(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	tracker := trackerFixture(at)
	setAway(t, tracker, at, time.Time{})
	inputs := tracker.Snapshot(at, trackerWeather(at, at))
	if err := tracker.load.SetProfile(loadmodel.ProfileHome); err != nil {
		t.Fatal(err)
	}
	slots := trackerSlots(at, 4)
	inputs.Record(slots, slots, nil, "occupancy-frozen", at.UnixMilli())
	job := <-tracker.queue
	if len(job.issue.Occupancy) != 193 {
		t.Fatalf("captured quarter count=%d", len(job.issue.Occupancy))
	}
	for _, row := range job.issue.Occupancy {
		if row.Home || row.AvailableAtMS > job.issue.OriginMS {
			t.Fatalf("live intent or future knowledge entered archive: %+v", row)
		}
		if row.AvailableAtMS > job.issue.LatestInputMS {
			t.Fatal("latest input precedes occupancy feature")
		}
	}
	if err := job.issue.Validate(); err != nil {
		t.Fatal(err)
	}
}

// setAway says at the moment at that the house is empty until until.
func setAway(t *testing.T, f *forecastTracker, at, until time.Time) {
	t.Helper()
	f.load.Clock = func() time.Time { return at }
	if err := f.load.SetProfileUntil(loadmodel.ProfileAway, until); err != nil {
		t.Fatal(err)
	}
}

// An owner who is away until a time gets a plan for an empty house until then
// and for a lived-in one after. The worker answers with home use, marked cold,
// for a house it has not seen empty: that must not become the plan, not even
// when its errors at home were the smaller ones.
func TestAwayReachesThePlanUntilTheReturn(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	back := at.Add(30 * time.Minute)
	awayQuality := "cold_start"
	var request energyforecast.PredictRequest
	f := primaryFixture(at, func(_ context.Context, p []byte) ([]byte, error) {
		if err := json.Unmarshal(p, &request); err != nil {
			t.Fatal(err)
		}
		_, reply := primaryHostForecastReply(p)
		for i, row := range reply["predictions"].([]any) {
			if !*request.Horizon[i].Home {
				row.(map[string]any)["load"].(map[string]any)["quality"] = awayQuality
			}
		}
		return json.Marshal(reply)
	})
	f.errors = forecastErrorsAtLead(pairedForecastErrors(t, f.site().Revision, at, 72,
		forecastPair{energyplanPV: 2000, legacyPV: 2000, energyplanLoad: 1100, legacyLoad: 3000}), 30*time.Minute)
	setAway(t, f, at, back)

	in := f.Snapshot(at, trackerWeather(at, at))
	if away, home := in.Load(at), in.Load(back); away <= 0 || away > home/2 {
		t.Fatalf("older forecast: away %.0f W, home %.0f W", away, home)
	}
	base := trackerSlots(at, 4)
	for i := range base {
		base[i].LoadW = in.Load(time.UnixMilli(base[i].StartMs))
	}
	got := in.Resolve(context.Background(), base)
	for i, slot := range got {
		away := i < 2
		if home := *request.Horizon[i].Home; home == away {
			t.Fatalf("quarter %d reached the worker as home=%v", i, home)
		}
		if away && slot.LoadW != base[i].LoadW {
			t.Fatalf("quarter %d: planned %.0f W of home use for an empty house", i, slot.LoadW)
		}
		if want := 1100 + 100*float64(i); !away && slot.LoadW != want {
			t.Fatalf("quarter %d after the return: planned %.0f W, want the worker's %.0f", i, slot.LoadW, want)
		}
	}

	awayQuality = "learning" // it has seen the house empty
	for i, slot := range f.Snapshot(at, trackerWeather(at, at)).Resolve(context.Background(), base) {
		if want := 1100 + 100*float64(i); slot.LoadW != want {
			t.Fatalf("quarter %d: planned %.0f W, want the learned %.0f", i, slot.LoadW, want)
		}
	}
}

type learningCandidate struct {
	trackingCandidate
	loads []string
}

func (c *learningCandidate) Update(_ context.Context, _ forecastSite, o forecasting.Observation, _ *state.ForecastPoint, away bool) error {
	what := "home"
	if away {
		what = "away"
	}
	if !o.LoadKnown {
		what = "no load"
	}
	if !o.PVKnown {
		what += ", no sun"
	}
	c.loads = append(c.loads, what)
	return nil
}

// A quarter in which someone leaves or comes home is part of both. It teaches
// the worker about the sun, and nothing about the house.
func TestMixedQuarterTeachesTheWorkerNoLoad(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	f := trackerFixture(at)
	c := &learningCandidate{}
	f.candidate = c
	setAway(t, f, at.Add(20*time.Minute), at.Add(46*time.Minute))
	for i := 0; i < 5; i++ {
		start := at.Add(time.Duration(i) * 15 * time.Minute)
		o := forecasting.Observation{StartMS: start.UnixMilli(), EndMS: start.Add(15 * time.Minute).UnixMilli(), LoadKnown: true, LoadW: 900, PVKnown: true}
		job := newObservationJob(o, f.site(), f.load.Away())
		if err := f.updateObservation(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		if !job.observation.LoadKnown {
			t.Fatal("the archive lost a measured load")
		}
	}
	if want := []string{"home", "no load", "away", "no load", "home"}; !reflect.DeepEqual(c.loads, want) {
		t.Fatalf("the worker was taught %q, want %q", c.loads, want)
	}
}

// The real worker, through the host: weeks at home, then an empty house. The
// plan drops at once and the worker takes over once it has seen a day of it.
func TestAwayNativeWorkerLearnsTheEmptyHouse(t *testing.T) {
	binary := os.Getenv("FTW_FORECAST_WORKER")
	if binary == "" {
		t.Skip("set FTW_FORECAST_WORKER for the native away forecast")
	}
	worker, err := newRustForecast(hostForecastDB(t), binary)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	left := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	f := trackerFixture(left)
	site := hostForecastSite()
	f.site, f.candidate = func() forecastSite { return site }, worker
	const homeW, emptyW = 1500.0, 180.0
	observe := func(from, to time.Time, w float64) {
		t.Helper()
		for at := from; at.Before(to); at = at.Add(15 * time.Minute) {
			end := at.Add(15 * time.Minute).UnixMilli()
			o := forecasting.Observation{StartMS: at.UnixMilli(), EndMS: end, AvailableAtMS: end, LoadKnown: true, LoadW: w, ConfigVersion: site.Revision, Quality: "complete"}
			if err := worker.Update(context.Background(), site, o, nil, f.load.Away().At(at)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The day's mean planned use while away and after the return, and how
	// many of the away quarters the worker supplied.
	plan := func(now, back time.Time) (awayW, homeAgainW float64, learned int) {
		t.Helper()
		f.clock = func() time.Time { return now }
		in := f.Snapshot(now, trackerWeather(now, now))
		base := trackerSlots(now, 96)
		for i := range base {
			base[i].LoadW = in.Load(time.UnixMilli(base[i].StartMs))
		}
		var n, m float64
		for i, slot := range in.Resolve(context.Background(), base) {
			if time.UnixMilli(slot.StartMs).Before(back) {
				awayW, n = awayW+slot.LoadW, n+1
				if slot.LoadW != base[i].LoadW {
					learned++
				}
			} else {
				homeAgainW, m = homeAgainW+slot.LoadW, m+1
			}
		}
		return awayW / max(n, 1), homeAgainW / max(m, 1), learned
	}

	observe(left.AddDate(0, 0, -21), left, homeW)
	back := left.Add(12 * time.Hour)
	setAway(t, f, left, back)
	awayW, homeAgainW, _ := plan(left, back)
	t.Logf("leaving: %.0f W while away, %.0f W after the return", awayW, homeAgainW)
	if awayW > homeW/2 || homeAgainW < homeW*0.9 {
		t.Fatalf("plan at departure: %.0f W away, %.0f W home again", awayW, homeAgainW)
	}

	back = left.AddDate(0, 0, 5)
	setAway(t, f, left, back)
	for day := 1; day <= 4; day++ {
		now := left.AddDate(0, 0, day)
		observe(now.AddDate(0, 0, -1), now, emptyW)
		w, _, learned := plan(now, back)
		t.Logf("after %d empty days: %.0f W, %d of 96 quarters from the worker", day, w, learned)
		if day == 4 && (math.Abs(w-emptyW) > 40 || learned == 0) {
			t.Fatalf("after %d days the plan expects %.0f W in a house that draws %.0f", day, w, emptyW)
		}
	}
	if _, homeAgainW, _ = plan(back.Add(-12*time.Hour), back); homeAgainW < homeW*0.9 {
		t.Fatalf("the empty days changed home use to %.0f W", homeAgainW)
	}
}

func TestRustForecastOccupancyRejectsGapBeforeWorker(t *testing.T) {
	start := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	issue := hostForecastIssue(start, start, 1)
	issue.Occupancy = []forecasting.Occupancy{{StartMS: start.UnixMilli(), EndMS: start.Add(15 * time.Minute).UnixMilli(), AvailableAtMS: start.UnixMilli(), Home: false}}
	called := false
	r := &rustForecast{client: energyforecast.NewClient(hostForecastExchange(func(context.Context, []byte) ([]byte, error) { called = true; return nil, nil }))}
	if _, err := r.Predict(context.Background(), hostForecastSite(), issue, nil, nil); err == nil || called {
		t.Fatal("missing archived occupancy defaulted to current home profile")
	}
}

func TestRustForecastNativeOccupancyReplayAfterIntentChange(t *testing.T) {
	binary := os.Getenv("FTW_FORECAST_WORKER")
	if binary == "" {
		t.Skip("set FTW_FORECAST_WORKER for native occupancy replay")
	}
	st := hostForecastDB(t)
	site := hostForecastSite()
	site.HasLocation = false
	worker, err := newRustForecast(st, binary)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	origin := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	// Different measured profiles make replacing captured absence observable.
	for day := 16; day > 0; day-- {
		at := origin.AddDate(0, 0, -day)
		away := day%2 == 0
		load := 4000.0
		if away {
			load = 200
		}
		o := forecasting.Observation{StartMS: at.UnixMilli(), EndMS: at.Add(15 * time.Minute).UnixMilli(), AvailableAtMS: at.Add(15 * time.Minute).UnixMilli(), LoadKnown: true, LoadW: load, ConfigVersion: site.Revision, Quality: "complete"}
		if err = worker.Update(context.Background(), site, o, nil, away); err != nil {
			t.Fatal(err)
		}
	}
	frozen := worker.Snapshot()
	issue := hostForecastIssue(origin, origin, 1)
	awayAtIssue := map[int64]bool{}
	for i := 0; i < 4; i++ {
		at := origin.Add(time.Duration(i) * 15 * time.Minute).UnixMilli()
		awayAtIssue[at] = true
	}
	first, err := worker.Predict(context.Background(), site, issue, frozen, awayAtIssue)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range first.Occupancy {
		if row.AvailableAtMS > first.LatestInputMS {
			t.Fatal("candidate latest input precedes occupancy feature")
		}
	}
	applyForecastBands(&first, nil)
	if err = st.SaveForecastIssue(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	archived, err := st.LoadForecastIssues(context.Background(), 0, time.Now().Add(time.Hour).UnixMilli(), 10)
	if err != nil || len(archived) != 1 {
		t.Fatalf("archive read: %d %v", len(archived), err)
	}
	replayIssue := archived[0]
	var opaque json.RawMessage
	for _, model := range replayIssue.Models {
		if model.Name == "energyplan" {
			opaque, err = st.LoadForecastModelState(context.Background(), model.StateID)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(opaque) == 0 {
		t.Fatal("missing archived native model")
	}
	replaySite := forecastSite{SiteID: replayIssue.Site.SiteID, Revision: replayIssue.ConfigVersion, LearningRevision: replayIssue.Site.LearningRevision, Timezone: replayIssue.Site.Timezone, HasLocation: replayIssue.Site.HasLocation, Latitude: replayIssue.Site.Latitude, Longitude: replayIssue.Site.Longitude}
	replayRaw, err := json.Marshal(savedForecastState{SiteID: replaySite.SiteID, ConfigRevision: rustConfigRevision(replaySite), LatestAvailableMS: replayIssue.Models[0].UpdatedAtMS, State: opaque})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := newRustForecast(st, binary)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	// The caller now says home. Archived features must take precedence.
	replay, err := restarted.Predict(context.Background(), replaySite, replayIssue, replayRaw, map[int64]bool{})
	if err != nil {
		t.Fatal(err)
	}
	applyForecastBands(&replay, nil)
	if !reflect.DeepEqual(first.Series, replay.Series) || !reflect.DeepEqual(first.Occupancy, replay.Occupancy) {
		t.Fatal("archived absence changed after restart/current intent change")
	}
	homeIssue := issue
	home, err := restarted.Predict(context.Background(), site, homeIssue, frozen, map[int64]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(home.Series[0].Points[0].LoadW, first.Series[0].Points[0].LoadW) {
		t.Fatal("fixture did not distinguish home and away predictions")
	}
}

func TestForecastPendingIdentityCannotUseSavedModels(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	f := trackerFixture(at)
	pending := trackerSite()
	pending.IdentityPending = true
	f.site = func() forecastSite { return pending }
	// A warm saved model far above any household prior.
	st := hostForecastDB(t)
	learned := loadmodel.NewModel(4000)
	learned.Timezone, learned.Samples, learned.LastMs = pending.Timezone, 1000, at.Add(-time.Hour).UnixMilli()
	learned.HeatingW_per_degC, learned.HasTemperature, learned.LastTemperatureC = 2000, true, -20
	for i := range learned.Bucket {
		learned.Bucket[i] = loadmodel.Bucket{Mean: 40000, Samples: 30, Days: 30, LastMs: learned.LastMs}
	}
	saved, err := modelstate.Wrap(loadmodel.FeatureHash(), learned)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConfig("loadmodel/state_utc:"+string(loadmodel.ProfileHome), saved); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConfig("loadmodel/timezone", pending.Timezone); err != nil {
		t.Fatal(err)
	}
	f.load = loadmodel.NewService(st, f.tele, "site", 4000, 0)
	f.load.SetAnnualBase(9000, false) // configuration, not learning
	if f.load.Predict(at) < 100000 {
		t.Fatal("fixture did not restore the learned model")
	}
	f.configMu = &sync.RWMutex{}
	refreshes := 0
	f.refreshIdentity = func() {
		if !f.configMu.TryLock() {
			t.Fatal("identity refresh runs under config read lock")
		}
		f.configMu.Unlock()
		refreshes++
	}
	candidateRead := false
	f.candidate = &trackingCandidate{onSnapshot: func() { candidateRead = true }}
	in := f.Snapshot(at, trackerWeather(at, at))
	if in.Weather == nil || len(in.Weather) != 0 || in.PV != nil || in.Record != nil || candidateRead {
		t.Fatal("unconfirmed hardware used or archived a saved model")
	}
	// The house still draws power: plan with an unlearned house at the
	// configured annual level, never with zero load.
	if in.Load == nil {
		t.Fatal("pending identity left the planner without house load")
	}
	unlearned := loadmodel.NewService(nil, telemetry.NewStore(), "site", 4000, 0)
	if err := unlearned.SetTimezone(pending.Timezone); err != nil {
		t.Fatal(err)
	}
	unlearned.SetAnnualBase(9000, false)
	generic := loadmodel.NewModel(0)
	generic.Timezone = pending.Timezone
	for _, ts := range []time.Time{at, at.Add(6 * time.Hour), at.Add(30 * time.Hour)} {
		got, want := in.Load(ts), unlearned.Predict(ts)
		if !(got > 0) || got != want {
			t.Fatalf("pending load at %s = %.0f W, want unlearned %.0f W", ts, got, want)
		}
		if got == generic.PredictNoTemp(ts) {
			t.Fatal("pending load ignored the configured annual base")
		}
	}
	if f.load.Predict(at) < 100000 {
		t.Fatal("pending snapshot changed the learned model")
	}
	// Pending startup must not touch live telemetry or the archive either.
	f.tele = nil
	f.store = nil
	f.observe(context.Background())
	if refreshes != 2 {
		t.Fatalf("identity refreshes=%d want2", refreshes)
	}
}

func TestForecastPlansAgainOnceWhenIdentityIsConfirmed(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	f := trackerFixture(at)
	site := trackerSite()
	site.IdentityPending = true
	f.site = func() forecastSite { return site }
	var reasons []string
	f.setReplan(func(reason string) { reasons = append(reasons, reason) })

	f.observe(context.Background())
	f.Snapshot(at, trackerWeather(at, at))
	f.observe(context.Background())
	f.observe(context.Background())
	if len(reasons) != 0 {
		t.Fatalf("planned again while the identity was pending: %v", reasons)
	}

	site.IdentityPending = false
	f.observe(context.Background())
	f.observe(context.Background())
	if !reflect.DeepEqual(reasons, []string{"site_identity_confirmed"}) {
		t.Fatalf("replans after the identity was confirmed = %v, want one", reasons)
	}

	// Inputs captured after the proof need no second plan.
	site.IdentityPending = true
	f.Snapshot(at, trackerWeather(at, at))
	site.IdentityPending = false
	f.Snapshot(at, trackerWeather(at, at))
	f.observe(context.Background())
	if len(reasons) != 1 {
		t.Fatalf("planned again with confirmed inputs: %v", reasons)
	}
}
