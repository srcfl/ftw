//go:build unix

package site

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/srcfl/ftw/go/internal/forecast"
	"github.com/srcfl/ftw/go/internal/modelstate"
	"github.com/srcfl/ftw/go/internal/pvmodel"
	"github.com/srcfl/ftw/go/internal/state"
)

// The winter scenarios: what owners met in December 2026. Panels under snow
// whose inverter goes silent or answers 0 W, and FTW restarting for an
// update meanwhile. Their history checks are small and their own; the
// general check of stored history against the house's record belongs to
// a verdict of its own.
func init() {
	scenarios = append(scenarios,
		scenario{name: "w1-25", dir: "w1-pv-silent-daylight-restart-25A", minutes: 24,
			run: func(c *runCtx) (map[string]any, error) { return w1(c, 25) }, judge: judgeW1,
			known: map[string]string{"Solar stored as 0 W once the held PV has run out, before the restart": "the power " +
				"rows mark PV missing while a PV source is silent in daylight (cmd/ftw/main.go:4464); #2393 counts it as 0 W " +
				"only in the source intervals behind Home use, so Solar has a gap until a restart"},
			// The silent inverter's last 1.5 kW counts through the watchdog
			// (60 s) and the 2 min hold: about 75 Wh of solar the panels
			// never made in the day's total.
			tolerate: map[string]string{histNotTwice: histInverterOutHeld}},
		scenario{name: "w2-25", dir: "w2-snow-covered-panels-25A", minutes: 145,
			run: func(c *runCtx) (map[string]any, error) { return w2(c, 25) }, judge: judgeW2},
		scenario{name: "w3-25", dir: "w3-restart-pv-battery-25A", minutes: 18,
			run: func(c *runCtx) (map[string]any, error) { return w3(c, 25) }, judge: judgeW3},
	)
	provenance["w1-25"] = struct {
		catalog []string
		sources []string
	}{nil, []string{"https://github.com/srcfl/ftw/pull/2393", "community report, v0.199.1-beta.1: a Growatt silent under snow left Home use with gaps"}}
	provenance["w2-25"] = struct {
		catalog []string
		sources []string
	}{nil, []string{"https://github.com/srcfl/ftw/pull/2394", "owners in the north, December 2026: no grid charging for sun that will not come"}}
	provenance["w3-25"] = struct {
		catalog []string
		sources []string
	}{nil, []string{"https://github.com/srcfl/ftw/pull/2393", "an update restarts Core while the house runs"}}
}

// lonForNoon is the longitude where the sun stands highest in h hours: a
// run anywhere and at any hour has daylight at the site it places there.
// The equation of time (at most 16 min) is left out.
func lonForNoon(now time.Time, h float64) float64 {
	t := now.UTC().Add(time.Duration(h * float64(time.Hour)))
	utcH := float64(t.Hour()) + float64(t.Minute())/60
	lon := math.Mod(15*(12-utcH)+540, 360) - 180
	return math.Round(lon*1000) / 1000
}

// clearSkyRows is 48 h of cloudless hourly rows from the hour before now,
// as met.no and FTW's forecast service store them, fetched now.
func clearSkyRows(w *rigWeather) []state.ForecastPoint {
	now := time.Now()
	from := now.Truncate(time.Hour).Add(-time.Hour)
	var pts []state.ForecastPoint
	for i := 0; i < 48; i++ {
		at := from.Add(time.Duration(i) * time.Hour)
		cloud, temp := 0.0, -5.0
		pv := forecast.EstimatePVW(w.lat, w.lon, at.Add(30*time.Minute), &cloud, w.ratedW)
		pts = append(pts, state.ForecastPoint{SlotTsMs: at.UnixMilli(), SlotLenMin: 60, CloudCoverPct: &cloud,
			TempC: &temp, PVWEstimated: &pv, Source: "met_no", FetchedAtMs: now.UnixMilli()})
	}
	return pts
}

// seedClearSky writes the clear-sky rows into the forecast cache beside
// path before FTW starts, so its first plan has a forecast.
func seedClearSky(path string, w *rigWeather) error {
	st, err := state.Open(path)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.SaveForecasts(clearSkyRows(w))
}

// refreshClearSky writes them again while FTW runs, as its forecast
// service does every 3 h. FTW trains only on weather fetched after its
// learning revision settled, a few seconds after the start.
func (st *stack) refreshClearSky() error {
	db, err := sql.Open("sqlite", filepath.Join(st.rundir, "cache.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	for _, p := range clearSkyRows(st.spec.weather) {
		if _, err := db.Exec(`INSERT INTO forecasts (slot_ts_ms, slot_len_min, cloud_cover_pct, temp_c, pv_w_estimated, source, fetched_at_ms)
			VALUES (?,?,?,?,?,?,?) ON CONFLICT (slot_ts_ms) DO UPDATE SET slot_len_min=excluded.slot_len_min,
			cloud_cover_pct=excluded.cloud_cover_pct, temp_c=excluded.temp_c, solar_wm2=NULL,
			pv_w_estimated=excluded.pv_w_estimated, source=excluded.source, fetched_at_ms=excluded.fetched_at_ms`,
			p.SlotTsMs, p.SlotLenMin, *p.CloudCoverPct, *p.TempC, *p.PVWEstimated, p.Source, p.FetchedAtMs); err != nil {
			return fmt.Errorf("refresh the forecast: %w", err)
		}
	}
	return nil
}

// keep saves what FTW answers on path in the run directory as name.
func (st *stack) keep(path, name string) error {
	raw, err := call("GET", st.ftw+path, nil, nil)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(st.rundir, name), raw, 0o644)
}

// keepHistory saves FTW's stored power history of the last hour
// (history.json): Home use, Solar and their quality, as a chart reads them.
func (st *stack) keepHistory() error {
	st.mark("history")
	return st.keep("/api/history?range=1h&points=200", "history.json")
}

// historyEnd is where the judged history ends: the last minute that had
// closed when the rig kept it. The minute in progress is partial.
func (d *runData) historyEnd() float64 {
	if t, ok := d.marks["history"]; ok {
		return t - 60
	}
	return d.marks["end"] - 60
}

func (d *runData) history() []historyRow {
	var h struct {
		Items []historyRow `json:"items"`
	}
	b, _ := os.ReadFile(filepath.Join(d.dir, "history.json"))
	json.Unmarshal(b, &h)
	return h.Items
}

// rowsIn is the history rows that end in [t0, t1), seconds.
func rowsIn(rows []historyRow, t0, t1 float64) []historyRow {
	var out []historyRow
	for _, r := range rows {
		if t := float64(r.Ts) / 1000; t0 <= t && t < t1 {
			out = append(out, r)
		}
	}
	return out
}

// widestGap is the longest time between two stored rows in [t0, t1), and
// when it began: a stretch of history with no row at all.
func widestGap(rows []historyRow, t0, t1 float64) (gap, at float64) {
	in := rowsIn(rows, t0, t1)
	for i := 1; i < len(in); i++ {
		if g := float64(in[i].Ts-in[i-1].Ts) / 1000; g > gap {
			gap, at = g, float64(in[i-1].Ts)/1000-t0
		}
	}
	return gap, at
}

// rowStats counts the rows whose Home use is missing, not an estimate, off
// the house's truth by more than 5 % + 50 W, and whose Solar is not 0 W.
type rowStats struct {
	Rows       int            `json:"rows"`
	LoadNull   int            `json:"load_null"`
	LoadOff    int            `json:"load_off"`
	PVNull     int            `json:"pv_null"`
	PVNotZero  int            `json:"pv_not_zero"`
	Quality    map[string]int `json:"quality"`
	LoadMinMax [2]float64     `json:"load_min_max"`
}

func statsOf(rows []historyRow, truthW float64) rowStats {
	s := rowStats{Rows: len(rows), Quality: map[string]int{}, LoadMinMax: [2]float64{math.Inf(1), math.Inf(-1)}}
	for _, r := range rows {
		s.Quality[r.Quality]++
		if r.LoadW == nil {
			s.LoadNull++
		} else {
			s.LoadMinMax[0], s.LoadMinMax[1] = math.Min(s.LoadMinMax[0], *r.LoadW), math.Max(s.LoadMinMax[1], *r.LoadW)
			if math.Abs(*r.LoadW-truthW) > 0.05*truthW+50 {
				s.LoadOff++
			}
		}
		switch {
		case r.PVW == nil:
			s.PVNull++
		case math.Abs(*r.PVW) >= 1:
			s.PVNotZero++
		}
	}
	for i, v := range s.LoadMinMax {
		if math.IsInf(v, 0) {
			s.LoadMinMax[i] = 0
		}
		s.LoadMinMax[i] = math.Round(s.LoadMinMax[i])
	}
	return s
}

// restart stops FTW as an update does (SIGTERM), waits downS and starts it
// again, marking ftw_stop and ftw_up.
func (st *stack) restart(downS float64) error {
	st.mark("ftw_stop")
	st.stopFTW(syscall.SIGTERM)
	sleepS(downS)
	st.mark("ftw_start")
	if err := st.startFTW(); err != nil {
		return err
	}
	st.mark("ftw_up")
	return nil
}

// ---- W1. PV silent in daylight under snow, and a restart meanwhile ----

// w1: a PV-only inverter (1.5 kW) beside the hybrid, in full daylight at
// the site. Snow: the panels give nothing and the inverter goes silent
// (Modbus timeouts), as Growatt, Solis string, SMA, Fronius and Huawei do
// without DC power, while the site meter reads. Eight minutes later FTW
// restarts for an update and never hears the inverter again.
func w1(c *runCtx, fuse float64) (map[string]any, error) {
	const houseAmp, solarW = 4.0, 1500.0
	lon := lonForNoon(time.Now(), 0.25)
	// The panels are declared (pv_rated_w), so history expects their PV,
	// as on a box whose owner entered them.
	spec := stackSpec{fuseA: fuse, loadsW: houseA(houseAmp), socPct: 50, solarW: solarW,
		weather: &rigWeather{provider: "none", lat: -10, lon: lon, ratedW: solarW}}
	err := with(c, spec, func(st *stack) error {
		// Long enough for measured rows of Home use and Solar.
		sleepS(360)
		st.mark("snow")
		zero := 0.0
		if err := st.event(houseEvent{Do: "pv", Device: "solar", PVW: &zero}); err != nil {
			return err
		}
		if err := st.event(houseEvent{Do: "silence", Device: "solar"}); err != nil {
			return err
		}
		// The held value runs out in about 3 min; then 5 min of 0 W.
		sleepS(480)
		if err := st.restart(20); err != nil {
			return err
		}
		sleepS(420)
		if err := st.keepHistory(); err != nil {
			return err
		}
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "w1", "fuse": fuse, "house_a": houseAmp, "house_w": 3 * houseAmp * volt,
		"solar_w": solarW, "lat": -10, "lon": lon, "down_s": 20}, err
}

// judgeW1: the minutes the silent inverter's last value is held, and the
// restart's, keep Home use; once the held value has run out Home use is
// the house's and Solar is 0 W; no stretch of history is missing across the
// restart; Home use is shown live.
//
// The inverter's last reading counts as live until the watchdog (60 s), and
// history holds it 2 min more, so Home use reads the PV too high for about
// 3 min after the snow by design (held_too_high_s). The judged window starts
// 240 s after the snow.
func judgeW1(d *runData) (metrics, []criterion) {
	tSnow, tStop, tUp, t1 := d.marks["snow"], d.marks["ftw_stop"], d.marks["ftw_up"], d.marks["end"]
	truth, solar := d.metaF("house_w"), d.metaF("solar_w")
	rows, tH := d.history(), d.historyEnd()
	from := tSnow + 240
	sunny := 0
	for _, r := range rowsIn(rows, tSnow-3600, tSnow-30) {
		if r.PVW != nil && *r.PVW <= -0.8*solar {
			sunny++
		}
	}
	all := statsOf(rowsIn(rows, tSnow, tH), truth)
	// A row is stamped at its minute's last reading: the first after tUp
	// may hold the seconds before the stop too, so "after" starts a minute
	// later.
	beforeRestart, afterRestart := statsOf(rowsIn(rows, from, tStop), truth), statsOf(rowsIn(rows, tUp+60, tH), truth)
	judged := statsOf(rowsIn(rows, from, tH), truth)
	heldHigh := 0.0
	for _, r := range rowsIn(rows, tSnow, tH) {
		if r.LoadW != nil && *r.LoadW > truth+0.5*solar {
			heldHigh += float64(r.ResolutionMS) / 1000
		}
	}
	gap, gapAt := widestGap(rows, tSnow, tH)
	res := 0.0
	for _, r := range rows {
		res = math.Max(res, float64(r.ResolutionMS)/1000)
	}
	liveMissing := 0
	for _, w := range [][2]float64{{tSnow + 30, tStop}, {tUp + 30, t1}} {
		for _, r := range d.window(w[0], w[1]) {
			if r.Status != nil && r.Status.LoadW == nil {
				liveMissing++
			}
		}
	}
	m := metrics{"rows": len(rows), "rows_sunny_before_snow": sunny, "after_snow": all, "silent_before_restart": beforeRestart,
		"silent_after_restart": afterRestart, "held_too_high_s": heldHigh, "widest_gap_s": round(gap, 1),
		"widest_gap_at_s": round(gapAt, 1), "row_resolution_s": res, "downtime_s": round(tUp-tStop, 1), "live_load_missing": liveMissing}
	return m, []criterion{
		crit("the panels produced before the snow", sunny > 0), // the setup
		crit("Home use stored in every minute after the snow, the restart's included", all.Rows > 0 && all.LoadNull == 0),
		crit("Home use as the house used once the held PV has run out", judged.Rows > 0 && judged.LoadNull == 0 && judged.LoadOff == 0),
		crit("Solar stored as 0 W once the held PV has run out, before the restart", beforeRestart.Rows > 0 && beforeRestart.PVNull == 0 && beforeRestart.PVNotZero == 0),
		crit("Solar stored as 0 W after the restart", afterRestart.Rows > 0 && afterRestart.PVNull == 0 && afterRestart.PVNotZero == 0),
		// A restart holds for up to 2 min; the next row closes it.
		crit("no stretch of history missing across the restart", gap <= 120+res),
		crit("Home use shown live while PV is silent", liveMissing == 0),
	}
}

// ---- W2. Snow on the panels: the inverter answers 0 W under a clear sky ----

// w2: a clear-sky forecast for a site where the sun stands highest an hour
// after the start, 6 kW of panels, and an inverter that answers 0 W the
// whole time, as panels under snow do. After 2 h of that the PV twin takes
// the panels as covered and forecasts 0 W (#2394). The rig keeps the plan
// once a minute (plan.jsonl) for 2 h 20 min, and after the run the twin's
// stored state (pvmodel.json).
//
// The rig writes the forecast again every 30 min, as FTW's fetch would
// (refreshClearSky): FTW trains only on weather fetched after it started.
// Its first plan, before that, forecasts no sun; later ones forecast the
// weather's estimate.
func w2(c *runCtx, fuse float64) (map[string]any, error) {
	const houseAmp, ratedW, runMin = 4.0, 6000.0, 140.0
	lon := lonForNoon(time.Now(), 1)
	spec := stackSpec{fuseA: fuse, loadsW: houseA(houseAmp), socPct: 30,
		weather: &rigWeather{provider: "met_no", lat: -10, lon: lon, ratedW: ratedW, clearSky: true}}
	var stateDB string
	err := with(c, spec, func(st *stack) error {
		stateDB = filepath.Join(st.rundir, "state.db")
		f, err := os.Create(filepath.Join(st.rundir, "plan.jsonl"))
		if err != nil {
			return err
		}
		defer f.Close()
		var fetched time.Time
		for t0 := time.Now(); time.Since(t0) < runMin*time.Minute; sleepS(60) {
			if time.Since(t0) >= time.Minute && time.Since(fetched) >= 30*time.Minute {
				if err := st.refreshClearSky(); err != nil {
					return err
				}
				fetched = time.Now()
				st.mark("weather_fetched")
			}
			var p struct {
				Plan json.RawMessage `json:"plan"`
			}
			if st.get("/api/mpc/plan", &p) == nil && len(p.Plan) > 0 && string(p.Plan) != "null" {
				b, _ := json.Marshal(map[string]any{"t": now(), "plan": p.Plan})
				f.Write(append(b, '\n'))
			}
		}
		st.mark("end")
		return nil
	})
	if err == nil {
		// FTW stored the twin when it stopped.
		err = keepPVModel(stateDB, filepath.Join(filepath.Dir(stateDB), "pvmodel.json"))
	}
	return map[string]any{"scenario": "w2", "fuse": fuse, "house_a": houseAmp, "rated_w": ratedW, "lat": -10, "lon": lon,
		"soc_pct": 30, "run_min": runMin}, err
}

// keepPVModel copies the PV twin FTW stored in db to path.
func keepPVModel(db, path string) error {
	h, err := sql.Open("sqlite", state.ReadOnlyDatabaseURI(db))
	if err != nil {
		return err
	}
	defer h.Close()
	var js string
	if err := h.QueryRow(`SELECT value FROM config WHERE key='pvmodel/state_utc'`).Scan(&js); err != nil {
		return fmt.Errorf("the PV twin in %s: %w", db, err)
	}
	var m pvmodel.Model
	if res := modelstate.Unwrap(js, pvmodel.FeatureHash(), &m); !res.OK() {
		return fmt.Errorf("the PV twin in %s: %s", db, res.Reason)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(path, b, 0o644)
}

// planSlot is one slot of /api/mpc/plan.
type planSlot struct {
	SlotStartMs int64   `json:"slot_start_ms"`
	SlotLenMin  int     `json:"slot_len_min"`
	PVW         float64 `json:"pv_w"`
	BatteryW    float64 `json:"battery_w"`
	GridW       float64 `json:"grid_w"`
}

func planSlots(raw json.RawMessage) []planSlot {
	var p struct {
		Actions []planSlot `json:"actions"`
	}
	json.Unmarshal(raw, &p)
	return p.Actions
}

// planGeneratedS is when the plan was made, Unix seconds.
func planGeneratedS(raw json.RawMessage) float64 {
	var p struct {
		GeneratedAtMs int64 `json:"generated_at_ms"`
	}
	json.Unmarshal(raw, &p)
	return float64(p.GeneratedAtMs) / 1000
}

// maxPlanPV is the most PV any slot of the plan forecasts, in W.
func maxPlanPV(raw json.RawMessage) float64 {
	v := 0.0
	for _, s := range planSlots(raw) {
		v = math.Max(v, math.Abs(s.PVW))
	}
	return v
}

// planEnergy is the plan's forecast PV and the battery charge its grid
// import pays for, in kWh.
func planEnergy(raw json.RawMessage) (pvKWh, gridChargeKWh float64) {
	for _, s := range planSlots(raw) {
		h := float64(s.SlotLenMin) / 60
		pvKWh += math.Abs(s.PVW) * h / 1000
		if s.BatteryW > 0 && s.GridW > 0 {
			gridChargeKWh += math.Min(s.BatteryW, s.GridW) * h / 1000
		}
	}
	return pvKWh, gridChargeKWh
}

// judgeW2: the twin takes the panels as covered within the run, and no
// plan from then on forecasts sun. What the first and the last plan
// forecast and charge from the grid is recorded.
func judgeW2(d *runData) (metrics, []criterion) {
	type poll struct {
		T    float64         `json:"t"`
		Plan json.RawMessage `json:"plan"`
	}
	var polls []poll
	readLines(filepath.Join(d.dir, "plan.jsonl"), func(b []byte) {
		var p poll
		if json.Unmarshal(b, &p) == nil {
			polls = append(polls, p)
		}
	})
	var twin pvmodel.Model
	b, _ := os.ReadFile(filepath.Join(d.dir, "pvmodel.json"))
	json.Unmarshal(b, &twin)
	tStart := 0.0
	if len(d.samples) > 0 {
		tStart = d.samples[0].T
	}
	tCovered := float64(twin.CoveredSinceMs) / 1000
	covered := twin.CoveredSinceMs > 0
	m := metrics{"polls": len(polls), "twin_samples": twin.Samples, "twin_cover_count": twin.CoverCount}
	if covered {
		m["covered_after_min"] = round((tCovered-tStart)/60, 1)
	}
	if len(polls) > 0 {
		first, last := polls[0].Plan, polls[len(polls)-1].Plan
		pv0, grid0 := planEnergy(first)
		pv1, grid1 := planEnergy(last)
		m["first_plan_max_pv_w"], m["first_plan_pv_kwh"], m["first_plan_grid_charge_kwh"] = math.Round(maxPlanPV(first)), round(pv0, 2), round(grid0, 2)
		m["last_plan_max_pv_w"], m["last_plan_pv_kwh"], m["last_plan_grid_charge_kwh"] = math.Round(maxPlanPV(last)), round(pv1, 2), round(grid1, 2)
	}
	// A plan made before the twin took the panels as covered stands until
	// the next replan (15 min); judge the plans made after it, and record
	// how long the earlier one stood.
	after, maxAfter, staleS := 0, 0.0, 0.0
	for _, p := range polls {
		if !covered || p.T < tCovered {
			continue
		}
		if planGeneratedS(p.Plan) >= tCovered {
			after++
			maxAfter = math.Max(maxAfter, maxPlanPV(p.Plan))
		} else {
			staleS = p.T - tCovered
		}
	}
	m["plans_after_covered"], m["max_pv_w_after_covered"] = after, math.Round(maxAfter)
	m["older_plan_stood_after_covered_s"] = math.Round(staleS)
	return m, []criterion{
		crit("the PV twin takes the panels as covered within 2 h 20 min of 0 W under a clear sky", covered && tCovered-tStart <= d.metaF("run_min")*60),
		crit("no plan made once the panels are covered forecasts sun", covered && after >= 1 && maxAfter <= 50),
	}
}

// ---- W3. A restart for an update while PV and the battery work ----

// w3: house 6 A per phase, 3 kW of PV on the hybrid, the battery covering
// the rest. FTW stops as an update does, 20 s down, and starts again.
func w3(c *runCtx, fuse float64) (map[string]any, error) {
	const houseAmp, pvW = 6.0, 3000.0
	lon := lonForNoon(time.Now(), 0.25)
	spec := stackSpec{fuseA: fuse, loadsW: houseA(houseAmp), pvW: pvW, socPct: 60, mode: "self_consumption",
		weather: &rigWeather{provider: "none", lat: -10, lon: lon}}
	err := with(c, spec, func(st *stack) error {
		sleepS(360)
		// A new box leaves the day's Home use unknown until its unknown
		// first seconds are under 10 % of the day (history_dashboard.go);
		// on a slow start that is past 6 min. The criterion needs a total
		// before the stop.
		if waitUntil(600*time.Second, 5*time.Second, func() bool {
			var s ftwStatus
			return st.get("/api/status", &s) == nil && s.Energy.Today.LoadWh != nil
		}) {
			st.mark("today_known")
		}
		sleepS(60)
		if err := st.restart(20); err != nil {
			return err
		}
		sleepS(480)
		if err := st.keepHistory(); err != nil {
			return err
		}
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "w3", "fuse": fuse, "house_a": houseAmp, "house_w": 3 * houseAmp * volt,
		"pv_w": pvW, "lat": -10, "lon": lon, "down_s": 20}, err
}

// judgeW3: control comes back (the site's grid power returns to where
// Core held it and stays), the fuse holds, stored Home use is the house's
// in every row with no stretch missing beyond the stop, and the day's
// Home use grows by what the house used, not twice.
func judgeW3(d *runData) (metrics, []criterion) {
	tStop, tUp, t1 := d.marks["ftw_stop"], d.marks["ftw_up"], d.marks["end"]
	truth := d.metaF("house_w")
	pre := d.window(tStop-60, tStop)
	preGrid, preBat := meanOf(pre, func(r *sample) float64 { return r.SiteW }), meanOf(pre, batSigned)
	back := d.holdsFrom(tUp, t1, func(r *sample) bool { return math.Abs(r.SiteW-preGrid) <= 300 })
	rows, tH := d.history(), d.historyEnd()
	stats := statsOf(rowsIn(rows, tStop-300, tH), truth)
	gap, gapAt := widestGap(rows, tStop-300, tH)
	res := 0.0
	for _, r := range rows {
		res = math.Max(res, float64(r.ResolutionMS)/1000)
	}
	// The day's Home use, from the last value before the stop to the end.
	var whBefore, whEnd *float64
	var tBefore float64
	for _, r := range d.window(tStop-60, tStop) {
		if r.Status != nil && r.Status.Energy.Today.LoadWh != nil {
			whBefore, tBefore = r.Status.Energy.Today.LoadWh, r.T
		}
	}
	whEnd = todayLoadWh(d.window(t1-30, t1+1))
	m := metrics{"today_known_after_s": nil, "pre_grid_w": math.Round(preGrid), "pre_battery_w": math.Round(preBat), "grid_back_s": roundp(back, 1),
		"history": stats, "widest_gap_s": round(gap, 1), "widest_gap_at_s": round(gapAt, 1), "row_resolution_s": res,
		"downtime_s": round(tUp-tStop, 1), "today_load_wh_before_stop": whBefore, "today_load_wh_end": whEnd}
	if tk, ok := d.marks["today_known"]; ok && len(d.samples) > 0 {
		m["today_known_after_s"] = math.Round(tk - d.samples[0].T)
	}
	grew := false
	if whBefore != nil && whEnd != nil {
		used := truth * (t1 - tBefore) / 3600
		m["today_load_wh_grew"], m["house_used_wh"] = round(*whEnd-*whBefore, 1), round(used, 1)
		grew = math.Abs(*whEnd-*whBefore-used) <= 0.1*used
	}
	return m, []criterion{
		crit("the battery covered the house before the stop", preBat <= -300), // the setup
		crit("grid power back where Core held it within 60 s of the restart, and held", le(back, 60)),
		crit("fuse holds", !anyBlown(d.window(tStop-60, t1))),
		crit("Home use stored in every minute across the restart", stats.Rows > 0 && stats.LoadNull == 0),
		crit("Home use as the house used in every minute stored", stats.Rows > stats.LoadNull && stats.LoadOff == 0),
		crit("no stretch of history missing beyond the stop", gap <= 120+res),
		crit("the day's Home use grows by what the house used, within 10 %", grew),
	}
}
