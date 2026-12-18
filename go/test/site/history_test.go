//go:build unix

package site

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
)

// ---- FTW's stored history, as an owner looks back on the run ----

// historyFile is what saveHistory read from FTW just before the rig stopped
// it: the endpoints the box's pages and the apps chart from.
const historyFile = "ftw-history.json"

type savedHistory struct {
	T       float64         `json:"t"` // when the reads began, Unix seconds
	SinceMS int64           `json:"since_ms"`
	Rows    json.RawMessage `json:"history"` // /api/history
	Daily   json.RawMessage `json:"daily"`   // /api/energy/daily
	Ledger  json.RawMessage `json:"ledger"`  // /api/energy/history, system scope
	Errors  []string        `json:"errors,omitempty"`
}

// saveHistory reads FTW's history of the whole run through its API, while
// FTW still runs, into historyFile. A run whose FTW is down at the end
// writes the errors instead.
func (st *stack) saveHistory() {
	if st.started == 0 {
		return
	}
	h := savedHistory{T: now(), SinceMS: int64(st.started-120) * 1000}
	minutes := int(math.Ceil((h.T-st.started)/60)) + 5
	get := func(path string) json.RawMessage {
		b, err := call("GET", st.ftw+path, nil, nil)
		if err != nil {
			h.Errors = append(h.Errors, fmt.Sprintf("%s: %v", path, err))
			return nil
		}
		return b
	}
	h.Rows = get(fmt.Sprintf("/api/history?range=%dm&points=2000", minutes))
	h.Daily = get("/api/energy/daily?days=2")
	h.Ledger = get(fmt.Sprintf("/api/energy/history?scope=system&since=%d&bucket=5m&limit=5000", h.SinceMS))
	b, _ := json.MarshalIndent(h, "", " ")
	os.WriteFile(filepath.Join(st.rundir, historyFile), b, 0o644)
}

// ---- the history verdict: what FTW stored against what the house did ----

// The history verdict's criteria. Scenarios name them in known lines.
const (
	histAnswered     = "history: FTW answered its history API"
	histHomeKnown    = "history: Home use known in every minute the meter answered"
	histOutMarked    = "history: a minute with a device out or Core down is not shown as measured"
	histHomeClose    = "history: Home use matches the house where every driver read"
	histGrid         = "history: grid import and export match the meter"
	histPVBattery    = "history: solar and battery match their devices"
	histReadMeasured = "history: a minute every device read is shown as measured"
	histNotTwice     = "history: the day counts nothing twice"
	histNotLost      = "history: the day keeps the grid energy of every judged minute"
	histDayKnown     = "history: the day's Home use known when every minute could be"
)

// historyCriteria is every criterion judgeHistory may report.
var historyCriteria = []string{histAnswered, histHomeKnown, histOutMarked, histHomeClose, histGrid, histPVBattery, histReadMeasured, histNotTwice, histNotLost, histDayKnown}

// Findings scenarios name in known lines.
const (
	histCarStartMinute = "the minute the car starts may show Home use unknown while every driver reads: OCPP reports the car up to 10 s late and the balance fails; whether it does depends on where the start falls in the minute"
)

// histChargerFirstReading: Core started beside a charging car, with no held
// value: the charger's driver reads ok within seconds, yet the next whole
// minute's Home use is unknown.
const histChargerFirstReading = "after a start, a whole minute's Home use may be unknown though the charger's driver reads ok: Core lacks the car's power until its first OCPP meter value; whether a judged minute falls there depends on timing"

// histInverterOutHeld: when the inverter's driver faults, Core's
// history_source_energy keeps its last solar and battery power for the
// fault, unflagged, so the day counts energy the inverter never made (s6 at
// normal speed: 137 Wh of solar to the house's 63, 67 Wh of discharge to
// 23). Whether the day shows that flow or leaves it unknown depends on how
// much of a short run the fault covers.
const histInverterOutHeld = "the inverter's driver faults but history_source_energy keeps its last solar and battery power, unflagged, so the day counts energy it never made (state/history_sources.go); whether the day shows that flow or leaves it unknown depends on timing"

// historyKnown is what fails on master in every scenario that reaches it,
// as a scenario's known lines: such a criterion must keep failing, and a fix
// deletes its line here. A scenario's own known or tolerate line wins.
var historyKnown = map[string]string{
	histReadMeasured: "every source-energy minute is marked EstimatedLoad (state/history_dashboard.go walkSiteEnergy), so a measured minute reads as estimated and a held one cannot be told from it",
}

// historyRow is one /api/history row. Per minute in the rig: a run's range
// over 2000 points rounds up to the stored minute.
type historyRow struct {
	Ts           int64    `json:"ts"`
	FirstMS      int64    `json:"first_ms"`
	N            int      `json:"n"`
	ResolutionMS int64    `json:"resolution_ms"`
	GridW        *float64 `json:"grid_w"`
	PVW          *float64 `json:"pv_w"`
	BatW         *float64 `json:"bat_w"`
	LoadW        *float64 `json:"load_w"` // nil is the "?" an owner sees
	Quality      string   `json:"history_quality"`
}

// historyDay is one /api/energy/daily entry. A nil total shows as "?".
type historyDay struct {
	Day         string   `json:"day"`
	Quality     string   `json:"history_quality"`
	CoverageMS  int64    `json:"coverage_ms"`
	ImportWh    *float64 `json:"import_wh"`
	ExportWh    *float64 `json:"export_wh"`
	PVWh        *float64 `json:"pv_wh"`
	ChargeWh    *float64 `json:"bat_charged_wh"`
	DischargeWh *float64 `json:"bat_discharged_wh"`
	LoadWh      *float64 `json:"load_wh"`
}

// houseMinute is one UTC minute of the house's record, as Core stores
// history by UTC minute, and what FTW saw of it.
type houseMinute struct {
	start    float64 // Unix seconds
	secs     int     // seconds the house recorded
	meter    float64 // sums of W over those seconds, site convention
	pv       float64 // generation, + (the house's sign)
	bat      float64 // + charging
	load     float64 // Home use: meter + solar - battery - cars
	imp      float64 // Wh through the meter, each second
	exp      float64
	allRead  int     // seconds FTW answered and every driver read
	out      bool    // a second Core was down or a driver did not read
	stale    float64 // the longest gap between two of FTW's site-meter readings that a second of it lies in
	srcStale float64 // the same for a second every driver read: Home use needs them all
	devOut   bool    // a second the inverter's driver did not read while Core ran
	fresh    bool    // a second before Core had read every driver once since a start
	evStep   bool    // a charger stepped by over 1 kW
	evStepWh float64 // what its steps may book as Home use
}

func (m *houseMinute) mean(sum float64) float64 { return sum / float64(m.secs) }

func meterRead(r *sample) bool {
	if r.Status == nil {
		return false
	}
	d, ok := r.Status.Drivers["meter"]
	return ok && d.Status == "ok"
}

// inverterRead is whether every battery or solar driver read: every driver
// but the meter and the chargers, which the rig names by their serials.
func inverterRead(r *sample) bool {
	if r.Status == nil {
		return false
	}
	for name, d := range r.Status.Drivers {
		if (name == "sungrow" || name == "sungrow2") && d.Status != "ok" {
			return false
		}
	}
	return true
}

// carsW is what the chargers draw, as the house recorded them a second
// earlier: the house books a charger's step a second before the site power
// that carries it, so the same second would show the step as Home use.
func (d *runData) carsW(i int) float64 {
	ev := 0.0
	if i > 0 {
		for _, w := range d.samples[i-1].CarW {
			ev += w
		}
	}
	return ev
}

// evStepWh is the energy a charger's step may book as Home use: Core reads
// a charger's power from OCPP MeterValues, every 10 s in the rig.
const evStepS = 10.0

// inverterW is what the inverters make: solar (+ generating) and battery
// (+ charging). One the house has taken offline makes nothing, though its
// record keeps the last values.
func inverterW(r *sample) (pv, bat float64) {
	for _, dev := range []plantDevice{r.Bat, r.Bat2} {
		if dev.Running != nil && !*dev.Running {
			continue
		}
		pv += dev.PVW
		bat += dev.BatteryW
	}
	return pv, bat
}

// houseMinutes folds the house's record into UTC minutes.
func (d *runData) houseMinutes() (map[int64]*houseMinute, []int64) {
	out := map[int64]*houseMinute{}
	var keys []int64
	// next[i] is the time of the first meter reading at or after sample i.
	next := make([]float64, len(d.samples))
	nextOK := math.Inf(1)
	for i := len(d.samples) - 1; i >= 0; i-- {
		if meterRead(d.samples[i]) {
			nextOK = d.samples[i].T
		}
		next[i] = nextOK
	}
	nextAll := make([]float64, len(d.samples))
	nextAllOK := math.Inf(1)
	for i := len(d.samples) - 1; i >= 0; i-- {
		if allRead(d.samples[i]) {
			nextAllOK = d.samples[i].T
		}
		nextAll[i] = nextAllOK
	}
	// Core has nothing to hold until every driver it will have has read
	// once: after its first start, or a stop longer than the hold.
	drivers := 0
	for _, r := range d.samples {
		if r.Status != nil {
			drivers = max(drivers, len(r.Status.Drivers))
		}
	}
	seenAll := false
	lastOK, lastAll := math.Inf(-1), math.Inf(-1)
	for i, r := range d.samples {
		k := int64(math.Floor(r.T / 60))
		m := out[k]
		if m == nil {
			m = &houseMinute{start: float64(k * 60)}
			out[k] = m
			keys = append(keys, k)
		}
		pv, bat := inverterW(r)
		ev := d.carsW(i)
		if i > 1 {
			if step := math.Abs(ev - d.carsW(i-1)); step > 1000 {
				m.evStep = true
				m.evStepWh += step * evStepS / 3600
			}
		}
		m.secs++
		m.meter += r.MeterW
		m.pv += pv
		m.bat += bat
		m.load += r.MeterW + pv - bat - ev
		m.imp += math.Max(0, r.MeterW) / 3600
		m.exp += math.Max(0, -r.MeterW) / 3600
		if next[i]-lastOK > histHoldS {
			seenAll = false
		}
		// A driver reports ok before its first reading lands; Core's own
		// live Home use says when it has every source.
		if allRead(r) && len(r.Status.Drivers) == drivers && str(r.Status.LoadQuality) == "measured" {
			seenAll = true
		}
		if !seenAll {
			m.fresh = true
		}
		if meterRead(r) {
			lastOK = r.T
		}
		if allRead(r) {
			lastAll = r.T
		}
		// Core may hold a gap of at most histHoldS as a whole; a longer
		// one is unknown throughout, also its first two minutes.
		m.stale = math.Max(m.stale, next[i]-lastOK)
		m.srcStale = math.Max(m.srcStale, nextAll[i]-lastAll)
		if allRead(r) {
			m.allRead++
		} else {
			m.out = true
		}
		if r.Status != nil && !inverterRead(r) {
			m.devOut = true
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return out, keys
}

// Tolerances. The meter driver reads every second or two and Core ticks
// every 2 s; the house records every second. A minute's mean can differ by
// a step's power times that lag over 60 s, and a run's total by a few such
// steps. 3 % and 10 Wh hold that with room; a lost minute in a 5 min run
// is 20 %, a doubled one 100 %.
const (
	histRel = 0.03
	histAbs = 10.0 // Wh
	// A minute's Home use: 30 % or 600 W catches a lost house, a house
	// counted twice or solar booked as use. A minute with a charger's step,
	// or after one, may also book evStepS of the step: chargers report over
	// OCPP every 10 s.
	histMinuteRel = 0.30
	histMinuteAbs = 600.0 // W
	// The hold the convention allows: a restart or a silent meter keeps
	// the last reading for at most two minutes (docs/site-convention.md).
	histHoldS = 120.0
)

func histWithin(got, want, rel, abs float64) bool {
	return math.Abs(got-want) <= rel*math.Abs(want)+abs
}

// judgeHistory is the history verdict every scenario gets: FTW's stored
// history, read through the API a client charts from, against the house's
// record. A run without historyFile (an older recording) gets none.
func judgeHistory(d *runData) (metrics, []criterion) {
	b, err := os.ReadFile(filepath.Join(d.dir, historyFile))
	if err != nil {
		return nil, nil
	}
	var h savedHistory
	if json.Unmarshal(b, &h) != nil {
		return nil, nil
	}
	m := metrics{}
	if len(h.Errors) > 0 {
		m["history_errors"] = h.Errors
	}
	var rowsResp struct {
		Items []historyRow `json:"items"`
	}
	var dailyResp struct {
		Days []historyDay `json:"days"`
	}
	json.Unmarshal(h.Rows, &rowsResp)
	json.Unmarshal(h.Daily, &dailyResp)
	cs := []criterion{crit(histAnswered, len(h.Errors) == 0 && len(rowsResp.Items) > 0)}
	if len(rowsResp.Items) == 0 {
		return m, cs
	}
	rows := map[int64]historyRow{}
	coarse := 0
	for _, r := range rowsResp.Items {
		if r.ResolutionMS != 60000 {
			coarse++
			continue
		}
		rows[(r.Ts-1)/60000] = r
	}
	m["history_rows"], m["history_rows_not_minute"] = len(rowsResp.Items), coarse
	spanFrom := float64(rowsResp.Items[0].FirstMS) / 1000
	spanTo := float64(rowsResp.Items[len(rowsResp.Items)-1].Ts) / 1000

	hm, keys := d.houseMinutes()
	t0 := 0.0
	if len(d.samples) > 0 {
		t0 = d.samples[0].T
	}
	at := func(hm *houseMinute) float64 { return round(hm.start-t0, 0) }
	firstOK := math.Inf(1)
	for _, r := range d.samples {
		if meterRead(r) {
			firstOK = r.T
			break
		}
	}
	// A judged minute: closed before the read, after the minute Core first
	// read the meter, wholly in the house's record, and never longer than
	// the hold since Core's last meter reading.
	var judged []int64
	for _, k := range keys {
		x := hm[k]
		if x.start >= firstOK && x.start+60 <= h.T-2 && x.secs >= 58 && x.stale <= histHoldS && !x.fresh {
			judged = append(judged, k)
		}
	}
	m["history_judged_minutes"] = len(judged)

	type minuteNote struct {
		AtS     float64  `json:"at_s"` // the minute's start, from the record's first second
		Quality string   `json:"quality"`
		FTW     *float64 `json:"ftw_w,omitempty"`
		House   float64  `json:"house_w"`
	}
	var unknown, outShownMeasured, readShownEstimated, loadOff []minuteNote
	nRead := 0
	worstLoad := 0.0
	type flow struct{ ftw, house float64 }
	var imp, exp, pv, chg, dis, load flow
	var houseJudged struct{ imp, exp, pv, chg, dis, load float64 }
	for _, k := range judged {
		x := hm[k]
		r, ok := rows[k]
		hl := x.mean(x.load)
		houseJudged.imp += x.imp
		houseJudged.exp += x.exp
		houseJudged.load += hl / 60
		// Past the hold without one driver, Core cannot know Home use
		// and must not guess it.
		if (!ok || r.LoadW == nil) && x.srcStale <= histHoldS {
			q := "no row"
			if ok {
				q = r.Quality
			}
			unknown = append(unknown, minuteNote{AtS: at(x), Quality: q, House: round(hl, 0)})
		}
		if !ok {
			continue
		}
		if x.out && r.Quality == "complete" {
			outShownMeasured = append(outShownMeasured, minuteNote{AtS: at(x), Quality: r.Quality, House: round(hl, 0)})
		}
		if x.allRead >= x.secs {
			nRead++
			if r.Quality != "complete" {
				readShownEstimated = append(readShownEstimated, minuteNote{AtS: at(x), Quality: r.Quality, House: round(hl, 0)})
			}
		}
		// Home use is judged where Core read every driver all minute: a
		// held or estimated minute is a guess by design, and is judged
		// on its mark instead. The total leaves out the minutes a charger
		// stepped, whose OCPP lag the minute's tolerance holds.
		if r.LoadW != nil && !x.out {
			if !x.evStep {
				load.ftw += *r.LoadW / 60
				load.house += hl / 60
			}
			worstLoad = math.Max(worstLoad, math.Abs(*r.LoadW-hl))
			// A charger's step books up to evStepS of it into this minute
			// or the next one.
			lag := x.evStepWh
			if prev := hm[k-1]; prev != nil {
				lag += prev.evStepWh
			}
			if !histWithin(*r.LoadW, hl, histMinuteRel, histMinuteAbs+lag*60) {
				loadOff = append(loadOff, minuteNote{AtS: at(x), Quality: r.Quality, FTW: roundp(r.LoadW, 0), House: round(hl, 0)})
			}
		}
		if r.GridW != nil {
			g, hg := *r.GridW, x.mean(x.meter)
			imp.ftw += math.Max(0, g) / 60
			exp.ftw += math.Max(0, -g) / 60
			imp.house += math.Max(0, hg) / 60
			exp.house += math.Max(0, -hg) / 60
		}
		if !x.devOut {
			if r.PVW != nil {
				pv.ftw += -*r.PVW / 60
				pv.house += x.mean(x.pv) / 60
			}
			if r.BatW != nil {
				bw, hb := *r.BatW, x.mean(x.bat)
				chg.ftw += math.Max(0, bw) / 60
				dis.ftw += math.Max(0, -bw) / 60
				chg.house += math.Max(0, hb) / 60
				dis.house += math.Max(0, -hb) / 60
			}
		}
	}
	m["history_unknown_minutes"] = unknown
	m["history_out_shown_measured"] = outShownMeasured
	m["history_read_minutes"] = nRead
	m["history_read_shown_estimated"] = len(readShownEstimated)
	m["history_load_off_minutes"] = loadOff
	m["history_load_worst_w"] = round(worstLoad, 0)
	wh := func(f flow) map[string]float64 {
		return map[string]float64{"ftw_wh": round(f.ftw, 1), "house_wh": round(f.house, 1)}
	}
	m["history_minutes_wh"] = map[string]any{"import": wh(imp), "export": wh(exp), "pv": wh(pv),
		"charge": wh(chg), "discharge": wh(dis), "load": wh(load)}
	ok := func(f flow) bool { return histWithin(f.ftw, f.house, histRel, histAbs) }
	cs = append(cs,
		crit(histHomeKnown, len(unknown) == 0),
		crit(histOutMarked, len(outShownMeasured) == 0),
		crit(histHomeClose, len(loadOff) == 0 && ok(load)),
		crit(histGrid, ok(imp) && ok(exp)),
		crit(histPVBattery, ok(pv) && ok(chg) && ok(dis)),
	)
	if nRead > 0 {
		cs = append(cs, crit(histReadMeasured, len(readShownEstimated) == 0))
	}

	// The days an owner looks back on: /api/energy/daily against the house
	// over the span FTW recorded. More than the house is counted twice; less
	// than the judged minutes is lost.
	var day struct{ imp, exp, pv, chg, dis, load float64 }
	var days []historyDay
	loadUnknown, impUnknown, expUnknown := false, false, false
	for _, dd := range dailyResp.Days {
		if dd.CoverageMS == 0 {
			continue
		}
		days = append(days, dd)
		add := func(p *float64) float64 {
			if p == nil {
				return 0
			}
			return *p
		}
		day.imp += add(dd.ImportWh)
		day.exp += add(dd.ExportWh)
		day.pv += add(dd.PVWh)
		day.chg += add(dd.ChargeWh)
		day.dis += add(dd.DischargeWh)
		day.load += add(dd.LoadWh)
		loadUnknown = loadUnknown || dd.LoadWh == nil
		impUnknown = impUnknown || dd.ImportWh == nil
		expUnknown = expUnknown || dd.ExportWh == nil
	}
	var all struct{ imp, exp, pv, chg, dis, load float64 }
	evStepWh := 0.0
	for _, x := range hm {
		if x.start+60 > spanFrom && x.start < spanTo {
			evStepWh += x.evStepWh
		}
	}
	for i, r := range d.samples {
		if r.T < spanFrom || r.T >= spanTo {
			continue
		}
		pvw, bat := inverterW(r)
		ev := d.carsW(i)
		all.imp += math.Max(0, r.MeterW) / 3600
		all.exp += math.Max(0, -r.MeterW) / 3600
		all.pv += pvw / 3600
		all.chg += math.Max(0, bat) / 3600
		all.dis += math.Max(0, -bat) / 3600
		all.load += (r.MeterW + pvw - bat - ev) / 3600
	}
	m["history_days"] = days
	m["history_ev_step_wh"] = round(evStepWh, 1)
	m["history_span_house_wh"] = map[string]float64{"import": round(all.imp, 1), "export": round(all.exp, 1), "pv": round(all.pv, 1),
		"charge": round(all.chg, 1), "discharge": round(all.dis, 1), "load": round(all.load, 1)}
	notTwice := func(got, house float64) bool { return got <= house*(1+histRel)+histAbs }
	// A "?" total loses nothing silently; histDayKnown judges it.
	notLost := func(got, judged float64, unknown bool) bool { return unknown || got >= judged*(1-histRel)-histAbs }
	cs = append(cs,
		crit(histNotTwice, notTwice(day.imp, all.imp) && notTwice(day.exp, all.exp) &&
			notTwice(day.pv, all.pv) && notTwice(day.chg, all.chg) && notTwice(day.dis, all.dis) && notTwice(day.load, all.load+evStepWh)),
		crit(histNotLost, notLost(day.imp, houseJudged.imp, impUnknown) && notLost(day.exp, houseJudged.exp, expUnknown)),
	)
	// Core's day total is unknown once over a tenth of its recorded span is
	// (maxSourceDayUnknownShare). Its Home use must be known when the time
	// outside judged minutes, Core's first and open last minute included,
	// is under half that: a short run's edges alone may pass the rule.
	spanS := spanTo - spanFrom
	judgedS := 0.0
	for _, k := range judged {
		x := hm[k]
		judgedS += math.Max(0, math.Min(x.start+60, spanTo)-math.Max(x.start, spanFrom))
	}
	unjudged := math.Max(0, spanS-judgedS)
	m["history_span_s"], m["history_unjudged_s"] = round(spanS, 0), round(unjudged, 0)
	if len(days) > 0 && spanS > 0 && unjudged <= 0.05*spanS {
		cs = append(cs, crit(histDayKnown, !loadUnknown))
	}
	return m, cs
}
