package energyforecast_test

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/energyforecast"
	"github.com/srcfl/ftw/go/internal/forecast"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/pvmodel"
	"github.com/srcfl/ftw/go/internal/sunpos"
)

// A new box in a Swedish winter: what do its forecasts look like on day 0,
// 1, 3, 7 and 14, while the twins learn from nothing? The weather forecast
// is taken as perfect so only the models' learning shows.

const (
	csLat, csLon = 59.33, 18.07
	csZone       = "Europe/Stockholm"
	csQuarter    = 15 * time.Minute
)

type csHouse struct {
	name     string
	heatWPC  float64 // W per °C below 18 °C
	baseW    float64 // night base
	eveningW float64
	morningW float64
}

type csWorld struct {
	start time.Time
	days  int
	kWp   float64
	cloud []float64 // per hour from start
	noise float64   // minute-scale PV variability under broken cloud, 0..1
	// measured, when set, changes what the box measures (not the truth
	// forecasts are scored against): a silent inverter, an odd day.
	measured func(t time.Time, pvW, loadW float64) (float64, float64)
	temp     []float64
	house    csHouse
}

func newCSWorld(month time.Month, days int, kWp float64, house csHouse, seed int64) *csWorld {
	loc, _ := time.LoadLocation(csZone)
	w := &csWorld{start: time.Date(2026, month, 7, 0, 0, 0, 0, loc), days: days, kWp: kWp, house: house}
	r := rand.New(rand.NewSource(seed))
	mean := -2.0
	if month >= 4 && month <= 9 {
		mean = 17
	}
	for d := 0; d < days+2; d++ {
		dayCloud := 95.0
		switch x := r.Float64(); {
		case x < 0.2:
			dayCloud = 10
		case x < 0.5:
			dayCloud = 60
		}
		mean = math.Max(mean-6, math.Min(mean+6, mean+r.NormFloat64()*2))
		for h := 0; h < 24; h++ {
			w.cloud = append(w.cloud, math.Max(0, math.Min(100, dayCloud+r.NormFloat64()*8)))
			w.temp = append(w.temp, mean+3*math.Cos(2*math.Pi*float64(h-14)/24))
		}
	}
	return w
}

func (w *csWorld) hour(t time.Time) int { return int(t.Sub(w.start) / time.Hour) }

func (w *csWorld) ghi(t time.Time) float64 {
	c := w.cloud[w.hour(t)] / 100
	return forecast.ClearSkyWm2(csLat, csLon, t) * (1 - 0.75*math.Pow(c, 3.4))
}

// pv is the true AC output of a south-facing 40° array.
func (w *csWorld) pv(t time.Time) float64 {
	y := w.kWp * sunpos.POAFromGHI(t, csLat, csLon, w.ghi(t), 40, 180) / 1000 * 0.86
	if w.noise > 0 {
		// Deterministic per minute: broken cloud swings the output most.
		c := w.cloud[w.hour(t)] / 100
		r := rand.New(rand.NewSource(t.Unix() / 60))
		y *= math.Max(0.1, 1+w.noise*4*c*(1-c)*r.NormFloat64())
	}
	return y
}

func (w *csWorld) load(t time.Time) float64 {
	h := w.house
	local := float64(t.Hour()) + float64(t.Minute())/60
	y := h.baseW + h.morningW*math.Exp(-0.5*math.Pow((local-7)/1.2, 2)) + h.eveningW*math.Exp(-0.5*math.Pow((local-18.5)/1.5, 2))
	return y + h.heatWPC*math.Max(0, 18-w.temp[w.hour(t)])
}

func (w *csWorld) features(t time.Time, origin time.Time) energyforecast.Features {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400
	home := true
	ghi, cloud, temp := w.ghi(t.Add(30*time.Minute).Truncate(time.Hour)), w.cloud[w.hour(t)], w.temp[w.hour(t)]
	avail := origin.UnixMilli()
	return energyforecast.Features{LocalDay: day, LocalWeekday: (int(t.Weekday()) + 6) % 7, LocalMinute: t.Hour()*60 + t.Minute(),
		Home: &home, GHIWm2: &ghi, CloudPct: &cloud, TempC: &temp, WeatherAvailableAtMs: &avail}
}

type csDay struct {
	truePV, trueLoad          float64 // kWh over the day
	legacyPV, legacyLoad      float64
	epPV, epLoad              float64
	epPVQuality, epLoadQ      string
	selPV, selLoad            float64
	pvMAE, loadMAE, selLdMAE  float64 // W, hourly mean of the selected forecast
	peakTruePV, peakSelPV     float64
	epPVKnown, epLoadKnown    bool
	legacyLoadMAE, epLoadMAEW float64
}

type csRun struct {
	w       *csWorld
	rated   float64
	pv      *pvmodel.Model
	load    *loadmodel.Model
	client  *energyforecast.Client
	state   []byte
	meta    energyforecast.RequestContext
	seq     int
	latestA int64
}

func newCSRun(t *testing.T, w *csWorld, rated float64, worker string) *csRun {
	r := &csRun{w: w, rated: rated, pv: pvmodel.NewModel(rated), load: loadmodel.NewModel(0.5 * 25 * 230 * 3)}
	r.load.Timezone = csZone
	if worker != "" {
		tr, err := mpc.NewProcessTransport(mpc.ProcessTransportConfig{Command: []string{worker}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tr.Close() })
		r.client = energyforecast.NewClient(tr)
		r.meta = energyforecast.RequestContext{SiteID: "cold-start", ConfigRevision: "v1",
			Config: energyforecast.Config{PV: &energyforecast.PVConfig{LatitudeDeg: csLat, LongitudeDeg: csLon}, Load: &energyforecast.LoadConfig{}}}
	}
	return r
}

// legacyPV mirrors buildSlots: with a rating the provider's rated×GHI is
// blended with the twin at 0.3 × trust; without one the twin stands alone.
func (r *csRun) legacyPV(t time.Time) float64 {
	twin := r.pv.Predict(forecast.ClearSkyWm2(csLat, csLon, t), r.w.cloud[r.w.hour(t)], t)
	if r.rated <= 0 {
		return twin
	}
	provider := r.rated * r.w.ghi(t) / 1000
	if provider == 0 {
		return 0
	}
	weight := mpc.PlannerRadiationWeight * r.pv.Trust(t)
	return (1-weight)*provider + weight*twin
}

func (r *csRun) forecastDay(t *testing.T, day int) csDay {
	return r.forecastFrom(t, r.w.start.AddDate(0, 0, day))
}

// forecastFrom forecasts the 24 h from origin.
func (r *csRun) forecastFrom(t *testing.T, origin time.Time) csDay {
	var out csDay
	var horizon []energyforecast.HorizonSlot
	for q := origin; q.Before(origin.AddDate(0, 0, 1)); q = q.Add(csQuarter) {
		horizon = append(horizon, energyforecast.HorizonSlot{Interval: energyforecast.Interval{ValidStartMs: q.UnixMilli(), ValidEndMs: q.Add(csQuarter).UnixMilli()}, Features: r.w.features(q, origin)})
	}
	var ep []energyforecast.Prediction
	if r.client != nil {
		r.seq++
		meta := r.meta
		meta.RequestID = fmt.Sprintf("p%d", r.seq)
		meta.OriginMs = max(origin.UnixMilli(), r.latestA)
		meta.State = r.state
		reply, err := r.client.Predict(context.Background(), energyforecast.PredictRequest{RequestContext: meta, Horizon: horizon})
		if err != nil {
			t.Fatalf("predict at %v: %v", origin, err)
		}
		ep = reply.Predictions
	}
	hourSel, hourTrue, hourLegLoad, hourTrueLoad, hourSelLoad, hourEPLoad := map[int]float64{}, map[int]float64{}, map[int]float64{}, map[int]float64{}, map[int]float64{}, map[int]float64{}
	out.epPVKnown, out.epLoadKnown = r.client != nil, r.client != nil
	for i, s := range horizon {
		q := time.UnixMilli(s.ValidStartMs).In(r.w.start.Location())
		mid := q.Add(csQuarter / 2)
		tp, tl := r.w.pv(mid), r.w.load(mid)
		lp, ll := r.legacyPV(mid), r.load.Predict(mid, r.w.temp[r.w.hour(mid)])
		sp, sl := lp, ll
		if i < len(ep) {
			if e := ep[i].PV; e != nil && e.Known && e.PointW != nil {
				out.epPV += *e.PointW / 4000
				out.epPVQuality = e.Quality
				sp = *e.PointW
			} else {
				out.epPVKnown = false
			}
			if e := ep[i].Load; e != nil && e.Known && e.PointW != nil {
				out.epLoad += *e.PointW / 4000
				out.epLoadQ = e.Quality
				hourEPLoad[q.Hour()] += *e.PointW / 4
				if e.Quality != "cold_start" {
					sl = *e.PointW
				}
			} else {
				out.epLoadKnown = false
			}
		}
		out.truePV += tp / 4000
		out.trueLoad += tl / 4000
		out.legacyPV += lp / 4000
		out.legacyLoad += ll / 4000
		out.selPV += sp / 4000
		out.selLoad += sl / 4000
		out.peakTruePV = math.Max(out.peakTruePV, tp)
		out.peakSelPV = math.Max(out.peakSelPV, sp)
		hourSel[q.Hour()] += sp / 4
		hourTrue[q.Hour()] += tp / 4
		hourLegLoad[q.Hour()] += ll / 4
		hourTrueLoad[q.Hour()] += tl / 4
		hourSelLoad[q.Hour()] += sl / 4
	}
	for h := 0; h < 24; h++ {
		out.pvMAE += math.Abs(hourSel[h]-hourTrue[h]) / 24
		out.legacyLoadMAE += math.Abs(hourLegLoad[h]-hourTrueLoad[h]) / 24
		out.selLdMAE += math.Abs(hourSelLoad[h]-hourTrueLoad[h]) / 24
		out.epLoadMAEW += math.Abs(hourEPLoad[h]-hourTrueLoad[h]) / 24
	}
	return out
}

// learnDay feeds one day of measurements: the PV twin each minute, the load
// twin and the worker each quarter, as the services do.
func (r *csRun) learnDay(t *testing.T, day int, skip func(q time.Time) (pvMissing, loadMissing bool)) {
	r.learnSpanSkip(t, r.w.start.AddDate(0, 0, day), 24*time.Hour, skip)
}

func (r *csRun) learnSpan(t *testing.T, from time.Time, span time.Duration) {
	r.learnSpanSkip(t, from, span, nil)
}

func (r *csRun) learnSpanSkip(t *testing.T, from time.Time, span time.Duration, skip func(q time.Time) (pvMissing, loadMissing bool)) {
	var obs []energyforecast.Observation
	for q := from; q.Before(from.Add(span)); q = q.Add(csQuarter) {
		pvMissing, loadMissing := false, false
		if skip != nil {
			pvMissing, loadMissing = skip(q)
		}
		var pvSum, loadSum float64
		for m := 0; m < 15; m++ {
			at := q.Add(time.Duration(m)*time.Minute + 30*time.Second)
			pv, load := r.w.pv(at), r.w.load(at)
			if r.w.measured != nil {
				pv, load = r.w.measured(at, pv, load)
			}
			pvSum += pv / 15
			loadSum += load / 15
			if !pvMissing {
				r.pv.Update(forecast.ClearSkyWm2(csLat, csLon, at), r.w.cloud[r.w.hour(at)], at, pv)
			}
		}
		if !loadMissing {
			r.load.Update(q.Add(csQuarter/2), loadSum, r.w.temp[r.w.hour(q)])
		}
		end := q.Add(csQuarter)
		o := energyforecast.Observation{Interval: energyforecast.Interval{ValidStartMs: q.UnixMilli(), ValidEndMs: end.UnixMilli()},
			Features: r.w.features(q, q.Add(-6*time.Hour)), AvailableAtMs: end.UnixMilli(), PVQuality: energyforecast.QualityMissing, LoadQuality: energyforecast.QualityMissing}
		if !pvMissing {
			v := pvSum
			o.PVAvailableW, o.PVQuality = &v, energyforecast.QualityGood
		}
		if !loadMissing {
			v := loadSum
			o.HouseholdLoadW, o.LoadQuality = &v, energyforecast.QualityGood
		}
		obs = append(obs, o)
	}
	if r.client == nil {
		return
	}
	r.seq++
	meta := r.meta
	meta.RequestID = fmt.Sprintf("u%d", r.seq)
	meta.OriginMs = from.Add(span).UnixMilli()
	meta.State = r.state
	reply, err := r.client.Update(context.Background(), energyforecast.UpdateRequest{RequestContext: meta, Observations: obs})
	if err != nil {
		t.Fatalf("update from %v: %v", from, err)
	}
	r.state = reply.State
	r.latestA = meta.OriginMs
}

var csHeatPump = csHouse{name: "heat pump", heatWPC: 150, baseW: 450, morningW: 900, eveningW: 1600}
var csDistrict = csHouse{name: "district heat", heatWPC: 0, baseW: 250, morningW: 500, eveningW: 900}

// TestColdStartWinterReport prints what a fresh box forecasts each day. It
// asserts nothing; the judged properties are in the tests below.
func TestColdStartWinterReport(t *testing.T) {
	if os.Getenv("FTW_COLDSTART_REPORT") == "" {
		t.Skip("set FTW_COLDSTART_REPORT=1 (and FTW_FORECAST_WORKER) for the cold-start table")
	}
	worker := os.Getenv("FTW_FORECAST_WORKER")
	month := time.December
	if os.Getenv("FTW_COLDSTART_REPORT") == "june" {
		month = time.June
	}
	for _, house := range []csHouse{csHeatPump, csDistrict} {
		for _, rated := range []float64{0, 10000, 5000, 20000} {
			w := newCSWorld(month, 22, 10000, house, 7)
			r := newCSRun(t, w, rated, worker)
			var b strings.Builder
			fmt.Fprintf(&b, "\n%s house, 10 kWp true, pv_rated_w %.0f\nday | PV kWh true/legacy/EP(q)/sel | PV hourly MAE W | load kWh true/legacy/EP(q)/sel | load hourly MAE W legacy/EP/sel\n", house.name, rated)
			for d := 0; d < 21; d++ {
				f := r.forecastDay(t, d)
				fmt.Fprintf(&b, "%2d %5.1fC | %5.1f %5.1f %5.1f(%s) %5.1f | %4.0f | %5.1f %5.1f %5.1f(%s) %5.1f | %4.0f %4.0f %4.0f\n", d, w.temp[24*d+12],
					f.truePV, f.legacyPV, f.epPV, f.epPVQuality, f.selPV, f.pvMAE,
					f.trueLoad, f.legacyLoad, f.epLoad, f.epLoadQ, f.selLoad, f.legacyLoadMAE, f.epLoadMAEW, f.selLdMAE)
				r.learnDay(t, d, nil)
			}
			t.Log(b.String())
		}
	}
}

func coldStartWorker(t *testing.T) string {
	worker := os.Getenv("FTW_FORECAST_WORKER")
	if worker == "" {
		t.Skip("set FTW_FORECAST_WORKER to an Energyplan worker with forecast protocol v1")
	}
	return worker
}

// From day 2 the load Core plans with is the worker's, within 15 % of the
// day for a heat pump home and a district heated one.
func TestColdStartSelectedLoadSettlesByDay2(t *testing.T) {
	worker := coldStartWorker(t)
	for _, house := range []csHouse{csHeatPump, csDistrict} {
		w := newCSWorld(time.December, 10, 10000, house, 7)
		r := newCSRun(t, w, 0, worker)
		for d := 0; d < 9; d++ {
			f := r.forecastDay(t, d)
			if d >= 2 && math.Abs(f.selLoad-f.trueLoad) > 0.15*f.trueLoad {
				t.Errorf("%s day %d: planned load %.1f kWh, house %.1f kWh", house.name, d, f.selLoad, f.trueLoad)
			}
			r.learnDay(t, d, nil)
		}
	}
}

// Characterises the gap a new box plans through. Six hours of measurement
// put the worker's next 24 h of load within 15 % of the house, but it calls
// that load cold_start until it has more than a day, and Core then keeps
// the generic prior (forecast_tracking.go: loadReady), which plans a heat
// pump home at 40 % of its use. A worker or Core change that closes the
// gap fails this test; then change the finding, not the threshold.
func TestColdStartWorkerLoadGoodAfterSixHoursButColdStart(t *testing.T) {
	worker := coldStartWorker(t)
	w := newCSWorld(time.December, 3, 10000, csHeatPump, 7)
	r := newCSRun(t, w, 0, worker)
	r.learnSpan(t, w.start, 6*time.Hour)
	f := r.forecastFrom(t, w.start.Add(6*time.Hour))
	if math.Abs(f.epLoad-f.trueLoad) > 0.15*f.trueLoad {
		t.Fatalf("worker load after 6 h: %.1f kWh, house %.1f kWh", f.epLoad, f.trueLoad)
	}
	if f.epLoadQ != "cold_start" || f.selLoad > 0.5*f.trueLoad {
		t.Fatalf("gap closed: worker %q, Core plans %.1f of %.1f kWh", f.epLoadQ, f.selLoad, f.trueLoad)
	}
}

// Characterises a sticky first-week fault: one summer day the inverter
// reads 0 W as a good value (a wrong register, or panels under snow, which
// only the legacy twin knows as covered). The worker's PV then stays more
// than 15 % low for the week after. If this fails the worker forgets such a
// day; change the finding.
func TestColdStartWorkerCarriesAZeroPVDay(t *testing.T) {
	worker := coldStartWorker(t)
	run := func(zeroDay bool) []float64 {
		w := newCSWorld(time.June, 11, 10000, csHeatPump, 7)
		w.noise = 0.5
		if zeroDay {
			w.measured = func(at time.Time, pv, load float64) (float64, float64) {
				if at.Sub(w.start) >= 24*time.Hour && at.Sub(w.start) < 48*time.Hour {
					return 0, load
				}
				return pv, load
			}
		}
		r := newCSRun(t, w, 0, worker)
		var out []float64
		for d := 0; d < 10; d++ {
			f := r.forecastDay(t, d)
			out = append(out, f.epPV)
			r.learnDay(t, d, nil)
		}
		return out
	}
	clean, zero := run(false), run(true)
	var ratio float64
	for d := 3; d < 10; d++ {
		ratio += zero[d] / clean[d] / 7
	}
	if ratio > 0.85 {
		t.Fatalf("days 3-9 PV after a zero day at %.0f %% of a clean start: the worker no longer carries it", 100*ratio)
	}
	t.Logf("days 3-9 PV after a zero day: %.0f %% of a clean start", 100*ratio)
}

// Characterises the legacy twin's winter blindness: at Stockholm's latitude
// on the shortest day the clear-sky model never reaches the 50 W/m² gate,
// so the twin predicts 0 W and learns nothing (model.go Predict and
// Update). Real clear-sky irradiance at that sun is about twice the model's.
func TestColdStartLegacyTwinBlindAtMidwinter(t *testing.T) {
	day := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	m := pvmodel.NewModel(10000)
	for min := 0; min < 1440; min++ {
		at := day.Add(time.Duration(min) * time.Minute)
		cs := forecast.ClearSkyWm2(csLat, csLon, at)
		if m.Update(cs, 0, at, 2000) || m.Predict(cs, 0, at) > 0 {
			t.Fatalf("the twin sees the sun at %s (clear sky %.0f W/m²): the gate or the clear-sky model changed", at.Format("15:04"), cs)
		}
	}
}
