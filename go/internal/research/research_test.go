package research

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/state"
)

var stockholm = mustLoc("Europe/Stockholm")

func mustLoc(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func ptr(v float64) *float64 { return &v }

// fakeSource holds a site with data from firstDay on: load 800 W, PV 2 kW
// from 10 to 14, a battery charging 1 kW at night, an EV at 3.7 kW from 18
// to 20, hourly prices, a forecast issued at every quarter and a plan at
// every quarter.
type fakeSource struct {
	firstDay time.Time
	noPlans  bool
}

func (f fakeSource) has(ms int64) bool { return ms >= f.firstDay.UnixMilli() }

func hourOf(ms int64) int { return time.UnixMilli(ms).In(stockholm).Hour() }

func (f fakeSource) LoadForecastObservations(_ context.Context, since, until int64) ([]forecasting.Observation, error) {
	var out []forecasting.Observation
	for s := since; s+SlotMS <= until; s += SlotMS {
		if !f.has(s) {
			continue
		}
		pv := 0.0
		if h := hourOf(s); h >= 10 && h < 14 {
			pv = 2000
		}
		out = append(out, forecasting.Observation{StartMS: s, EndMS: s + SlotMS, AvailableAtMS: s + SlotMS, LoadW: 800, PVW: pv, LoadKnown: true, PVKnown: true, Quality: "measured", ConfigVersion: "c1"})
	}
	return out, nil
}

func (f fakeSource) LoadArchivedForecastObservations(context.Context, int64, int64) ([]forecasting.Observation, error) {
	return nil, nil
}

func (f fakeSource) LoadHistoryContext(_ context.Context, since, until int64, _ int) ([]state.HistoryPoint, error) {
	var out []state.HistoryPoint
	for s := since; s <= until; s += 60_000 {
		if !f.has(s) {
			continue
		}
		h := hourOf(s)
		pv, bat, ev := 0.0, 0.0, 0.0
		if h >= 10 && h < 14 {
			pv = -2000
		}
		if h < 4 {
			bat = 1000
		}
		if h >= 18 && h < 20 {
			ev = 3700
		}
		load := 800.0
		out = append(out, state.HistoryPoint{TsMs: s + 59_000, FirstMS: s, ResolutionMS: 60_000, N: 6,
			GridW: load + bat + ev + pv, PVW: pv, BatW: bat, LoadW: load, BatSoC: 0.5})
	}
	return out, nil
}

func (f fakeSource) LoadPrices(_ string, since, until int64) ([]state.PricePoint, error) {
	var out []state.PricePoint
	for s := since - since%3_600_000; s < until; s += 3_600_000 {
		if !f.has(s) {
			continue
		}
		out = append(out, state.PricePoint{Zone: "SE4", SlotTsMs: s, SlotLenMin: 60, TotalOreKwh: 150 + float64(hourOf(s)), SpotOreKwh: 50 + float64(hourOf(s)), FetchedAtMs: s - 86_400_000})
	}
	return out, nil
}

func (f fakeSource) LoadForecasts(int64, int64) ([]state.ForecastPoint, error) { return nil, nil }

func (f fakeSource) LatestForecastIssueAt(_ context.Context, notBefore, at int64) (forecasting.Issue, bool, error) {
	origin := at - at%SlotMS
	if origin < notBefore || !f.has(origin) {
		return forecasting.Issue{}, false, nil
	}
	issue := forecasting.Issue{ID: "x", DecisionID: "secret-decision", OriginMS: origin, IssuedAtMS: origin, Site: &forecasting.SiteContext{SiteID: "secret-site", Latitude: 55.6, Longitude: 13.0}}
	var points []forecasting.Point
	for j := 0; j < 193; j++ {
		s := origin + int64(j)*SlotMS
		points = append(points, forecasting.Point{StartMS: s, EndMS: s + SlotMS, LoadW: 900, PVW: 1000, LoadKnown: true, PVKnown: true,
			LoadBand: forecasting.Band{LowW: 900 - 1.28155*100, HighW: 900 + 1.28155*100}})
	}
	issue.Series = []forecasting.Series{{Name: "legacy_shadow", Points: points[:1]}, {Name: "champion", Points: points}}
	issue.Weather = []forecasting.Weather{{StartMS: origin, EndMS: origin + 48*3_600_000, AvailableAtMS: origin - 1, Source: "met", TempC: ptr(4.25), CloudPct: ptr(70), GHIWm2: ptr(120)}}
	return issue, true, nil
}

func (f fakeSource) LoadDiagnosticAt(ts int64) (*state.DiagnosticRow, error) {
	if f.noPlans {
		return nil, nil
	}
	at := ts - ts%SlotMS
	if !f.has(at) {
		return nil, nil
	}
	type slot struct {
		SlotStartMs int64   `json:"slot_start_ms"`
		SlotEndMs   int64   `json:"slot_end_ms"`
		PVW         float64 `json:"pv_w"`
		LoadW       float64 `json:"load_w"`
		BatteryW    float64 `json:"battery_w"`
		GridW       float64 `json:"grid_w"`
		SoC         float64 `json:"soc"`
		CostOre     float64 `json:"cost_ore"`
		Reason      string  `json:"reason"`
	}
	var slots []slot
	soc := 0.5
	for j := 0; j < 48; j++ { // hourly plan slots
		s := at + int64(j)*3_600_000
		soc += 0.04
		slots = append(slots, slot{SlotStartMs: s, SlotEndMs: s + 3_600_000, PVW: -1200, LoadW: 800, BatteryW: 2000, GridW: 1600, SoC: soc, CostOre: 40, Reason: "charge at Pappas laddbox"})
	}
	body, _ := json.Marshal(map[string]any{
		"decision_id": "secret-decision", "computed_at_ms": at, "total_cost_ore": 1234.567, "zone": "SE4", "loadpoint_id": "pappas-laddbox",
		"solver": map[string]any{"engine": "energyplan", "status": "optimal"},
		"params": map[string]any{"mode": "self_consumption", "initial_soc": 0.5, "soc_min": 0.1, "soc_max": 0.95, "capacity_wh": 10240,
			"max_charge_w": 5000, "max_discharge_w": 5000, "charge_efficiency": 0.95, "discharge_efficiency": 0.95},
		"slots": slots,
	})
	return &state.DiagnosticRow{DiagnosticSummary: state.DiagnosticSummary{TsMs: at}, JSON: string(body)}, nil
}

func (f fakeSource) OldestHistoryMS(context.Context) (int64, error) {
	return f.firstDay.UnixMilli(), nil
}

func testSite() SiteShape {
	return SiteShape{FuseW: 17250, BatteryWh: 10000, SoCMin: 0.1, SoCMax: 1, Drivers: []string{"sungrow", "easee"},
		HasLocation: true, Latitude: 55.61, Longitude: 13.02, HasEVCharger: true, DemandPerKW: 8150}
}

func buildDay(t *testing.T, src fakeSource, day time.Time) Episode {
	t.Helper()
	in, err := Gather(context.Background(), src, day, Inputs{ResearchID: strings.Repeat("ab", 16), CoreVersion: "0.175.0", Zone: "SE4", Location: stockholm, Site: testSite()})
	if err != nil {
		t.Fatal(err)
	}
	ep, reason := Build(in)
	if reason != "" {
		t.Fatalf("Build refused: %s", reason)
	}
	return ep
}

func TestBuildEpisode(t *testing.T) {
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, stockholm)
	ep := buildDay(t, fakeSource{firstDay: day.AddDate(0, 0, -3)}, day)

	if ep.EpisodeID != "ftw-abababab-d20261120" || ep.Regime != "real_se4" || ep.StartMS != day.UnixMilli() {
		t.Fatalf("identity = %s %s %d", ep.EpisodeID, ep.Regime, ep.StartMS)
	}
	if ep.Coverage.Load != 1 || ep.Coverage.Price != 1 || ep.Coverage.Forecast != 1 || ep.DataResolutionMin != 15 {
		t.Fatalf("coverage = %+v, resolution %d", ep.Coverage, ep.DataResolutionMin)
	}
	if ep.ActualLoadW[0] != 800 || ep.ActualPVW[4*11] != 2000 || ep.ActualPVW[0] != 0 {
		t.Fatalf("actuals: load %v pv %v/%v", ep.ActualLoadW[0], ep.ActualPVW[44], ep.ActualPVW[0])
	}
	if ep.PriceBuyOre[4*13+2] != 163 || ep.PriceSellOre[4*13+2] != 63 {
		t.Fatalf("prices at 13:30 = %v/%v", ep.PriceBuyOre[54], ep.PriceSellOre[54])
	}
	// Measured: PV positive, battery charging at night, EV from the balance.
	m := ep.Measured
	if m.PVW[44] != 2000 || m.BatteryW[4] != 1000 || math.Abs(m.EVW[4*18+1]-3700) > 1e-9 || math.Abs(m.EVW[4]) > 1e-9 || m.BatterySoC[0] != 0.5 {
		t.Fatalf("measured pv %v bat %v ev %v/%v soc %v", m.PVW[44], m.BatteryW[4], m.EVW[73], m.EVW[4], m.BatterySoC[0])
	}
	// Snapshots: one per hour, made at the decision slot, sigma from the band.
	if len(ep.ForecastIssues) != 24 {
		t.Fatalf("snapshots = %d", len(ep.ForecastIssues))
	}
	snap := ep.ForecastIssues["8"]
	if snap.OriginOffsetMin != 0 || snap.LoadW[0] != 900 || math.Abs(snap.LoadSigmaW[0]-100) > 1e-9 || math.Abs(snap.PVSigmaW[0]-300) > 1e-9 {
		t.Fatalf("snapshot 8 = offset %d load %v σ %v pvσ %v", snap.OriginOffsetMin, snap.LoadW[0], snap.LoadSigmaW[0], snap.PVSigmaW[0])
	}
	if len(ep.ForecastLoadW) != DaySlots || len(ep.ActualLoadW) != DaySlots || ep.ForecastLoadW[95] != 900 || len(snap.LoadW) != HorizonSlots {
		t.Fatalf("lengths %d/%d, flattened forecast at 95 = %v", len(ep.ForecastLoadW), len(ep.ActualLoadW), ep.ForecastLoadW[95])
	}
	if !ep.Weather.Causal || ep.Weather.TempC[0] != 4.25 || len(ep.Weather.CloudPct) != WeatherSlots || ep.Weather.CloudPct[191] != 70 {
		t.Fatalf("weather = %+v", ep.Weather.TempC[:2])
	}
	// Plans: hourly plan slots spread over quarters, cost split, SoC a line.
	plan, ok := ep.Plans["0"]
	if !ok || len(ep.Plans) != 24 || plan.Engine != "energyplan" || plan.Mode != "self_consumption" {
		t.Fatalf("plans = %d, plan 0 = %+v", len(ep.Plans), plan.Engine)
	}
	if plan.BatteryW[0] != 2000 || plan.PVW[0] != 1200 || plan.CostOre[0] != 10 || math.Abs(plan.SoC[0]-0.51) > 1e-9 || math.Abs(plan.SoC[3]-0.54) > 1e-9 {
		t.Fatalf("plan 0 slot 0: bat %v pv %v cost %v soc %v/%v", plan.BatteryW[0], plan.PVW[0], plan.CostOre[0], plan.SoC[0], plan.SoC[3])
	}
	if ep.Site.ParamsSource != "plan" || ep.Site.Battery.CapacityWh != 10240 || ep.Site.MaxImportW != 17250 || *ep.Site.Battery.InitialSoC != 0.5 {
		t.Fatalf("site = %+v", ep.Site)
	}
	if c := ep.Site.WeatherCell; c == nil || c.SouthDeg != 55.5 || c.WestDeg != 13 {
		t.Fatalf("weather cell = %+v", c)
	}
	if !ep.Site.Meta.HasPV || !ep.Site.Meta.HasEV || !ep.Site.Meta.HasDemandTariff || ep.Site.Meta.Month != 11 {
		t.Fatalf("meta = %+v", ep.Site.Meta)
	}
	if ep.Outcome.Slots != 96 || ep.Outcome.ImportWh <= 0 {
		t.Fatalf("outcome = %+v", ep.Outcome)
	}
	data, err := json.Marshal(Envelope{Schema: SchemaName, ResearchID: strings.Repeat("ab", 16), Episodes: []Episode{ep}})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckForbidden(data); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"secret", "pappas", "Pappas", "55.61", "13.02"} {
		if strings.Contains(string(data), leak) {
			t.Fatalf("upload carries %q", leak)
		}
	}
	if path := os.Getenv("RESEARCH_EPISODE_OUT"); path != "" {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSnapshotRefusesTheFuture(t *testing.T) {
	at := time.Date(2026, 11, 20, 2, 0, 0, 0, stockholm).UnixMilli()
	issue, _, _ := fakeSource{firstDay: time.UnixMilli(at - 86_400_000)}.LatestForecastIssueAt(context.Background(), 0, at)
	issue.IssuedAtMS = at + 1
	if _, ok := snapshot(issue, at); ok {
		t.Fatal("snapshot used a forecast issued after the decision")
	}
	if _, ok := planAt(PlanRecord{ComputedAtMS: at + 1, JSON: "{}"}, at); ok {
		t.Fatal("plan computed after the decision was used")
	}
}

func TestThinDayGoesEmptyDayDoesNot(t *testing.T) {
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, stockholm)
	base := Inputs{ResearchID: strings.Repeat("ab", 16), Zone: "SE4", Location: stockholm, Site: testSite()}
	// Data from 18:00: a quarter of the day still goes, with its coverage.
	in, err := Gather(context.Background(), fakeSource{firstDay: day.Add(18 * time.Hour)}, day, base)
	if err != nil {
		t.Fatal(err)
	}
	ep, reason := Build(in)
	if reason != "" || ep.Coverage.Load != 0.25 || !math.IsNaN(ep.ActualLoadW[0]) {
		t.Fatalf("thin day: reason %q coverage %v", reason, ep.Coverage.Load)
	}
	// Data only from the next day: nothing to send.
	in, err = Gather(context.Background(), fakeSource{firstDay: day.Add(24 * time.Hour)}, day, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, reason := Build(in); reason != "no readings that day" {
		t.Fatalf("empty day: reason %q", reason)
	}
}

func TestHourlyHistoryFillsFourSlots(t *testing.T) {
	t0 := time.Date(2026, 1, 5, 0, 0, 0, 0, stockholm).UnixMilli()
	rows := []state.HistoryPoint{{TsMs: t0 + 3_599_000, FirstMS: t0, ResolutionMS: 3_600_000, N: 360, GridW: 1200, PVW: 0, BatW: 0, LoadW: 1200, BatSoC: 0.4}}
	m, load, res := measure(rows, t0)
	if res != 60 || m.GridW[3] != 1200 || load[0] != 1200 || !math.IsNaN(m.GridW[4]) {
		t.Fatalf("resolution %d grid %v/%v load %v", res, m.GridW[3], m.GridW[4], load[0])
	}
}

func TestSeriesEncoding(t *testing.T) {
	data, _ := json.Marshal(struct {
		W Watts
		O Ore
		F Fraction
	}{Watts{1.4, math.NaN(), -0.2}, Ore{12.345, 3}, Fraction{0.12345}})
	if got := string(data); got != `{"W":[1,null,0],"O":[12.35,3],"F":[0.123]}` {
		t.Fatalf("encoded %s", got)
	}
}

func TestCheckForbidden(t *testing.T) {
	if err := CheckForbidden([]byte(`{"a":[{"b":{"Latitude":1}}]}`)); err == nil {
		t.Fatal("nested Latitude passed")
	}
	if err := CheckForbidden([]byte(`{"south_deg":55.5,"lat_cell":1}`)); err != nil {
		t.Fatal(err)
	}
}

// receiver records what reaches it and answers with status.
type receiver struct {
	mu       sync.Mutex
	status   int
	posts    []Envelope
	deletes  []string
	authKeys []string
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	r.authKeys = append(r.authKeys, key)
	switch req.Method {
	case http.MethodDelete:
		r.deletes = append(r.deletes, ResearchID(key))
	case http.MethodPost:
		z, err := gzip.NewReader(req.Body)
		if err != nil || req.Header.Get("Content-Encoding") != "gzip" {
			http.Error(w, `{"error":"bad gzip"}`, 400)
			return
		}
		body, _ := io.ReadAll(z)
		var env Envelope
		if err := json.Unmarshal(body, &env); err != nil {
			http.Error(w, `{"error":"bad json"}`, 400)
			return
		}
		if env.ResearchID != ResearchID(key) {
			http.Error(w, `{"error":"id"}`, 403)
			return
		}
		if r.status == 0 || r.status == 200 {
			r.posts = append(r.posts, env)
		}
	}
	if r.status != 0 {
		w.WriteHeader(r.status)
		fmt.Fprint(w, `{"error":"refused for test"}`)
	}
}

type memKV map[string]string

func (m memKV) LoadConfig(k string) (string, bool) { v, ok := m[k]; return v, ok }
func (m memKV) SaveConfig(k, v string) error       { m[k] = v; return nil }

func newSharer(t *testing.T, kv memKV, rcv *receiver, now time.Time, src fakeSource) *Sharer {
	t.Helper()
	srv := httptest.NewServer(rcv)
	t.Cleanup(srv.Close)
	s, err := New(Options{KV: kv, Source: src, Zone: func() string { return "SE4" }, Location: func() *time.Location { return stockholm },
		Site: testSite, CoreVersion: "0.175.0", Endpoint: srv.URL + "/v1", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func days(env Envelope) []string {
	var out []string
	for _, ep := range env.Episodes {
		out = append(out, ep.EpisodeID[len(ep.EpisodeID)-8:])
	}
	return out
}

func TestShareSendsNewestThenBacklogThenEachNewDay(t *testing.T) {
	kv, rcv := memKV{}, &receiver{}
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, stockholm)
	src := fakeSource{firstDay: time.Date(2026, 11, 10, 12, 0, 0, 0, stockholm), noPlans: true}
	s := newSharer(t, kv, rcv, now, src)
	ctx := context.Background()

	if more, err := s.Step(ctx); more || err != nil || len(rcv.posts) != 0 {
		t.Fatalf("sent before the owner said yes: %v %v %d", more, err, len(rcv.posts))
	}
	st, err := s.SetSharing(true)
	if err != nil || !st.Sharing || len(st.ResearchID) != 32 || st.StopDeletes {
		t.Fatalf("status %+v err %v", st, err)
	}
	for i := 0; i < 20; i++ {
		more, err := s.Step(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	if len(rcv.posts) < 2 {
		t.Fatalf("posts = %d", len(rcv.posts))
	}
	if got := days(rcv.posts[0]); len(got) != 1 || got[0] != "20261129" {
		t.Fatalf("first upload = %v, want the newest closed day 29 Nov", got)
	}
	seen := map[string]bool{}
	for _, p := range rcv.posts {
		for _, d := range days(p) {
			if seen[d] {
				t.Fatalf("day %s sent twice", d)
			}
			seen[d] = true
		}
	}
	// 10 Nov starts at noon and still goes, half full; 10 to 29 Nov go.
	if len(seen) != 20 || !seen["20261110"] || !seen["20261129"] {
		t.Fatalf("days sent = %d %v", len(seen), seen)
	}
	if st := s.Status(); !st.BackfillDone || st.SentEpisodes != 20 || !st.Asked {
		t.Fatalf("status = %+v", st)
	}

	// The next morning one new day goes.
	s.opts.Now = func() time.Time { return now.Add(24 * time.Hour) }
	before := len(rcv.posts)
	if _, err := s.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rcv.posts) != before+1 || days(rcv.posts[before])[0] != "20261130" {
		t.Fatalf("next day upload = %v", rcv.posts[before:])
	}

	// No: the days sent stay, the box forgets the key and nothing more goes.
	id := s.Status().ResearchID
	sent := len(rcv.posts)
	if _, err := s.SetSharing(false); err != nil {
		t.Fatal(err)
	}
	if more, err := s.Step(ctx); more || err != nil {
		t.Fatalf("work left after no: %v %v", more, err)
	}
	if len(rcv.deletes) != 0 || len(rcv.posts) != sent {
		t.Fatalf("after no: deletes %v, posts %d, want none and %d", rcv.deletes, len(rcv.posts), sent)
	}
	if st := s.Status(); st.Sharing || st.ResearchID != "" || st.DeletesPending != 0 || kv[keyKey] != "" || kv[keepsKey] != "" {
		t.Fatalf("after no: %+v", st)
	}

	// A new yes starts a new id that does not join the old days.
	st, err = s.SetSharing(true)
	if err != nil || st.ResearchID == "" || st.ResearchID == id {
		t.Fatalf("second yes: %+v %v, old id %s", st, err, id)
	}
}

// oldKey is a key made before off kept the days: it has no keepsKey.
const oldKey = "0101010101010101010101010101010101010101010101010101010101010101"

func TestKeyFromBeforeKeepsItsDeletePromise(t *testing.T) {
	kv, rcv := memKV{keyKey: oldKey, askedKey: "1"}, &receiver{}
	s := newSharer(t, kv, rcv, time.Date(2026, 11, 30, 9, 0, 0, 0, stockholm), fakeSource{firstDay: time.Date(2026, 11, 29, 0, 0, 0, 0, stockholm), noPlans: true})
	if st := s.Status(); !st.Sharing || !st.StopDeletes {
		t.Fatalf("old key: %+v", st)
	}
	if _, err := s.SetSharing(false); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.Sharing || st.DeletesPending != 1 {
		t.Fatalf("after no: %+v", st)
	}
	if _, err := s.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rcv.deletes) != 1 || rcv.deletes[0] != ResearchID(oldKey) || len(rcv.posts) != 0 {
		t.Fatalf("deletes %v posts %d, want one delete for the old id", rcv.deletes, len(rcv.posts))
	}
	// The next yes makes a key under the new rule.
	if st, err := s.SetSharing(true); err != nil || st.StopDeletes {
		t.Fatalf("new key: %+v %v", st, err)
	}
}

func TestShareKeepsDaysOnServerTrouble(t *testing.T) {
	kv, rcv := memKV{}, &receiver{status: 503}
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, stockholm)
	s := newSharer(t, kv, rcv, now, fakeSource{firstDay: time.Date(2026, 11, 20, 0, 0, 0, 0, stockholm), noPlans: true})
	if _, err := s.SetSharing(true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Step(context.Background()); err == nil {
		t.Fatal("503 was not an error")
	}
	if kv[forwardKey] != "2026-11-28" || s.Status().SentEpisodes != 0 || s.Status().LastError == "" {
		t.Fatalf("cursor moved on 503: %q %+v", kv[forwardKey], s.Status())
	}
	rcv.status = 400
	if _, err := s.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if kv[forwardKey] != "2026-11-29" {
		t.Fatalf("a refused day held the queue: %q", kv[forwardKey])
	}
}

func TestDeleteRetriesUntilConfirmed(t *testing.T) {
	kv, rcv := memKV{keyKey: oldKey, askedKey: "1"}, &receiver{status: 500}
	s := newSharer(t, kv, rcv, time.Now(), fakeSource{firstDay: time.Now()})
	key := kv[keyKey]
	if _, err := s.SetSharing(false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Step(context.Background()); err == nil || s.Status().DeletesPending != 1 {
		t.Fatal("failed delete was dropped")
	}
	rcv.status = 0
	if _, err := s.Step(context.Background()); err != nil || s.Status().DeletesPending != 0 {
		t.Fatalf("delete not confirmed: %v", err)
	}
	if rcv.authKeys[len(rcv.authKeys)-1] != key {
		t.Fatal("delete did not use the old key")
	}
}

func TestNotNowEndsTheQuestion(t *testing.T) {
	kv, rcv := memKV{}, &receiver{}
	s := newSharer(t, kv, rcv, time.Now(), fakeSource{firstDay: time.Now()})
	if st := s.Status(); st.Asked || st.Sharing {
		t.Fatalf("fresh box: %+v", st)
	}
	st, err := s.SetSharing(false)
	if err != nil || !st.Asked || st.Sharing || st.DeletesPending != 0 {
		t.Fatalf("not now: %+v %v", st, err)
	}
}
