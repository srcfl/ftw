//go:build unix

package site

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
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
	histAnswered  = "history: FTW answered its history API"
	histHomeKnown = "history: Home use known in every minute the meter answered"
	histOutMarked = "history: a minute with a device out or Core down is not shown as measured"
	histHomeClose = "history: Home use matches the house where every driver read"
	histGrid      = "history: grid import and export match the meter"
	histPVBattery = "history: solar and battery match their devices"
	histNotTwice  = "history: the day counts nothing twice"
	histNotLost   = "history: the day keeps the grid energy of every judged minute"
	histDayKnown  = "history: the day's Home use known when every minute could be"
)

// historyCriteria is every criterion judgeHistory may report.
var historyCriteria = []string{histAnswered, histHomeKnown, histOutMarked, histHomeClose, histGrid, histPVBattery, histNotTwice, histNotLost, histDayKnown}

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
//
// Whether a minute every device read shows as measured is recorded
// (history_read_shown_estimated) but not judged: Core marks every
// source-energy minute EstimatedLoad by design (state/history_dashboard.go
// walkSiteEnergy, since 18 October 2026), so such a criterion would only
// make every scenario known.
var historyKnown = map[string]string{}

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
	fresh    bool    // a second before Core booked every driver once since a start
	evStep   bool    // a charger stepped by over 1 kW
	evStepWh float64 // what its steps may book as Home use
	// evStepLate: a step within evStepS of the minute's end, whose lag
	// Core may book in the next minute
	evStepLate bool
	// The seconds Core answered: a minute row is the mean of what Core
	// read in it, and Core reads nothing while it is stopped.
	upSecs               int
	upMeter, upPV, upBat float64
	unknowable           bool // a held source moved: Core cannot know Home use (histHolds)
}

func (m *houseMinute) mean(sum float64) float64 { return sum / float64(m.secs) }

func meterRead(r *sample) bool {
	if r.Status == nil {
		return false
	}
	d, ok := r.Status.Drivers["meter"]
	return ok && d.Status == "ok"
}

// histFreshMS is how old a polled driver's last reading may be for Core
// to count it as read. Core polls the meter and the inverters every second
// and holds a source from its first missed poll (cmd/ftw historySources);
// a driver whose Modbus reads time out keeps its status "ok" for its first
// three failed polls, some 30 s, so the status alone misses the start of a
// silence.
const histFreshMS = 3000.0

// histRead is whether Core has a fresh reading from driver name in r. A
// charger reports over OCPP every 10 s; its status is all there is.
func histRead(r *sample, name string) bool {
	if r.Status == nil {
		return false
	}
	d, ok := r.Status.Drivers[name]
	if !ok || d.Status != "ok" {
		return false
	}
	polled := name == "meter" || histInverter(name)
	return !polled || d.LastOKAgeMS == nil || *d.LastOKAgeMS <= histFreshMS
}

func histInverter(name string) bool {
	return name == "sungrow" || name == "sungrow2" || name == "solar"
}

// histAllRead is allRead with every polled driver's reading fresh.
func histAllRead(r *sample) bool {
	if !allRead(r) {
		return false
	}
	for name := range r.Status.Drivers {
		if !histRead(r, name) {
			return false
		}
	}
	return true
}

// histInverterRead is whether Core has a fresh reading from every battery
// or solar driver: every driver but the meter and the chargers, which the
// rig names by their serials.
func histInverterRead(r *sample) bool {
	if r.Status == nil {
		return false
	}
	for name := range r.Status.Drivers {
		if histInverter(name) && !histRead(r, name) {
			return false
		}
	}
	return true
}

// histHold is what the convention's hold may book in one second beyond the
// house, in Wh per flow, and whether Home use is knowable then.
type histHold struct {
	imp, exp, pv, chg, dis, load float64
	unknowable                   bool
}

// histHolds replays the holds Core may make (state/history_sources.go
// holdSourceIntervalTx) against the house. Core cannot tell an inverter
// that stopped from one whose link went silent, nor see what the battery
// does while Core itself is stopped and has handed it back to its own
// control. So it holds the last reading: the site meter and the battery
// for at most histHoldS, solar for histPVHoldS while Core runs, and
// everything across a stop of Core no longer than histHoldS. Over a stop
// longer than histStopTickS it books the battery it reads after it, which
// ran on its own meanwhile, and that change through the meter. Where the
// held value is above what the house did, the day counts the difference;
// that is a marked estimate, not energy counted twice. Where a held value
// moved by over histHoldMovedW, the balance Core keeps is wrong and it may
// leave Home use unknown until the source reads again. A charger whose
// link the house drops (reconnect, offline, silence) is held the same way:
// its driver still reads ok, and Core learns the car's power again from the
// charger's first meter value after it, up to evStepS later.
func (d *runData) histHolds() []histHold {
	out := make([]histHold, len(d.samples))
	var chargerOut []eventWindow
	for _, ev := range d.events {
		switch ev.Event.Do {
		case "reconnect", "offline", "silence":
			if dev := ev.Event.Device; dev != "" && dev != "meter" && dev != "inverter" && !histInverter(dev) {
				chargerOut = append(chargerOut, eventWindow{ev.T, ev.T + ev.Event.ForS + evStepS})
			}
		}
	}
	carsFrom := -1 // the sample the chargers last read at before an outage
	// upAt[i] is when Core next answered at or after sample i.
	upAt := make([]float64, len(d.samples))
	next := math.Inf(1)
	for i := len(d.samples) - 1; i >= 0; i-- {
		if d.samples[i].Status != nil {
			next = d.samples[i].T
		}
		upAt[i] = next
	}
	// lastMeter and lastInv are the samples at the driver's last reading:
	// its age says when that was, a second or more before Core noticed.
	lastMeter, lastInv, lastUp := -1, -1, -1
	readAt := func(i int, names ...string) int {
		r := d.samples[i]
		at := math.Inf(1)
		for _, name := range names {
			x, ok := r.Status.Drivers[name]
			switch {
			case !ok:
			case x.LastOKAgeMS != nil:
				at = math.Min(at, r.T-*x.LastOKAgeMS/1000)
			case x.Status == "ok":
				at = math.Min(at, r.T)
			default:
				return -1
			}
		}
		if math.IsInf(at, 1) {
			return -1
		}
		j := i
		for j > 0 && d.samples[j].T > at {
			j--
		}
		return j
	}
	var inverters []string
	for _, r := range d.samples {
		if r.Status != nil {
			for name := range r.Status.Drivers {
				if histInverter(name) && !slices.Contains(inverters, name) {
					inverters = append(inverters, name)
				}
			}
		}
	}
	// nextInv[i] is the first sample at or after i where Core read every
	// inverter, -1 for none.
	nextInv := make([]int, len(d.samples))
	ni := -1
	for i := len(d.samples) - 1; i >= 0; i-- {
		if r := d.samples[i]; r.Status != nil {
			if histInverterRead(r) {
				ni = i
			}
		}
		nextInv[i] = ni
	}
	// stopped is whether Core stopped since it last read every source.
	unknowable, stopped := false, false
	for i, r := range d.samples {
		if r.Status != nil {
			if j := readAt(i, "meter"); j >= 0 {
				lastMeter = j
			}
			if j := readAt(i, inverters...); j >= 0 {
				lastInv = j
			}
		}
		up := r.Status != nil
		meterOK := histRead(r, "meter")
		invOK := histInverterRead(r)
		pv, bat := inverterW(r)
		g, hg, hpv, hbat := r.MeterW, r.MeterW, pv, bat
		held := false
		stopped = stopped || !up
		// A stop of Core is held as a whole or not at all.
		stopHeld := up || lastUp >= 0 && upAt[i]-d.samples[lastUp].T <= histHoldS
		if lastMeter >= 0 && stopHeld && r.T-d.samples[lastMeter].T > histPollS && r.T-d.samples[lastMeter].T <= histHoldS {
			hg, held = d.samples[lastMeter].MeterW, true
		}
		if since := r.T - d.samples[max(0, lastInv)].T; lastInv >= 0 && stopHeld && since > histPollS {
			pv0, bat0 := inverterW(d.samples[lastInv])
			if since <= histHoldS {
				hbat, held = bat0, true
			}
			pvHold := histPVHoldS
			if !up {
				pvHold = histHoldS
			}
			if since <= pvHold {
				hpv = pv0
			} else {
				hpv = 0 // the solar that still reads: none here
			}
		}
		// Across a stop longer than a tick, Core books the battery it reads
		// after it, its change through the meter; the rest as before.
		if n := nextInv[i]; stopped && stopHeld && lastInv >= 0 && n >= 0 && r.T-d.samples[lastInv].T > histPollS &&
			d.samples[n].T-d.samples[lastInv].T > histStopTickS {
			_, b0 := inverterW(d.samples[lastInv])
			_, b1 := inverterW(d.samples[n])
			if lastMeter >= 0 && r.T-d.samples[lastMeter].T > histPollS {
				hg += b1 - b0
			}
			hbat, held = b1, true
		}
		if held {
			out[i] = histHold{
				imp:  math.Max(0, math.Max(0, hg)-math.Max(0, g)) / 3600,
				exp:  math.Max(0, math.Max(0, -hg)-math.Max(0, -g)) / 3600,
				pv:   math.Max(0, hpv-pv) / 3600,
				chg:  math.Max(0, math.Max(0, hbat)-math.Max(0, bat)) / 3600,
				dis:  math.Max(0, math.Max(0, -hbat)-math.Max(0, -bat)) / 3600,
				load: math.Max(0, (hg+hpv-hbat)-(g+pv-bat)) / 3600,
			}
			if math.Abs(hg-g) > histHoldMovedW || math.Abs(hpv-pv) > histHoldMovedW || math.Abs(hbat-bat) > histHoldMovedW {
				unknowable = true
			}
		}
		if within(chargerOut, r.T, 0) {
			if carsFrom < 0 {
				carsFrom = max(0, i-1)
			}
			if math.Abs(d.carsW(i)-d.carsW(carsFrom)) > histHoldMovedW {
				unknowable = true
			}
		} else {
			carsFrom = -1
		}
		// A rejected hold stays unknown until its source reads again.
		if meterOK && invOK && carsFrom < 0 {
			unknowable, stopped = false, false
		}
		out[i].unknowable = unknowable
		if up {
			lastUp = i
		}
	}
	return out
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
	for _, dev := range []plantDevice{r.Bat, r.Bat2, r.Solar} {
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
	// A status from before a stop of Core does not vouch for the seconds
	// after it: r5c's Core stopped 0.9 s before a minute's end, its last
	// tick 1.1 s before that, and the minute could not be whole.
	meterRead := func(r *sample) bool { return !r.Stopping && meterRead(r) }
	histAllRead := func(r *sample) bool { return !r.Stopping && histAllRead(r) }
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
		if histAllRead(d.samples[i]) {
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
	// Core books its first whole history interval on the history tick
	// after it has every source, up to histTickS after its live status
	// first says so; the time before that interval is unknown.
	booked := math.Inf(-1)
	lastOK, lastAll := math.Inf(-1), math.Inf(-1)
	holds := d.histHolds()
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
				m.evStepLate = m.evStepLate || r.T > m.start+60-evStepS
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
			// A record that begins with every source read began after it.
			if !seenAll && i > 0 {
				booked = r.T + histTickS
			}
			seenAll = true
		}
		if !seenAll || r.T < booked {
			m.fresh = true
		}
		if meterRead(r) {
			lastOK = r.T
		}
		if histAllRead(r) {
			lastAll = r.T
		}
		// Core may hold a gap of at most histHoldS as a whole; a longer
		// one is unknown throughout, also its first two minutes.
		m.stale = math.Max(m.stale, next[i]-lastOK)
		m.srcStale = math.Max(m.srcStale, nextAll[i]-lastAll)
		if histAllRead(r) {
			m.allRead++
		} else {
			m.out = true
		}
		if r.Status != nil && !histInverterRead(r) {
			m.devOut = true
		}
		if r.Status != nil {
			m.upSecs++
			m.upMeter += r.MeterW
			m.upPV += pv
			m.upBat += bat
		}
		m.unknowable = m.unknowable || holds[i].unknowable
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
	// Core holds a silent inverter's solar across one missed read only
	// (state.maxLoadEstimateTickMS, #2420): solar can move by kilowatts
	// in the minute an inverter is silent.
	histPVHoldS = 15.0
	// A stop of Core longer than one tick (state.maxLoadEstimateTickMS)
	// is booked with the battery read after it.
	histStopTickS = 15.0
	// A held value further than this from the house's has moved.
	histHoldMovedW = 100.0
	// Core polls every second: a reading older than this missed a poll,
	// and Core holds it.
	histPollS = 1.5
	// Core writes history on its 2 s control tick (state.recordSourceEnergyTx).
	// Its first snapshot with every source after a start lands up to a tick
	// after its live status shows every source: a start in the last seconds
	// of a minute leaves the next minute's first moments unknown, and Core
	// rightly leaves that minute's Home use unknown.
	histTickS = 2.0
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
		if (!ok || r.LoadW == nil) && x.srcStale <= histHoldS && !x.unknowable {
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
		// stepped in, and the minute after a step in a minute's last
		// evStepS, whose OCPP lag the minute's tolerance holds (s2-16,
		// 20 and 21 Dec: a step 2 s before the minute's end).
		if r.LoadW != nil && !x.out {
			// A charger's step books up to evStepS of it into this minute
			// or the next one.
			lag := x.evStepWh
			if prev := hm[k-1]; prev != nil {
				lag += prev.evStepWh
			}
			if prev := hm[k-1]; !x.evStep && (prev == nil || !prev.evStepLate) {
				load.ftw += *r.LoadW / 60
				load.house += hl / 60
			}
			worstLoad = math.Max(worstLoad, math.Abs(*r.LoadW-hl))
			if !histWithin(*r.LoadW, hl, histMinuteRel, histMinuteAbs+lag*60) {
				loadOff = append(loadOff, minuteNote{AtS: at(x), Quality: r.Quality, FTW: roundp(r.LoadW, 0), House: round(hl, 0)})
			}
		}
		// A minute row is the mean of what Core read in it: where Core was
		// stopped for part of the minute, the house's seconds Core ran.
		if x.upSecs == 0 {
			continue
		}
		up := func(sum float64) float64 { return sum / float64(x.upSecs) }
		if r.GridW != nil {
			g, hg := *r.GridW, up(x.upMeter)
			imp.ftw += math.Max(0, g) / 60
			exp.ftw += math.Max(0, -g) / 60
			imp.house += math.Max(0, hg) / 60
			exp.house += math.Max(0, -hg) / 60
		}
		if !x.devOut {
			if r.PVW != nil {
				pv.ftw += -*r.PVW / 60
				pv.house += up(x.upPV) / 60
			}
			if r.BatW != nil {
				bw, hb := *r.BatW, up(x.upBat)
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
	var hold histHold
	holds := d.histHolds()
	for i, r := range d.samples {
		if r.T < spanFrom || r.T >= spanTo {
			continue
		}
		hold.imp += holds[i].imp
		hold.exp += holds[i].exp
		hold.pv += holds[i].pv
		hold.chg += holds[i].chg
		hold.dis += holds[i].dis
		hold.load += holds[i].load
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
	m["history_hold_wh"] = map[string]float64{"import": round(hold.imp, 1), "export": round(hold.exp, 1), "pv": round(hold.pv, 1),
		"charge": round(hold.chg, 1), "discharge": round(hold.dis, 1), "load": round(hold.load, 1)}
	// What a hold may book beyond the house is an estimate the day marks,
	// not energy counted twice (histHolds).
	notTwice := func(got, house, held float64) bool { return got <= house*(1+histRel)+histAbs+held }
	// A "?" total loses nothing silently; histDayKnown judges it.
	notLost := func(got, judged float64, unknown bool) bool { return unknown || got >= judged*(1-histRel)-histAbs }
	cs = append(cs,
		crit(histNotTwice, notTwice(day.imp, all.imp, hold.imp) && notTwice(day.exp, all.exp, hold.exp) &&
			notTwice(day.pv, all.pv, hold.pv) && notTwice(day.chg, all.chg, hold.chg) && notTwice(day.dis, all.dis, hold.dis) &&
			notTwice(day.load, all.load+evStepWh, hold.load)),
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
