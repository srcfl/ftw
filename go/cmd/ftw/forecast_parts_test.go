package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/energyforecast"
	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/mpc"
)

// partsRig is a hub with a sauna on phase 1 measured by its driver, and the
// household's phases from the site meter, sampled each minute up to the
// wall clock: the adapter reads the hub at time.Now().
type partsHubRig struct {
	hub     *consumers.Hub
	tracker *consumers.Tracker
	at      time.Time
	sauna   float64
}

func newPartsHubRig(t *testing.T) *partsHubRig {
	t.Helper()
	r := &partsHubRig{hub: consumers.NewHub(nil)}
	// As from a driver, a reading is a little older than its sample.
	r.tracker = consumers.NewTracker(r.hub, func(string, string) (consumers.Reading, bool) {
		return consumers.Reading{W: r.sauna, At: r.at.Add(-8 * time.Second)}, true
	}, func() ([3]float64, time.Time, bool) {
		return [3]float64{400 + r.sauna, 300, 300}, r.at, true
	})
	r.tracker.SetMeters([]consumers.Config{{Name: "bastu", Kind: consumers.KindSauna, OnW: 500, Phases: []int{1}}})
	return r
}

// sample runs the tracker each minute from `from` until `to`, the sauna
// drawing w(at).
func (r *partsHubRig) sample(from, to time.Time, w func(time.Time) float64) {
	for r.at = from; !r.at.After(to); r.at = r.at.Add(time.Minute) {
		r.sauna = w(r.at)
		r.tracker.Sample(r.at)
	}
}

func TestPartsUpdateRetriesWithoutThePartsTheWorkerRefuses(t *testing.T) {
	r := newPartsHubRig(t)
	now := time.Now()
	start := now.Truncate(15 * time.Minute).Add(-2 * time.Hour)
	r.sample(start, now, func(at time.Time) float64 {
		if since := at.Sub(start); since >= 5*time.Minute && since < 35*time.Minute {
			return 6000
		}
		return 0
	})
	if len(r.hub.PendingRuns()) != 1 {
		t.Fatal("no finished run to send")
	}
	var sent []map[string]any
	w := &rustForecast{partsSupported: true, client: energyforecast.NewClient(hostForecastExchange(func(_ context.Context, p []byte) ([]byte, error) {
		req, reply := hostForecastReply(p)
		sent = append(sent, req)
		if req["parts"] != nil {
			return json.Marshal(map[string]any{"ok": false, "op": "forecast", "version": 1, "request_id": req["request_id"],
				"error": map[string]any{"code": "invalid_request", "message": "invalid run"}})
		}
		return json.Marshal(reply)
	}))}
	w.SetParts(r.hub)
	obs := partsObservation(start.Add(time.Hour)) // after the run
	_, err := w.updateWithParts(context.Background(), energyforecast.UpdateRequest{RequestContext: energyforecast.RequestContext{
		RequestID: "r", SiteID: "s", ConfigRevision: "c", OriginMs: obs.AvailableAtMs, Config: rustForecastConfig(hostForecastSite())},
		Observations: []energyforecast.Observation{obs}}, now)
	if err != nil {
		t.Fatalf("the house did not learn without the parts: %v", err)
	}
	if len(sent) != 2 || sent[0]["parts"] == nil || sent[0]["runs"] == nil || sent[1]["parts"] != nil || sent[1]["runs"] != nil {
		t.Fatalf("sent %d requests; want one with the parts, then one without", len(sent))
	}
	first := sent[0]["observations"].([]any)[0].(map[string]any)
	second := sent[1]["observations"].([]any)[0].(map[string]any)
	if first["parts"] == nil || first["household_phase_w"] == nil || second["parts"] != nil || second["household_phase_w"] != nil {
		t.Fatalf("observation parts: first %v, retry %v", first["parts"], second["parts"])
	}
	if len(r.hub.PendingRuns()) != 0 {
		t.Fatal("a refused run is sent again")
	}
}

func TestPartsUpdateWithoutTheFeatureSendsNoParts(t *testing.T) {
	r := newPartsHubRig(t)
	var sent map[string]any
	w := &rustForecast{client: energyforecast.NewClient(hostForecastExchange(func(_ context.Context, p []byte) ([]byte, error) {
		req, reply := hostForecastReply(p)
		sent = req
		return json.Marshal(reply)
	}))}
	w.SetParts(r.hub)
	now := time.Now()
	obs := partsObservation(now.Truncate(15 * time.Minute).Add(-15 * time.Minute))
	if _, err := w.updateWithParts(context.Background(), energyforecast.UpdateRequest{RequestContext: energyforecast.RequestContext{
		RequestID: "r", SiteID: "s", ConfigRevision: "c", OriginMs: obs.AvailableAtMs, Config: rustForecastConfig(hostForecastSite())},
		Observations: []energyforecast.Observation{obs}}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent["parts"]; ok {
		t.Fatal("parts sent to a worker without load_parts")
	}
	if _, _, err := w.PredictParts(context.Background(), hostForecastSite(), nil, now, nil, nil); err == nil {
		t.Fatal("a worker without load_parts forecast the parts")
	}
}

// The real worker learns a sauna's run and the household's phases from
// what Core measured, and forecasts a run that has begun.
func TestPartsNativeLearnAndForecast(t *testing.T) {
	st := hostForecastDB(t)
	w := learningNative(t, st)
	if !w.partsSupported {
		t.Skip("the worker has no load_parts")
	}
	r := newPartsHubRig(t)
	w.SetParts(r.hub)
	site := hostForecastSite()
	now := time.Now()
	start := now.Truncate(15 * time.Minute).Add(-6 * time.Hour)
	saunaAt := func(at time.Time) float64 {
		if since := at.Sub(start); since >= 2*time.Hour && since < 2*time.Hour+45*time.Minute {
			return 6000
		}
		return 2
	}
	r.sample(start, now.Add(-time.Minute), saunaAt)
	for q := start; !q.Add(15 * time.Minute).After(now); q = q.Add(15 * time.Minute) {
		o := forecasting.Observation{StartMS: q.UnixMilli(), EndMS: q.Add(15 * time.Minute).UnixMilli(), AvailableAtMS: q.Add(15 * time.Minute).UnixMilli(),
			LoadW: 1000 + saunaAt(q.Add(7*time.Minute)), LoadKnown: true, Quality: "complete", ConfigVersion: site.Revision}
		if err := w.Update(context.Background(), site, o, nil, false); err != nil {
			t.Fatalf("update %s: %v", q.UTC().Format(time.Kitchen), err)
		}
	}
	if left := r.hub.PendingRuns(); len(left) != 0 {
		t.Fatalf("runs not learned: %+v", left)
	}
	status := r.hub.Statuses(now)
	if len(status) != 1 || status[0].Learned == nil || status[0].Learned.Runs != 1 {
		t.Fatalf("learned = %+v", status[0].Learned)
	}
	if rest := r.hub.Rest(); rest == nil || rest.Quarters < 10 || rest.Share[0] <= rest.Share[1] {
		t.Fatalf("rest phases = %+v; the rest draws most on L1", rest)
	}

	// The sauna starts now.
	r.sample(now, now, func(time.Time) float64 { return 6000 })
	hour := now.Truncate(time.Hour)
	var slots []mpc.Slot
	for i := range 4 {
		slots = append(slots, mpc.Slot{StartMs: hour.Add(time.Duration(i) * time.Hour).UnixMilli(), LenMin: 60, LoadW: 1000})
	}
	f, _, err := w.PredictParts(context.Background(), site, slots, now, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 4 || f[0].Source != "energyplan" || f[0].SitePhases != 3 {
		t.Fatalf("forecast = %+v", f)
	}
	if f[0].PartsW < 3000 || f[0].ByName["bastu"] != f[0].PartsW || f[0].PhaseW[0] < 3000 {
		t.Fatalf("a sauna that has begun: %+v", f[0])
	}
	if f[3].PartsW > 1000 {
		t.Fatalf("the run is over in three hours: %.0f W", f[3].PartsW)
	}
	if f[0].ImbalanceW(slots[0].LoadW) <= 0 {
		t.Fatal("a sauna on L1 leaves the phases balanced")
	}
}

// partsObservation is a quarter from start with nothing measured.
func partsObservation(start time.Time) energyforecast.Observation {
	return energyforecast.Observation{Interval: energyforecast.Interval{ValidStartMs: start.UnixMilli(), ValidEndMs: start.Add(15 * time.Minute).UnixMilli()},
		Features: rustFeatures(start, hostForecastSite(), true, nil), AvailableAtMs: start.Add(15 * time.Minute).UnixMilli(),
		LoadQuality: energyforecast.QualityMissing, PVQuality: energyforecast.QualityMissing}
}

func TestThePartsGateNeedsAWeekOfClearlyWorseErrors(t *testing.T) {
	for _, c := range []struct {
		hours, days  int
		parts, house float64
		want         string
	}{
		{72, 4, 1000, 950, ""},      // within the margin
		{72, 4, 1000, 800, "house"}, // clearly worse
		{24, 1, 1000, 500, ""},      // too little evidence
		{72, 4, 800, 1000, ""},      // better
	} {
		pick := pickPartsSource(forecasting.PooledPairMetric{Samples: c.hours, Hours: c.hours, Days: c.days, ChampionMAEW: c.parts, CandidateMAEW: c.house})
		if pick.Source != c.want {
			t.Errorf("%+v: source %q, want %q", c, pick.Source, c.want)
		}
	}
	var choice forecastSourceChoice
	choice.Parts[1] = partsSourcePick{Source: "house", Samples: 90, Hours: 72, Days: 4, PartsMAEW: 1000.4, HouseMAEW: 800}
	choice.Parts[4] = partsSourcePick{Samples: 90, Hours: 72, Days: 4, PartsMAEW: 700, HouseMAEW: 900}
	score := partsScore(choice)
	if len(score) != 2 || score[0].Lead != "1-3h" || score[0].Source != "core" || score[0].PartsMAEW != 1000 ||
		score[1].Lead != "12-24h" || score[1].Source != "energyplan" {
		t.Fatalf("score = %+v", score)
	}
}

// Where the parts scored worse the plan keeps the house forecast, but what a
// part announced still counts, less what the house already holds for it.
func TestAnAnnouncementCountsWhereThePartsScoredWorse(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	f := primaryFixture(at, func(_ context.Context, payload []byte) ([]byte, error) {
		req, reply := primaryHostForecastReply(payload)
		if req["action"] == "predict" && req["parts"] != nil {
			for _, row := range reply["predictions"].([]any) {
				row.(map[string]any)["parts"] = map[string]any{"w": 7000, "habit_w": 1300, "phase_w": []float64{6000, 0, 0},
					"unknown_phase_w": 1000, "rest_share": []float64{0.5, 0.25, 0.25}, "by_part": []any{
						map[string]any{"id": "bastu", "w": 6000, "habit_w": 300}, map[string]any{"id": "nibe", "w": 1000, "habit_w": 1000}}}
			}
		}
		return json.Marshal(reply)
	})
	w := f.candidate.(*rustForecast)
	w.partsSupported = true
	hub := consumers.NewHub(nil)
	w.SetParts(hub)
	slots := trackerSlots(at, 8)
	sauna := consumers.Input{Kind: "sauna", Phases: []int{1}, Forecast: []consumers.Window{{StartMs: slots[5].StartMs, EndMs: slots[7].StartMs, W: 6000}}}
	if _, err := hub.Report("bastu", sauna, at); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Report("nibe", consumers.Input{Kind: "heat_pump"}, at); err != nil {
		t.Fatal(err)
	}
	parts, announced, err := w.PredictParts(context.Background(), hostForecastSite(), slots, at, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var choice forecastSourceChoice
	choice.Parts[1].Source = "house" // 1–3 h: from slot 4
	plan := planParts(choice, at.UnixMilli(), slots, parts, announced)
	for i, want := range []float64{7700, 7700, 7700, 7700, 2000, 7700, 7700, 2000} {
		if got := plan[i].LoadW(2000); got != want {
			t.Errorf("slot %d plans %.0f W, want %.0f", i, got, want)
		}
	}
	if s := plan[5]; s.Source != "core" || s.ByName["bastu"] != 6000 || len(s.ByName) != 1 || s.PhaseW[0] != 6000 || s.ImbalanceW(2000) <= 0 {
		t.Errorf("announced sauna = %+v", s)
	}
}

// The tracker gives the planner the worker's parts and archives the house
// forecast with them in it as series "parts", beside the champion.
func TestTrackerForecastsAndArchivesTheParts(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	f := primaryFixture(at, func(_ context.Context, payload []byte) ([]byte, error) {
		req, reply := primaryHostForecastReply(payload)
		if req["action"] == "predict" && req["parts"] != nil {
			for _, row := range reply["predictions"].([]any) {
				row.(map[string]any)["parts"] = map[string]any{"w": 2000, "habit_w": 200, "phase_w": []float64{2000, 0, 0},
					"unknown_phase_w": 0, "rest_share": []float64{0.5, 0.25, 0.25}, "by_part": []any{map[string]any{"id": "bastu", "w": 2000, "habit_w": 200}}}
			}
		}
		return json.Marshal(reply)
	})
	f.candidate.(*rustForecast).partsSupported = true
	hub := consumers.NewHub(nil)
	if _, err := hub.Report("bastu", consumers.Input{Kind: "sauna", Phases: []int{1}}, at); err != nil {
		t.Fatal(err)
	}
	f.candidate.(*rustForecast).SetParts(hub)
	f.parts = hub
	in := f.Snapshot(at, trackerWeather(at, at))
	if in.Parts == nil {
		t.Fatal("no parts forecast")
	}
	base := in.Resolve(context.Background(), trackerSlots(at, 4))
	parts := in.Parts(at, base)
	if len(parts) != 4 || parts[0].Source != "energyplan" || parts[0].PartsW != 2000 || parts[0].ByName["bastu"] != 2000 {
		t.Fatalf("parts = %+v", parts)
	}
	if st := hub.Statuses(at); len(st[0].Next) != 4 || st[0].Next[0].W != 2000 {
		t.Fatalf("next = %+v", st[0].Next)
	}
	in.Record(base, base, nil, "decision", at.Add(time.Second).UnixMilli())
	issue := (<-f.queue).issue
	if err := issue.Validate(); err != nil {
		t.Fatal(err)
	}
	champion, withParts := primarySeries(t, issue, "champion"), primarySeries(t, issue, "parts")
	// The in-flight slot carries the measured load, with what runs in it.
	if withParts.Points[0].LoadW != champion.Points[0].LoadW {
		t.Fatalf("in-flight parts series load = %.0f W, champion %.0f W", withParts.Points[0].LoadW, champion.Points[0].LoadW)
	}
	if withParts.Points[1].LoadW != champion.Points[1].LoadW-200+2000 {
		t.Fatalf("parts series load = %.0f W, champion %.0f W", withParts.Points[1].LoadW, champion.Points[1].LoadW)
	}
}
