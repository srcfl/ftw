package heatrules

import (
	"math"
	"sort"
	"strconv"
	"time"
)

// Slot is one price slot: start and length in seconds, and the price.
type Slot struct {
	Start float64 `json:"s"`
	Len   float64 `json:"l"`
	Price float64 `json:"p"`
}

// Guess is the house model's, as now and with the heat pump paused.
type Guess struct {
	Ahead float64 `json:"ahead"`
	Off   float64 `json:"off"`
}

// Model is what the house model says of a pause. Nil where one is used means
// it is missing, old or not trusted.
type Model struct {
	Power3   *Guess  `json:"power3,omitempty"` // kW, the next three hours
	Power8   *Guess  `json:"power8,omitempty"` // kW, the next eight
	HotWater float64 `json:"hot_water"`        // °C after a pause
}

// RoomIn is a room as read now.
type RoomIn struct {
	TempC     *float64 `json:"t,omitempty"`
	Fresh     bool     `json:"fresh"`
	SetpointC *float64 `json:"sp,omitempty"`
	// PausedC is the model's guess twelve hours on if paused, trusted or not:
	// it can only stop a pause.
	PausedC *float64 `json:"paused,omitempty"`
}

// PumpIn is everything the heat pump's rules read.
type PumpIn struct {
	Now         float64           `json:"now"`
	Slots       []Slot            `json:"-"` // rising, from some hours back
	Outdoor     map[int64]float64 `json:"-"` // forecast by the hour's start
	OutdoorC    *float64          `json:"out,omitempty"`
	HotWaterC   *float64          `json:"hw,omitempty"`
	CurveOffset float64           `json:"offset"` // the device's now
	// HotWaterBusy is that someone else holds the hot water mode.
	HotWaterBusy bool     `json:"busy,omitempty"`
	Rooms        []RoomIn `json:"rooms"` // as Pump.Rooms
	Model        *Model   `json:"model,omitempty"`
}

// Window is a pause, in seconds.
type Window struct {
	From float64 `json:"from"`
	To   float64 `json:"to"`
}

// Fire is one fire in a stove, as the rooms showed it.
type Fire struct {
	Start  int64    `json:"start"`
	NormC  float64  `json:"norm_c"`
	TopC   float64  `json:"top_c"`
	LowC   *float64 `json:"low_c,omitempty"`
	TooLow bool     `json:"too_low,omitempty"`
}

// PumpState is what must outlive a restart.
type PumpState struct {
	Windows      []Window        `json:"windows,omitempty"`
	NoPauseUntil float64         `json:"no_pause_until,omitempty"`
	PreheatFrom  *float64        `json:"preheat_from,omitempty"`
	Economy      bool            `json:"economy,omitempty"`
	LowerC       float64         `json:"lower_c,omitempty"`
	HotWaterOurs bool            `json:"hot_water_ours,omitempty"`
	LoopsLow     bool            `json:"loops_low,omitempty"`
	LoopsHome    map[int]float64 `json:"loops_home,omitempty"`
	LoopsOpen    []int           `json:"loops_open,omitempty"`
	LoopsStep    map[int]float64 `json:"loops_step,omitempty"`
	LoopsBack    float64         `json:"loops_back,omitempty"`
	Fire         *Fire           `json:"fire,omitempty"`
	Fires        []Fire          `json:"fires,omitempty"`
	FirePauses   []int64         `json:"fire_pauses,omitempty"`
	FirePaused   *int64          `json:"fire_paused,omitempty"`
	FireRest     float64         `json:"fire_rest,omitempty"`
	// History is each room's quarter means for a day, for the fire.
	History []map[int64]*Mean `json:"history,omitempty"`
}

// Mean is a running mean.
type Mean struct {
	Sum float64 `json:"s"`
	N   int     `json:"n"`
}

// Hot water modes.
const (
	HotWaterEconomy = "economy"
	HotWaterNormal  = "normal"
	HotWaterComfort = "comfort"
)

// LoopSet is a setpoint one room's loop should have.
type LoopSet struct {
	Room  int     `json:"room"`
	C     float64 `json:"c"`
	HoldS int     `json:"hold_s"`
}

// PumpOut is what the rules would have the heat pump and the loops do.
type PumpOut struct {
	Pause       bool    `json:"pause"`
	CurveOffset float64 `json:"curve_offset"`
	// HotWater is empty when the rules leave the mode alone.
	HotWater string    `json:"hot_water,omitempty"`
	Loops    []LoopSet `json:"loops,omitempty"`
	Windows  []Window  `json:"windows,omitempty"`
	Reasons  []string  `json:"reasons,omitempty"`
}

func sum(xs []Slot, f func(Slot) float64) float64 {
	var s float64
	for _, x := range xs {
		s += f(x)
	}
	return s
}
func secs(x Slot) float64 { return x.Len }
func cost(x Slot) float64 { return x.Len * x.Price }

func between(xs []Slot, from, to float64) []Slot {
	var out []Slot
	for _, x := range xs {
		if from <= x.Start && x.Start < to {
			out = append(out, x)
		}
	}
	return out
}

func hour(t float64) int64 { return int64(t) / 3600 * 3600 }

// round is half to even on the exact decimal value.
func round(x float64, digits int) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', digits, 64), 64)
	return v
}

func deg(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) + " °C" }

// run is one decision: the rules with the day's mode applied.
type run struct {
	*Pump
	in     PumpIn
	st     *PumpState
	out    PumpOut
	limits []Limit
	lower  float64
}

func (r *run) say(s string) { r.out.Reasons = append(r.out.Reasons, s) }

func (r *run) minC() float64 { return r.MinC - r.lower }

func (r *run) maxMinutes(outdoorC float64) float64 {
	for _, l := range r.limits {
		if outdoorC >= l.MinOutdoorC {
			return float64(l.MaxMinutes)
		}
	}
	return 0
}

func (r *run) peak(i int) bool {
	s, p := r.in.Slots[i], r.Peak
	low := math.Inf(1)
	for _, x := range between(r.in.Slots, s.Start, s.Start+p.WindowH*3600) {
		low = min(low, x.Price)
	}
	return s.Price >= p.MinPrice && s.Price >= p.Factor*low && s.Price-low >= p.MinDiff
}

// peakWindows is the pause in each peak, for a house whose model is not
// trusted: the dearest unbroken stretch the cold allows.
func (r *run) peakWindows() []Window {
	var runs [][]Slot
	open := false
	for i, x := range r.in.Slots {
		if x.Start+x.Len <= r.in.Now {
			continue
		}
		if !r.peak(i) {
			open = false
			continue
		}
		if n := len(runs); open && math.Abs(runs[n-1][len(runs[n-1])-1].end()-x.Start) < 1 {
			runs[n-1] = append(runs[n-1], x)
		} else {
			runs = append(runs, []Slot{x})
		}
		open = true
	}
	var out []Window
	for _, k := range runs {
		a, b := k[0].Start, k[len(k)-1].end()
		coldest, known := math.Inf(1), false
		for t := int64(a); t < int64(b); t += 3600 {
			if c, ok := r.in.Outdoor[t/3600*3600]; ok {
				coldest, known = min(coldest, c), true
			}
		}
		if !known && r.in.OutdoorC != nil {
			coldest, known = *r.in.OutdoorC, true
		}
		mx := 0.0
		if known {
			mx = r.maxMinutes(coldest)
		}
		if mx <= 0 || b-a < float64(r.MinMinutes)*60 {
			continue
		}
		best, bestV := Window{a, min(b, a+mx*60)}, -1.0
		for j := range k {
			v, e := 0.0, j
			for e < len(k) && k[e].end() <= k[j].Start+mx*60+1 {
				v += k[e].Price * k[e].Len
				e++
			}
			if v > bestV && e > j {
				bestV, best = v, Window{k[j].Start, k[e-1].end()}
			}
		}
		out = append(out, best)
	}
	return out
}

func (s Slot) end() float64 { return s.Start + s.Len }

// shiftKW is the electricity a pause moves.
func (r *run) shiftKW(m *Model) float64 {
	if m.Power3 != nil {
		return max(0, min(r.MaxShiftKW, max(0, m.Power3.Ahead-m.Power3.Off)))
	}
	net := max(0, (m.Power8.Ahead-m.Power8.Off)*8/3)
	moved := max(0, m.Power8.Ahead*r.PauseShare)
	return max(0, min(r.MaxShiftKW, max(net, moved)))
}

// modelWindows is the pauses whose moved electricity is worth enough. All of
// the heat is taken to be bought back right after, so letting the house cool
// never looks like a gain.
func (r *run) modelWindows(shift float64, coldestRoom *float64) []Window {
	now := r.in.Now
	var done, taken, out []Window
	for _, w := range r.st.Windows {
		if w.To > now-86400 {
			done = append(done, w)
		}
	}
	for _, w := range done {
		if w.From <= now && now < w.To {
			out = append(out, w)
			break
		}
	}
	var left []Slot
	for _, x := range r.in.Slots {
		if x.end() > now {
			left = append(left, x)
		}
	}
	type offer struct{ saving, from, to float64 }
	var offers []offer
	for j := range left {
		coldest, worth := math.Inf(1), 0.0
		for k := j; k < len(left); k++ {
			a, b := left[j].Start, left[k].end()
			if k > j && math.Abs(left[k-1].end()-left[k].Start) > 1 {
				break
			}
			t, ok := r.in.Outdoor[hour(left[k].Start)]
			if !ok {
				if r.in.OutdoorC == nil {
					break
				}
				t = *r.in.OutdoorC
			}
			coldest = min(coldest, t)
			mx := r.maxMinutes(coldest)
			if coldestRoom != nil {
				mx = min(mx, max(0, (*coldestRoom-r.minC())/r.RoomFallKPerH*60))
			}
			if b-a > mx*60+1 {
				break
			}
			worth += left[k].Price * left[k].Len
			if b-a < float64(r.MinMinutes)*60 {
				continue
			}
			after := between(left, b, b+r.PaybackH*3600)
			s := sum(after, secs)
			if s < (r.PaybackH-1)*3600 {
				continue // the prices right after are not known yet
			}
			gap := worth/(b-a) - sum(after, cost)/s
			saving := shift * (b - a) / 3600 * gap
			if gap >= r.MinPriceGap && saving >= r.MinSaving {
				offers = append(offers, offer{saving, a, b})
			}
		}
	}
	sort.SliceStable(offers, func(i, j int) bool {
		a, b := offers[i], offers[j]
		if a.saving != b.saving {
			return a.saving > b.saving
		}
		if a.from != b.from {
			return a.from > b.from
		}
		return a.to > b.to
	})
	taken = append(taken, done...)
	rest := r.RestH * 3600
	for _, o := range offers {
		used, free := o.to-o.from, true
		for _, w := range taken {
			if o.from < w.To+rest && w.From < o.to+rest {
				free = false
			}
			if w.To > o.to-86400 && w.From < o.from+86400 {
				used += w.To - w.From
			}
		}
		if !free || used > float64(r.MaxMinutesPerDay)*60 {
			continue
		}
		taken = append(taken, Window{o.from, o.to})
		out = append(out, Window{o.from, o.to})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].From < out[j].From })
	return out
}

// lock keeps a pause that has begun as it was: otherwise the dearest stretch
// slides on as the peak's start passes, and the pause grows past its limit.
func (r *run) lock(windows []Window) []Window {
	now := r.in.Now
	var kept, out []Window
	for _, w := range r.st.Windows {
		if w.To > now-86400 {
			kept = append(kept, w)
		}
	}
next:
	for _, f := range windows {
		hit := false
		for _, w := range kept {
			if w.From <= now && now < w.To && f.From < w.To {
				f, hit = w, true
				break
			}
		}
		if !hit && f.From <= now {
			for _, w := range kept {
				if w.To <= now && w.To > f.From-3*3600 {
					continue next // this peak has had its pause
				}
			}
			at := -1
			for i, w := range kept {
				if int64(w.From) == int64(f.From) {
					at = i
				}
			}
			if at >= 0 {
				kept[at] = f
			} else {
				kept = append(kept, f)
			}
		}
		out = append(out, f)
	}
	r.st.Windows = kept
	return out
}

// preheatSlots is the cheapest slots before the next pause.
func (r *run) preheatSlots(windows []Window, next *Window) map[float64]bool {
	p := r.Preheat
	if next == nil || p == nil {
		return nil
	}
	in := between(r.in.Slots, next.From, next.To)
	if len(in) == 0 {
		return nil
	}
	price := sum(in, cost) / sum(in, secs)
	day := between(r.in.Slots, next.From-12*3600, next.From+12*3600)
	if len(day) == 0 {
		day = r.in.Slots
	}
	mean := sum(day, cost) / sum(day, secs)
	top := min(price*p.PriceFactor, price-p.MinDiff, mean*p.MeanFactor)
	var can []Slot
	for _, x := range between(r.in.Slots, next.From-p.LookH*3600, next.From) {
		inside := false
		for _, w := range windows {
			inside = inside || (w.From <= x.Start && x.Start < w.To)
		}
		if x.Price <= top && !inside {
			can = append(can, x)
		}
	}
	return cheapest(can, p.MaxH*3600)
}

// cheapest is the starts of the cheapest slots that fill s seconds.
func cheapest(xs []Slot, s float64) map[float64]bool {
	xs = append([]Slot(nil), xs...)
	sort.SliceStable(xs, func(i, j int) bool { return xs[i].Price < xs[j].Price })
	out, used := map[float64]bool{}, 0.0
	for _, x := range xs {
		if used >= s {
			break
		}
		out[x.Start] = true
		used += x.Len
	}
	return out
}

func (r *run) dayAhead() []Slot {
	var out []Slot
	for _, x := range r.in.Slots {
		if r.in.Now-x.Len < x.Start && x.Start < r.in.Now+86400 {
			out = append(out, x)
		}
	}
	return out
}

// hotWater is the mode for now: economy through dear hours, comfort in the
// cheapest ones when dear ones follow.
func (r *run) hotWater(paused bool) string {
	w := r.HotWater
	if w == nil {
		return ""
	}
	ahead := r.dayAhead()
	if sum(ahead, secs) < 8*3600 {
		return ""
	}
	var cur *Slot
	for i, x := range ahead {
		if x.Start <= r.in.Now && r.in.Now < x.end() {
			cur = &ahead[i]
			break
		}
	}
	if cur == nil {
		return ""
	}
	mean := sum(ahead, cost) / sum(ahead, secs)
	if (paused || cur.Price >= w.DearFactor*mean) && (r.in.HotWaterC == nil || *r.in.HotWaterC >= w.MinC) {
		return HotWaterEconomy
	}
	top, any := math.Inf(-1), false
	for _, x := range ahead {
		if x.Start >= cur.Start && x.Start < r.in.Now+w.PeakWithinH*3600 {
			top, any = max(top, x.Price), true
		}
	}
	if any && top >= w.PeakFactor*cur.Price && top-cur.Price >= w.PeakDiff && cur.Price <= w.CheapFactor*mean {
		if cheapest(between(r.in.Slots, r.in.Now-6*3600, r.in.Now+12*3600), w.ComfortH*3600)[cur.Start] {
			return HotWaterComfort
		}
	}
	return ""
}

// rooms is the fresh temperatures of the rooms that decide, and whether all
// of them have one.
func (r *run) rooms() (lowest, highest float64, all, any bool) {
	lowest, highest, all = math.Inf(1), math.Inf(-1), true
	for i, c := range r.Rooms {
		if !c.Decides {
			continue
		}
		in := r.in.Rooms[i]
		if in.TempC == nil || !in.Fresh || *in.TempC <= 10 || *in.TempC >= 35 {
			all = false
			continue
		}
		any = true
		lowest, highest = min(lowest, *in.TempC), max(highest, *in.TempC)
	}
	return lowest, highest, all && any, any
}

// tooCold names a room the model puts too low twelve hours after a pause.
func (r *run) tooCold() string {
	for i, c := range r.Rooms {
		if p := r.in.Rooms[i].PausedC; c.Decides && p != nil && *p < r.MinForecastC-r.lower {
			return c.Name + " would fall to " + deg(*p)
		}
	}
	return ""
}

// Decide is what the rules would do now. It changes st, and nothing else.
func (p *Pump) Decide(in PumpIn, st *PumpState, loc *time.Location) PumpOut {
	r := &run{Pump: p, in: in, st: st, limits: p.Limits}
	if len(in.Rooms) != len(p.Rooms) {
		r.say("the rooms are not the ones configured")
		return r.out
	}
	r.mode(loc)
	// The day's mean needs the whole day. The rest looks eight hours back.
	var recent []Slot
	for _, x := range r.in.Slots {
		if x.Start >= in.Now-8*3600 {
			recent = append(recent, x)
		}
	}
	r.in.Slots = recent
	r.remember()
	r.decide()
	if p.Loops != nil {
		r.loops(r.out.Pause)
	}
	return r.out
}

// mode takes the day's, kept from a pause's start until the loops are back.
func (r *run) mode(loc *time.Location) {
	e := r.Economy
	if !r.st.LoopsLow && len(r.st.LoopsHome) == 0 {
		r.st.Economy = e.on(DayMean(r.in.Slots, r.in.Now, loc))
		r.st.LowerC = 0
		if r.st.Economy {
			r.st.LowerC = e.LowerC
		}
	}
	r.lower = r.st.LowerC
	if r.st.Economy && e != nil {
		if len(e.Limits) > 0 {
			r.limits = e.Limits
		}
		r.say("economy day")
	}
}

func (r *run) decide() {
	now := r.in.Now
	lowest, highest, all, any := r.rooms()
	cur := -1
	for i, x := range r.in.Slots {
		if x.Start <= now && now < x.end() {
			cur = i
			break
		}
	}
	peakNow := cur >= 0 && r.peak(cur)

	begun := false
	var running *Window
	for i, w := range r.st.Windows {
		if w.From <= now && now < w.To {
			begun = true
			if running == nil {
				running = &r.st.Windows[i]
			}
		}
	}
	var windows []Window
	if r.in.Model != nil && (r.in.Model.Power3 != nil || r.in.Model.Power8 != nil) {
		var room *float64
		if all {
			room = &lowest
		}
		windows = r.modelWindows(r.shiftKW(r.in.Model), room)
	} else {
		r.in.Model = nil
		r.say("the house model is not ready: pausing by peaks")
		windows = r.peakWindows()
		if running != nil {
			over := false
			for _, f := range windows {
				over = over || (f.From < running.To && running.From < f.To)
			}
			if !over {
				windows = append(windows, *running)
				sort.SliceStable(windows, func(i, j int) bool { return windows[i].From < windows[j].From })
			}
		}
	}
	windows = r.lock(windows)
	r.out.Windows = windows
	var active, next *Window
	for i, w := range windows {
		if active == nil && w.From <= now && now < w.To {
			active = &windows[i]
		}
		if next == nil && w.From > now {
			next = &windows[i]
		}
	}
	busy := r.in.HotWaterBusy && !r.st.HotWaterOurs
	fire := r.fire(cur, lowest, all)

	switch {
	case busy:
		r.say("someone else holds the hot water")
	case active != nil:
		hw := 99.0
		if r.in.HotWaterC != nil {
			hw = *r.in.HotWaterC
		}
		hwMin := math.Inf(-1)
		if r.HotWater != nil {
			hwMin = r.HotWater.MinC
		}
		stop := func(why string) {
			r.say(why)
			r.st.NoPauseUntil = active.To
		}
		switch {
		case now < r.st.NoPauseUntil:
			r.say("this pause was ended early")
		case !all:
			r.say("a room has no fresh reading")
		case hw < hwMin:
			stop("the hot water is " + deg(hw))
		case r.in.Model != nil && !begun && r.HotWater != nil && r.in.Model.HotWater-r.HotWater.MarginC < hwMin:
			stop("the hot water would fall to " + deg(r.in.Model.HotWater-r.HotWater.MarginC))
		case lowest < r.minC():
			stop("a room is " + deg(lowest))
		case !begun && r.tooCold() != "":
			stop(r.tooCold())
		default:
			r.out.Pause, r.out.CurveOffset = true, r.PauseOffset
			r.say("paused")
		}
	case fire && r.Fire.Act:
		r.out.Pause, r.out.CurveOffset = true, r.PauseOffset
	case next != nil && cur >= 0 && !peakNow && r.preheatSlots(windows, next)[r.in.Slots[cur].Start]:
		switch {
		case !all:
			r.say("no preheating: a room has no fresh reading")
		case highest >= r.Preheat.StopC:
			r.say("no preheating: warm enough")
		default:
			if r.st.PreheatFrom == nil {
				r.st.PreheatFrom = &now
			}
			r.out.CurveOffset = r.Preheat.Offset
			if now-*r.st.PreheatFrom < r.Preheat.SoftMinutes*60 {
				r.out.CurveOffset = r.Preheat.SoftOffset
			}
			r.say("preheating")
		}
	default:
		r.st.PreheatFrom = nil
		r.ordinary(cur, peakNow, next, lowest, any)
	}
	if !busy {
		r.out.HotWater = r.hotWater(r.out.Pause)
		if r.out.HotWater != "" {
			r.st.HotWaterOurs = true
		} else if r.st.HotWaterOurs {
			r.out.HotWater, r.st.HotWaterOurs = HotWaterNormal, false
		}
	}
}

// ordinary is the curve outside pauses and preheating.
func (r *run) ordinary(cur int, peakNow bool, next *Window, lowest float64, any bool) {
	now := r.in.Now
	ahead := r.dayAhead()
	if l := r.PreLower; l != nil && next != nil && next.From-now > 0 && next.From-now <= l.Minutes*60 && cur >= 0 && len(ahead) > 0 {
		if mean := sum(ahead, cost) / sum(ahead, secs); mean != 0 && (peakNow || r.in.Slots[cur].Price >= l.DearFactor*mean) {
			if !any || lowest >= r.minC() {
				r.out.CurveOffset = r.PauseOffset
				r.say("lowered ahead of a pause")
			}
			return
		}
	}
	if r.st.Economy && r.Economy != nil && any && lowest >= r.minC() {
		if o := r.Economy.offset(r.in.OutdoorC); o != 0 {
			r.out.CurveOffset = o
			r.say("lowered for an economy day")
			return
		}
	}
	if w := r.Milder; w != nil && r.in.OutdoorC != nil {
		s, n := 0.0, 0
		for h := w.FromH; h < w.ToH; h++ {
			if t, ok := r.in.Outdoor[(int64(now)/3600+int64(h))*3600]; ok {
				s += t
				n++
			}
		}
		if n > 0 && s/float64(n)-*r.in.OutdoorC >= w.RiseK {
			r.out.CurveOffset = w.Offset
			r.say("lowered: milder weather is coming")
		}
	}
}

// loops closes the rooms' loops through a pause, leaves one open in a room
// that needs it, and opens them again one at a time, coldest first.
func (r *run) loops(paused bool) {
	l, st, now := r.Loops, r.st, r.in.Now
	low := l.SetbackC - r.lower
	home := func(n int) float64 {
		if v, ok := st.LoopsHome[n]; ok {
			return v
		}
		return r.Rooms[n].HomeC
	}
	reads := func(n int, v float64) bool {
		sp := r.in.Rooms[n].SetpointC
		return sp != nil && *sp == v
	}
	set := func(n int, c float64, hold int) { r.out.Loops = append(r.out.Loops, LoopSet{n, c, hold}) }
	open := map[int]bool{}
	for _, n := range st.LoopsOpen {
		open[n] = true
	}
	temp := func(n int, none float64) float64 {
		if t := r.in.Rooms[n].TempC; t != nil {
			return *t
		}
		return none
	}
	switch {
	case paused:
		if len(st.LoopsHome) == 0 {
			st.LoopsHome = map[int]float64{}
			for n, c := range r.Rooms {
				st.LoopsHome[n] = c.HomeC
				if sp := r.in.Rooms[n].SetpointC; sp != nil && *sp != low {
					st.LoopsHome[n] = *sp
				}
			}
		}
		st.LoopsLow = true
		for n, c := range r.Rooms {
			t := 99.0
			if c.Decides {
				t = temp(n, 99)
			}
			if t < l.OpenBelowC-r.lower {
				open[n] = true
			} else if t >= l.CloseAtC-r.lower {
				delete(open, n)
			}
		}
		st.LoopsOpen, st.LoopsStep = nil, nil
		for n := range r.Rooms {
			if open[n] {
				st.LoopsOpen = append(st.LoopsOpen, n)
				if reads(n, low) {
					set(n, home(n), 60)
				}
			}
		}
		for n := range r.Rooms {
			if !open[n] {
				set(n, low, 900)
			}
		}
	case st.LoopsLow:
		if len(st.LoopsStep) == 0 {
			order := make([]int, len(r.Rooms))
			for n := range order {
				order[n] = n
			}
			sort.SliceStable(order, func(i, j int) bool {
				a, b := order[i], order[j]
				if r.Rooms[a].Decides != r.Rooms[b].Decides {
					return r.Rooms[a].Decides
				}
				return temp(a, 0) < temp(b, 0)
			})
			st.LoopsStep = map[int]float64{}
			for i, n := range order {
				st.LoopsStep[n] = now + float64(i)*l.StepMinutes*60
			}
		}
		waiting := false
		for n := range r.Rooms {
			if st.LoopsStep[n] > now && !open[n] {
				waiting = true
				set(n, low, 900)
			} else {
				set(n, home(n), 60)
			}
		}
		if waiting {
			r.say("opening the loops one at a time")
		} else {
			st.LoopsLow, st.LoopsBack = false, now
			st.LoopsStep, st.LoopsOpen = nil, nil
		}
	case len(st.LoopsHome) > 0:
		// The old setpoints are forgotten once they have been read back.
		wrong := false
		for n := range r.Rooms {
			wrong = wrong || !reads(n, home(n))
		}
		if wrong && now-st.LoopsBack < 1800 {
			for n := range r.Rooms {
				if !reads(n, home(n)) && reads(n, low) { // any other value is someone's own
					set(n, home(n), 60)
				}
			}
		} else {
			st.LoopsHome, st.LoopsBack = nil, 0
		}
	}
}
