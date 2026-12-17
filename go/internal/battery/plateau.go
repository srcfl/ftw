package battery

import (
	"math"
	"sort"
	"time"
)

// Plateaus learns what a battery can do when it gives less than its order.
// While a battery falls short in the right direction, something is usually
// flat: grid import (the inverter's import cap), grid export (an export
// limit), the battery's DC current (a BMS or converter limit) or its power.
// A flat run that comes back on more than one day is what this device does,
// so a later shortfall that sits on it is a limit, not lost control.
//
// It explains Core's verdict, and the planner plans within the limits it
// trusts (KnownAt). Dispatch, fuse protection, clamps and commands never
// read it. The caller holds the model lock.
type Plateaus struct {
	Series []PlateauSeries `json:"series"`
	// open is the shortfall run under way. It is not stored: a restart
	// loses at most one run.
	open *plateauRun
}

// What a shortfall can sit on.
const (
	LimitGridImport     = "grid_import"
	LimitGridExport     = "grid_export"
	LimitBatteryCurrent = "battery_current"
	LimitBatteryPower   = "battery_power"
)

const (
	// PlateauMinShortfallW is the least battery power a sample needs. Below
	// it a reading says more about noise and standby draw than about a limit.
	PlateauMinShortfallW = 300.0
	// A run needs a minute of 5 s journal samples. A break up to
	// plateauMaxGap does not end it; a run is cut at plateauMaxRun so that
	// memory stays bounded and a long night still counts as more than one.
	plateauMinSamples = 12
	plateauMaxGap     = 30 * time.Second
	plateauMaxRun     = 2 * time.Hour
	// Each series keeps its last plateauKeepMax runs of the last
	// plateauKeepFor.
	plateauKeepFor = 60 * 24 * time.Hour
	plateauKeepMax = 50
	// A plateau is trusted after plateauTrustRuns runs on two days. Runs that
	// start plateauDayApart or more apart are on different days, so one night
	// across midnight counts once.
	plateauTrustRuns = 3
	plateauDayApart  = 12 * time.Hour
	// Temperatures key plateaus in bands this wide, so a cold-weather limit
	// never explains a warm-weather shortfall.
	plateauTempBandC = 10
)

// Spread and match limits. A run is flat when the middle half of its samples
// lies within plateauFlatShare of their median, or within the floor: the
// inverter's grid regulation and a BMS current limit hold well inside that
// (a home Sungrow held its grid import at 4,276-4,344 W, under 2 %). Runs
// agree, and a sample sits on a plateau, within plateauNearShare: one
// sample's noise is wider than a run's middle half (its DC current read
// 21.6-23.1 A on a 22.4 A limit, under 4 %). The floors cover meter and
// register resolution at small values.
const (
	plateauFlatShare = 0.03
	plateauNearShare = 0.05
	plateauFloorW    = 100.0
	plateauFloorA    = 0.5
)

// plateauMinShare is the least share of the order a battery power or
// current plateau may stand for. A limit inside the battery still gives
// most of an order: the home Sungrow's discharge cap gave 4.3 of 5 kW
// (86 %). A battery that gives a steady 0.4-1 kW of 5 kW (8-20 %) is
// failing, and must keep warning however often it does so. A grid limit has
// no such floor: under the import cap the battery's share falls to 30 %
// when the house takes 3 kW.
const plateauMinShare = 0.5

// plateauPlanSoC is the SoC a battery power or current run must reach to
// limit the plan, which holds one limit at every SoC: a charge run must have
// held at or below it, a discharge run at or above it. A battery eases off by
// itself near full and near empty, and what it gives there says nothing about
// the rest. A Ferroamp site gave 9.4 kW up to 89 % and 3.8 kW from there, and
// 2.8 kW under 12 %; every slot was then planned at 3.8 and 2.8 kW.
const plateauPlanSoC = 0.5

// plateauMeterEvery is the slowest site meter a grid run accepts: one that
// measures at least every 20 s on average. That is also about the slowest
// whose readings stay inside the 15 s the verdict allows a grid reading,
// sampled every 5 s.
const plateauMeterEvery = 20 * time.Second

// ShortfallSample is one settled journal sample of a battery short of its
// order in the right direction. Amounts are positive: watts or amps in the
// order's direction. GridW is grid import while charging or export while
// discharging, from a site meter Core trusts; nil when it has none. GridAt
// is when the meter measured it, by its own clock where it reports one.
type ShortfallSample struct {
	At       time.Time
	Charge   bool
	OrderW   float64
	BatteryW float64
	BatteryA *float64
	GridW    *float64
	GridAt   time.Time
	TempC    *float64
	// SoC is the battery's state of charge, 0 to 1; nil when unknown.
	SoC *float64
}

// share reports whether the battery gives enough of its order for a battery
// power or current plateau to stand for it (see plateauMinShare).
func (s ShortfallSample) share() bool {
	return s.OrderW > 0 && s.BatteryW >= plateauMinShare*s.OrderW
}

// PlateauRun is one flat run: the median of the flat amount and when it held.
type PlateauRun struct {
	// Diagnostic runs can explain a shortfall even when a simultaneous
	// grid hold makes them ambiguous. Only new, unambiguous pack runs
	// may constrain future slots. Older stored runs lack this evidence.
	PackEvidence bool    `json:"pack_evidence,omitempty"`
	StartMs      int64   `json:"start_ms"`
	EndMs        int64   `json:"end_ms"`
	Median       float64 `json:"median"`
	Samples      int     `json:"samples"`
	// SoCMin and SoCMax span the battery's SoC over the run; nil when it
	// reported none, as in runs stored before Core kept it.
	SoCMin *float64 `json:"soc_min,omitempty"`
	SoCMax *float64 `json:"soc_max,omitempty"`
}

// limitsPlan reports whether a battery power or current run may limit every
// slot of a plan: it is about the battery alone, and held away from the end
// the battery moved toward (see plateauPlanSoC).
func (r PlateauRun) limitsPlan(direction string) bool {
	if !r.PackEvidence || r.SoCMin == nil || r.SoCMax == nil {
		return false
	}
	if direction == directionOf(true) {
		return *r.SoCMin <= plateauPlanSoC
	}
	return *r.SoCMax >= plateauPlanSoC
}

// PlateauSeries keeps the recent flat runs of one amount, for one direction
// and temperature band.
type PlateauSeries struct {
	Direction string `json:"direction"`
	Kind      string `json:"kind"`
	// TempBandC is the lower edge of a 10 °C band; nil when the battery
	// reports no temperature.
	TempBandC *int         `json:"temp_band_c,omitempty"`
	Runs      []PlateauRun `json:"runs"`
}

// Plateau is a limit the battery has shown on more than one day. Value is in
// W, or in A for battery_current. Earlier is the plateau it replaced.
type Plateau struct {
	Direction string   `json:"direction"`
	Kind      string   `json:"kind"`
	TempBandC *int     `json:"temp_band_c,omitempty"`
	Value     float64  `json:"value"`
	Unit      string   `json:"unit"`
	Seen      int      `json:"seen"`
	SinceMs   int64    `json:"since_ms"`
	LastMs    int64    `json:"last_ms"`
	Earlier   *Plateau `json:"earlier,omitempty"`
}

type plateauRun struct {
	charge      bool
	band        *int
	start, last time.Time
	n           int
	values      map[string][]float64
	// batteryW is every sample's battery power and gridAt each grid
	// value's measurement time: what a grid run must show to be a cap.
	// orderW is every sample's order.
	batteryW []float64
	orderW   []float64
	gridAt   []time.Time
	// soc is the lowest and highest SoC so far; nil until one is known.
	soc *[2]float64
}

// Tick feeds one journal sample; s is nil when the battery is not short of
// its order now. A run ends after a gap over plateauMaxGap, on a change of
// direction or temperature band, or at plateauMaxRun.
func (p *Plateaus) Tick(now time.Time, s *ShortfallSample) {
	if p == nil {
		return
	}
	if o := p.open; o != nil {
		ended := now.Sub(o.last) > plateauMaxGap
		if s != nil {
			ended = s.At.Sub(o.last) > plateauMaxGap || s.Charge != o.charge ||
				!sameBand(tempBand(s.TempC), o.band) || s.At.Sub(o.start) >= plateauMaxRun
		}
		if ended {
			p.close()
		}
	}
	p.prune(now)
	if s == nil || !finite(s.BatteryW) || s.BatteryW < PlateauMinShortfallW {
		return
	}
	if p.open == nil {
		p.open = &plateauRun{charge: s.Charge, band: tempBand(s.TempC), start: s.At, values: map[string][]float64{}}
	}
	o := p.open
	o.n++
	o.last = s.At
	add := func(kind string, v *float64) bool {
		if v != nil && finite(*v) && *v > 0 {
			o.values[kind] = append(o.values[kind], *v)
			return true
		}
		return false
	}
	o.batteryW = append(o.batteryW, s.BatteryW)
	o.orderW = append(o.orderW, s.OrderW)
	if s.SoC != nil && finite(*s.SoC) {
		if o.soc == nil {
			o.soc = &[2]float64{*s.SoC, *s.SoC}
		}
		o.soc[0], o.soc[1] = math.Min(o.soc[0], *s.SoC), math.Max(o.soc[1], *s.SoC)
	}
	if add(gridKind(s.Charge), s.GridW) {
		o.gridAt = append(o.gridAt, s.GridAt)
	}
	if s.share() {
		add(LimitBatteryCurrent, s.BatteryA)
		add(LimitBatteryPower, &s.BatteryW)
	}
}

func gridKind(charge bool) string {
	if charge {
		return LimitGridImport
	}
	return LimitGridExport
}

// liveCap reports whether a flat grid run shows a cap the inverter holds,
// not a meter that stopped. The battery must move while the grid holds: a
// steady house with a steady battery says nothing about the inverter, and a
// failing battery would look the same. The meter must also be live: its own
// measurement time moves on at least once per plateauMeterEvery on average
// over the run, and no single value makes up half of the samples. A driver
// that resends a cached value repeats it exactly; a real cap jitters (the
// home Sungrow's 4.32 kW cap had a 41 W spread). And the battery must not
// give a steady share of its order: it then follows the order, and the grid
// is steady because Core moves the order to hold it, as under a peak-power
// tariff.
func (o *plateauRun) liveCap(grid []float64) bool {
	median, iqr := middle(o.batteryW)
	if iqr <= math.Max(plateauFlatShare*median, plateauFloorW) {
		return false
	}
	share := make([]float64, len(o.batteryW))
	for i, w := range o.batteryW {
		share[i] = w / o.orderW[i]
	}
	if median, iqr := middle(share); iqr <= plateauFlatShare*median {
		return false
	}
	measured := 1
	for i := 1; i < len(o.gridAt); i++ {
		if o.gridAt[i].After(o.gridAt[i-1]) {
			measured++
		}
	}
	if time.Duration(measured)*plateauMeterEvery < o.last.Sub(o.start) {
		return false
	}
	same := map[float64]int{}
	for _, v := range grid {
		same[v]++
		if 2*same[v] >= len(grid) {
			return false
		}
	}
	return true
}

// close keeps each amount that stayed flat over the open run. An amount
// needs most of the run's samples, so a meter that came and went proves
// nothing.
func (p *Plateaus) close() {
	o := p.open
	p.open = nil
	if o == nil || o.n < plateauMinSamples {
		return
	}
	// A flat site and a flat pack cannot distinguish an inverter grid
	// hold from a battery limit. Require independent evidence before
	// carrying that power or current into every future planning slot.
	flatGrid := false
	for _, kind := range []string{LimitGridImport, LimitGridExport, LimitBatteryCurrent, LimitBatteryPower} {
		v := o.values[kind]
		if len(v) < plateauMinSamples || float64(len(v)) < 0.8*float64(o.n) {
			continue
		}
		median, iqr := middle(v)
		if iqr > math.Max(plateauFlatShare*median, floor(kind)) {
			continue
		}
		if kind == LimitGridImport || kind == LimitGridExport {
			flatGrid = true
			if !o.liveCap(v) {
				continue
			}
		}
		run := PlateauRun{PackEvidence: !flatGrid && !p.withinPlanLimit(o, kind, median), StartMs: o.start.UnixMilli(), EndMs: o.last.UnixMilli(), Median: median, Samples: len(v)}
		if o.soc != nil {
			lowest, highest := o.soc[0], o.soc[1]
			run.SoCMin, run.SoCMax = &lowest, &highest
		}
		series := p.series(directionOf(o.charge), kind, o.band)
		series.Runs = append(series.Runs, run)
	}
}

// withinPlanLimit reports whether the run's order asked no more than the limit
// the plan already has from this amount. A battery that falls short of such an
// order shows a battery that gives a share of what it is asked, not a lower
// limit: taking it as one would lower the plan, then the order, then what the
// battery gives, night after night. A limit that really fell reaches the plan
// when the runs behind the old one are gone.
func (p *Plateaus) withinPlanLimit(o *plateauRun, kind string, median float64) bool {
	orderW, _ := middle(o.orderW)
	batteryW, _ := middle(o.batteryW)
	// The order in the amount's own unit.
	asked := median * orderW / batteryW
	for _, s := range p.Series {
		if s.Direction != directionOf(o.charge) || s.Kind != kind || !sameBand(s.TempBandC, o.band) {
			continue
		}
		if limit, ok := s.planLimit(); ok && asked <= limit.Value+math.Max(plateauNearShare*limit.Value, floor(kind)) {
			return true
		}
	}
	return false
}

// prune drops runs older than plateauKeepFor, keeps the last plateauKeepMax
// of each series and drops empty series.
func (p *Plateaus) prune(now time.Time) {
	cutoff := now.Add(-plateauKeepFor).UnixMilli()
	kept := p.Series[:0]
	for _, s := range p.Series {
		runs := s.Runs[:0]
		for _, r := range s.Runs {
			if r.EndMs >= cutoff {
				runs = append(runs, r)
			}
		}
		if len(runs) > plateauKeepMax {
			runs = runs[len(runs)-plateauKeepMax:]
		}
		if len(runs) > 0 {
			s.Runs = runs
			kept = append(kept, s)
		}
	}
	p.Series = kept
}

func (p *Plateaus) series(direction, kind string, band *int) *PlateauSeries {
	for i := range p.Series {
		s := &p.Series[i]
		if s.Direction == direction && s.Kind == kind && sameBand(s.TempBandC, band) {
			return s
		}
	}
	p.Series = append(p.Series, PlateauSeries{Direction: direction, Kind: kind, TempBandC: band})
	return &p.Series[len(p.Series)-1]
}

// Explain returns the trusted plateau a shortfall sits on, if any: grid first,
// since it is the outer limit, then DC current, then battery power. A sample
// well below its plateau sits on none and keeps its warning, and a battery
// power or current plateau never explains a battery that gives less than
// plateauMinShare of its order.
func (p *Plateaus) Explain(s ShortfallSample) (Plateau, bool) {
	if p == nil || !finite(s.BatteryW) || s.BatteryW < PlateauMinShortfallW {
		return Plateau{}, false
	}
	band := tempBand(s.TempC)
	for _, c := range []struct {
		kind  string
		value *float64
	}{{gridKind(s.Charge), s.GridW}, {LimitBatteryCurrent, s.BatteryA}, {LimitBatteryPower, &s.BatteryW}} {
		if c.value == nil || !finite(*c.value) || (c.kind != gridKind(s.Charge) && !s.share()) {
			continue
		}
		for i := range p.Series {
			series := &p.Series[i]
			if series.Direction != directionOf(s.Charge) || series.Kind != c.kind || !sameBand(series.TempBandC, band) {
				continue
			}
			if known, ok := series.plateau(); ok && near(*c.value, known.Value, c.kind) {
				return known, true
			}
		}
	}
	return Plateau{}, false
}

// Known lists the trusted plateau of every series.
func (p *Plateaus) Known() []Plateau {
	out := []Plateau{}
	if p == nil {
		return out
	}
	for i := range p.Series {
		if known, ok := p.Series[i].plateau(); ok {
			out = append(out, known)
		}
	}
	return out
}

// KnownAt lists the trusted plateaus of the temperature band tempC is in, or
// of no band when tempC is nil, as Explain matches them. The planner reads
// them and holds each in every slot: a battery's temperature moves slowly
// over a plan, but its SoC does not, so a battery power or current plateau
// counts only the runs that may limit a whole plan (limitsPlan).
func (p *Plateaus) KnownAt(tempC *float64) []Plateau {
	band := tempBand(tempC)
	out := []Plateau{}
	if p == nil {
		return out
	}
	for _, series := range p.Series {
		if !sameBand(series.TempBandC, band) {
			continue
		}
		if known, ok := series.planLimit(); ok {
			out = append(out, known)
		}
	}
	return out
}

// planLimit is the trusted plateau of the runs that may limit a whole plan.
func (s PlateauSeries) planLimit() (Plateau, bool) {
	if s.Kind == LimitBatteryPower || s.Kind == LimitBatteryCurrent {
		var runs []PlateauRun
		for _, r := range s.Runs {
			if r.limitsPlan(s.Direction) {
				runs = append(runs, r)
			}
		}
		s.Runs = runs
	}
	return s.plateau()
}

// plateau is the series' trusted plateau: of the groups of runs that agree,
// the newest one seen at least plateauTrustRuns times on two days. A lower
// level becomes normal only once it repeats like that; until then the old
// one stands and a run at the new level does not match it.
func (s *PlateauSeries) plateau() (Plateau, bool) {
	runs := append([]PlateauRun(nil), s.Runs...)
	sort.Slice(runs, func(i, j int) bool { return runs[i].StartMs < runs[j].StartMs })
	var groups [][]PlateauRun
	for _, r := range runs {
		best := -1
		for i, g := range groups {
			if near(r.Median, groupValue(g), s.Kind) && (best < 0 || g[len(g)-1].StartMs > groups[best][len(groups[best])-1].StartMs) {
				best = i
			}
		}
		if best < 0 {
			groups = append(groups, []PlateauRun{r})
		} else {
			groups[best] = append(groups[best], r)
		}
	}
	var trusted []Plateau
	for _, g := range groups {
		if len(g) < plateauTrustRuns || days(g) < 2 {
			continue
		}
		trusted = append(trusted, Plateau{Direction: s.Direction, Kind: s.Kind, TempBandC: s.TempBandC, Value: groupValue(g),
			Unit: unit(s.Kind), Seen: len(g), SinceMs: g[0].StartMs, LastMs: g[len(g)-1].EndMs})
	}
	if len(trusted) == 0 {
		return Plateau{}, false
	}
	sort.Slice(trusted, func(i, j int) bool { return trusted[i].LastMs > trusted[j].LastMs })
	current := trusted[0]
	if len(trusted) > 1 {
		earlier := trusted[1]
		current.Earlier = &earlier
	}
	return current, true
}

func groupValue(g []PlateauRun) float64 {
	v := make([]float64, len(g))
	for i, r := range g {
		v[i] = r.Median
	}
	m, _ := middle(v)
	return m
}

// days counts the days a group of runs (sorted by start) was seen on: a run
// starting plateauDayApart after the last counted day starts a new one.
func days(g []PlateauRun) int {
	n, anchor := 0, int64(0)
	for _, r := range g {
		if n == 0 || r.StartMs-anchor >= plateauDayApart.Milliseconds() {
			n, anchor = n+1, r.StartMs
		}
	}
	return n
}

// middle returns the median and the interquartile range.
func middle(v []float64) (median, iqr float64) {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	q := func(f float64) float64 {
		x := f * float64(len(s)-1)
		lo := int(math.Floor(x))
		hi := min(lo+1, len(s)-1)
		return s[lo] + (x-float64(lo))*(s[hi]-s[lo])
	}
	return q(0.5), q(0.75) - q(0.25)
}

func near(v, ref float64, kind string) bool {
	return math.Abs(v-ref) <= math.Max(plateauNearShare*math.Abs(ref), floor(kind))
}

func floor(kind string) float64 {
	if kind == LimitBatteryCurrent {
		return plateauFloorA
	}
	return plateauFloorW
}

func unit(kind string) string {
	if kind == LimitBatteryCurrent {
		return "A"
	}
	return "W"
}

func directionOf(charge bool) string {
	if charge {
		return "charge"
	}
	return "discharge"
}

func tempBand(c *float64) *int {
	if c == nil || !finite(*c) {
		return nil
	}
	b := int(math.Floor(*c/plateauTempBandC)) * plateauTempBandC
	return &b
}

func sameBand(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// PlateauView is what GET /api/battery_models shows: the trusted plateaus,
// each with the one it replaced, and the runs behind them.
type PlateauView struct {
	Known  []Plateau       `json:"known"`
	Series []PlateauSeries `json:"series"`
}

// View copies the plateaus for the API.
func (p *Plateaus) View() PlateauView {
	v := PlateauView{Known: p.Known(), Series: []PlateauSeries{}}
	if p == nil {
		return v
	}
	for _, s := range p.Series {
		s.Runs = append([]PlateauRun(nil), s.Runs...)
		v.Series = append(v.Series, s)
	}
	return v
}
