package main

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/energyforecast"
	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/modelstate"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestForecastOccupancySnapshotSurvivesIntentChange(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	tracker := trackerFixture(at)
	away := true
	tracker.away = func(time.Time) bool { return away }
	inputs := tracker.Snapshot(at, trackerWeather(at, at))
	away = false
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
