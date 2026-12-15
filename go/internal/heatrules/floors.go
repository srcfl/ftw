package heatrules

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

// Floors is the rules for rooms with an electric floor whose thermostat is
// steered by its setpoint. The planner may raise or lower the air's setpoint;
// beside it the floor has a comfort of its own.
type Floors struct {
	Rooms   []FloorRoom `yaml:"rooms" json:"rooms"`
	Economy *Economy    `yaml:"economy,omitempty" json:"economy,omitempty"`

	// MinC and MaxC bound the air's setpoint. A room the owner keeps lower
	// keeps its own.
	MinC float64 `yaml:"min_c" json:"min_c"`
	MaxC float64 `yaml:"max_c" json:"max_c"`
	// HorizonH is how far ahead is planned.
	HorizonH int `yaml:"horizon_h" json:"horizon_h"`
	// A degree under the owner's setpoint for an hour costs ComfortCost, or
	// EconomyCost on an economy day, and one over it StoreCost.
	ComfortCost float64 `yaml:"comfort_cost" json:"comfort_cost"`
	EconomyCost float64 `yaml:"economy_cost" json:"economy_cost"`
	StoreCost   float64 `yaml:"store_cost" json:"store_cost"`
	// LowerMaxK is how far the plan may lower, and only in slots DearFactor
	// of the mean. In a Peak it may lower all the way, for PeakMaxH.
	LowerMaxK  float64 `yaml:"lower_max_k" json:"lower_max_k"`
	DearFactor float64 `yaml:"dear_factor" json:"dear_factor"`
	Peak       Peak    `yaml:"peak" json:"peak"`
	PeakMaxH   int     `yaml:"peak_max_h" json:"peak_max_h"`
	// A plan must save SaveShare of the cost and SaveMin, a change of one slot
	// SlotMin, and all rooms together SavePerDay; once on, the last holds
	// until KeepShare of it.
	SaveShare  float64 `yaml:"save_share" json:"save_share"`
	SaveMin    float64 `yaml:"save_min" json:"save_min"`
	SlotMin    float64 `yaml:"slot_min" json:"slot_min"`
	SavePerDay float64 `yaml:"save_per_day" json:"save_per_day"`
	KeepShare  float64 `yaml:"keep_share" json:"keep_share"`

	// CheapDay and DearDay are the day's mean prices at which a floor has all
	// and none of its extra comfort.
	CheapDay float64 `yaml:"cheap_day" json:"cheap_day"`
	DearDay  float64 `yaml:"dear_day" json:"dear_day"`
	// FloorPeak lets the floors down, and so does a slot DearFactor of the
	// next twelve hours' mean. CheapFactor of it with a slot CheapPeak of it
	// ahead stores heat in them.
	FloorPeak   Peak    `yaml:"floor_peak" json:"floor_peak"`
	CheapFactor float64 `yaml:"cheap_factor" json:"cheap_factor"`
	CheapPeak   float64 `yaml:"cheap_peak" json:"cheap_peak"`
	// HysteresisK is how far over its comfort a floor is warmed, and LiftK how
	// far over the air the setpoint is put to do it.
	HysteresisK float64 `yaml:"hysteresis_k" json:"hysteresis_k"`
	LiftK       float64 `yaml:"lift_k" json:"lift_k"`
	// A floor WaitMarginK over its least waits for a slot WaitFactor of the
	// price now, if one comes within WaitH.
	WaitH       int     `yaml:"wait_h" json:"wait_h"`
	WaitFactor  float64 `yaml:"wait_factor" json:"wait_factor"`
	WaitMarginK float64 `yaml:"wait_margin_k" json:"wait_margin_k"`
	// FloorOverAirK is how much warmer than the air the floor is taken to be
	// where the thermostat regulates on the floor.
	FloorOverAirK float64 `yaml:"floor_over_air_k" json:"floor_over_air_k"`
	// No heat is stored in a room whose air has moved at most SteadyK in
	// SteadyH hours while its heater ran SteadyShare of them.
	SteadyH     int     `yaml:"steady_h" json:"steady_h"`
	SteadyK     float64 `yaml:"steady_k" json:"steady_k"`
	SteadyShare float64 `yaml:"steady_share" json:"steady_share"`
	// Active is when the rooms with a rest are used, and BeforeH how long
	// before it heat may be stored for it.
	Active  []Hours `yaml:"active,omitempty" json:"active,omitempty"`
	BeforeH float64 `yaml:"before_h" json:"before_h"`
}

// Hours is a time of day, from From up to To, on weekdays, weekends or both.
type Hours struct {
	From float64 `yaml:"from" json:"from"`
	To   float64 `yaml:"to" json:"to"`
	Days string  `yaml:"days,omitempty" json:"days,omitempty"` // "", "weekday" or "weekend"
}

// FloorRoom is one room. Readings are "<driver>/<metric>".
type FloorRoom struct {
	Name              string   `yaml:"name" json:"name"`
	Air               string   `yaml:"air" json:"air"` // also the house model's key
	Floor             string   `yaml:"floor,omitempty" json:"floor,omitempty"`
	OnFloor           string   `yaml:"on_floor,omitempty" json:"on_floor,omitempty"` // above 0 when it regulates on the floor
	Limited           string   `yaml:"limited,omitempty" json:"limited,omitempty"`   // above 0 when it holds its floor back
	Heating           string   `yaml:"heating,omitempty" json:"heating,omitempty"`   // above 0 while it heats
	SetpointC         float64  `yaml:"setpoint_c" json:"setpoint_c"`                 // the owner's, for the air
	MinSetC           float64  `yaml:"min_set_c" json:"min_set_c"`                   // the thermostat's own range
	MaxSetC           float64  `yaml:"max_set_c" json:"max_set_c"`
	FloorMinC         *float64 `yaml:"floor_min_c,omitempty" json:"floor_min_c,omitempty"` // never colder
	ComfortC          *float64 `yaml:"comfort_c,omitempty" json:"comfort_c,omitempty"`
	CheapDayC         *float64 `yaml:"cheap_day_c,omitempty" json:"cheap_day_c,omitempty"` // comfort on a cheap day
	DearMinusK        *float64 `yaml:"dear_minus_k,omitempty" json:"dear_minus_k,omitempty"`
	EconomyDearMinusK float64  `yaml:"economy_dear_minus_k,omitempty" json:"economy_dear_minus_k,omitempty"`
	PeakMinusK        *float64 `yaml:"peak_minus_k,omitempty" json:"peak_minus_k,omitempty"`
	StoreK            *float64 `yaml:"store_k,omitempty" json:"store_k,omitempty"`
	FloorMaxC         float64  `yaml:"floor_max_c" json:"floor_max_c"` // no heat is stored above
	RestFloorK        *float64 `yaml:"rest_floor_k,omitempty" json:"rest_floor_k,omitempty"`
	RestAirK          *float64 `yaml:"rest_air_k,omitempty" json:"rest_air_k,omitempty"`
	// Door guards the room while its outer door is open and DoorMinutes after.
	Door        string  `yaml:"door,omitempty" json:"door,omitempty"`
	DoorMinutes float64 `yaml:"door_minutes,omitempty" json:"door_minutes,omitempty"`
	// PumpFirst stores nothing while the heat pump preheats the house.
	PumpFirst bool `yaml:"pump_first,omitempty" json:"pump_first,omitempty"`
}

func (f *Floors) validate() error {
	if len(f.Rooms) == 0 {
		return errors.New("rooms: at least one")
	}
	for _, r := range f.Rooms {
		if r.Name == "" || r.Air == "" {
			return errors.New("rooms: each needs a name and an air sensor")
		}
		if r.MinSetC < 5 || r.MaxSetC > 35 || r.MinSetC >= r.MaxSetC {
			return fmt.Errorf("rooms: %s: need 5 <= min_set_c < max_set_c <= 35", r.Name)
		}
		if r.Floor != "" && (r.FloorMaxC < 15 || r.FloorMaxC > 35) {
			return fmt.Errorf("rooms: %s: floor_max_c must be 15 to 35", r.Name)
		}
	}
	if err := f.Economy.validate(); err != nil {
		return err
	}
	if f.MinC < 5 || f.MaxC <= f.MinC || f.MaxC > 35 || f.HorizonH < 2 || f.HorizonH > 36 {
		return errors.New("need 5 <= min_c < max_c <= 35 and horizon_h of 2 to 36")
	}
	if f.Peak.Factor <= 1 || f.Peak.WindowH <= 0 || f.PeakMaxH < 0 || f.WaitH < 1 || f.SteadyH < 1 {
		return errors.New("peak needs a factor above 1 and a window_h, and wait_h and steady_h must be 1 or more")
	}
	if f.LowerMaxK < 0 || f.ComfortCost < 0 || f.EconomyCost < 0 || f.StoreCost < 0 || f.KeepShare < 0 || f.KeepShare > 1 {
		return errors.New("costs and lower_max_k must not be negative, and keep_share must be 0 to 1")
	}
	for _, h := range f.Active {
		if h.From < 0 || h.To > 24 || h.From >= h.To || (h.Days != "" && h.Days != "weekday" && h.Days != "weekend") {
			return errors.New("active: need 0 <= from < to <= 24, and days of weekday or weekend")
		}
	}
	return nil
}

// Response is the house model's of a room: where its air is three hours on
// with the heater off and at full power, and the share of a degree that stays.
type Response struct {
	Now  float64 `json:"now"`
	Off  float64 `json:"off"`
	Full float64 `json:"full"`
	Keep float64 `json:"keep"`
	KW   float64 `json:"kw"`
	At   int64   `json:"at"`
}

// responseH is the model's horizon for a room.
const responseH = 3

func (r *Response) usable() bool {
	return r != nil && r.Full-r.Off >= .3 && .2 <= r.Keep && r.Keep <= 1.05 && math.Abs(r.Off-r.Now) < 4 && .1 < r.KW && r.KW < 5
}

// FloorIn is one room as read now.
type FloorIn struct {
	AirC     *float64 `json:"air,omitempty"`     // what the thermostat regulates on
	FloorC   *float64 `json:"floor,omitempty"`   // nil without a reading to trust
	Limited  bool     `json:"limited,omitempty"` // the thermostat holds its floor back
	OnFloor  bool     `json:"on_floor,omitempty"`
	Heating  bool     `json:"heating,omitempty"`
	DoorOpen bool     `json:"door,omitempty"` // or was just now
	// SetpointC is the owner's, zero or less for a room that is off.
	SetpointC *float64  `json:"set,omitempty"`
	Response  *Response `json:"response,omitempty"` // only when trusted and fresh
}

// FloorsIn is everything the floors' rules read.
type FloorsIn struct {
	Now            float64   `json:"now"`
	Slots          []Slot    `json:"-"`
	PumpPreheating bool      `json:"pump_preheating,omitempty"`
	Rooms          []FloorIn `json:"rooms"`
}

// FloorsState is what must outlive a restart.
type FloorsState struct {
	Saving bool         `json:"saving,omitempty"`
	Rooms  []FloorState `json:"rooms,omitempty"`
}

// FloorState is one room's.
type FloorState struct {
	Plan    *roomPlan    `json:"plan,omitempty"`
	Rest    [][2]float64 `json:"rest,omitempty"` // when, where the room drifts
	Lift    *int         `json:"lift,omitempty"` // the setpoint that warms the floor
	Full    bool         `json:"full,omitempty"` // the floor holds all it may
	History []airAt      `json:"history,omitempty"`
}

type airAt struct {
	At   int64 `json:"t"`
	Air  int   `json:"a"`
	Heat bool  `json:"h"`
}

type roomPlan struct {
	Slot    float64 `json:"slot"`
	Base    int     `json:"base"`
	Economy bool    `json:"economy"`
	Set     int     `json:"set"`
	Lower   *int    `json:"lower,omitempty"`
	Saving  float64 `json:"saving"`
}

// FloorOut is what one room's thermostat should be set to; nil leaves it to
// the owner's own setpoint.
type FloorOut struct {
	SetC    *float64 `json:"set_c"`
	Saving  float64  `json:"saving,omitempty"` // the plan's, over the horizon
	Reasons []string `json:"reasons,omitempty"`
}

func (f *Floors) active(t time.Time) bool {
	h := float64(t.Hour()) + float64(t.Minute())/60
	for _, a := range f.Active {
		if a.on(t) && a.From <= h && h < a.To {
			return true
		}
	}
	return len(f.Active) == 0
}

func (a Hours) on(t time.Time) bool {
	weekend := t.Weekday() == time.Saturday || t.Weekday() == time.Sunday
	return a.Days == "" || (a.Days == "weekend") == weekend
}

func (f *Floors) beforeActive(t time.Time) bool {
	h := float64(t.Hour()) + float64(t.Minute())/60
	for _, a := range f.Active {
		if a.on(t) && a.From-f.BeforeH <= h && h < a.From {
			return true
		}
	}
	return f.active(t)
}

// peaks marks the dearest PeakMaxH of every peak.
func (f *Floors) peaks(price []float64) []bool {
	n := len(price)
	out := make([]bool, n)
	for k, p := range price {
		low := p
		for _, q := range price[k:min(n, k+int(f.Peak.WindowH*4))] {
			low = min(low, q)
		}
		out[k] = p >= f.Peak.MinPrice && p >= f.Peak.Factor*low && p-low >= f.Peak.MinDiff
	}
	for k := 0; k < n; {
		if !out[k] {
			k++
			continue
		}
		j := k
		for j < n && out[j] {
			j++
		}
		idx := make([]int, 0, j-k)
		for i := k; i < j; i++ {
			idx = append(idx, i)
		}
		sort.SliceStable(idx, func(a, b int) bool { return price[idx[a]] > price[idx[b]] })
		for _, i := range idx[min(len(idx), f.PeakMaxH*4):] {
			out[i] = false
		}
		k = j
	}
	return out
}

// room is the planner's: a (°C an hour at full power), b (the share lost an
// hour), and where it drifts with the heater off, now and later.
type room struct{ a, b, kw, kwhPerK, rest, later float64 }

// model reads the response as a room. A warm slab can hold the room up now
// and that does not last: after the model's hours the day's middle holds.
func (st *FloorState) model(r *Response) room {
	keep := max(.3, min(.97, r.Keep))
	b := -math.Log(keep) / responseH
	a := (r.Full - r.Off) * b / (1 - keep)
	rest := (r.Off - float64(r.Now*keep)) / (1 - keep)
	rest = max(r.Now-15, min(r.Now+3, rest))
	if n := len(st.Rest); n == 0 || st.Rest[n-1][0] < float64(r.At) {
		st.Rest = append(st.Rest, [2]float64{float64(r.At), round(rest, 2)})
		for st.Rest[0][0] < float64(r.At)-86400 {
			st.Rest = st.Rest[1:]
		}
	}
	all := make([]float64, len(st.Rest))
	for i, v := range st.Rest {
		all[i] = v[1]
	}
	sort.Float64s(all)
	mid := all[len(all)/2]
	if len(all) >= 4 {
		rest = max(mid-2, min(mid+2, rest))
	}
	return room{a, b, r.KW, r.KW / a, rest, mid}
}

const slotH = .25

func (m room) step(t, set, rest float64) (next, u float64) {
	need := (set-t)/slotH + float64(m.b*(t-rest))
	u = max(0, min(1, need/m.a))
	return t + float64((float64(m.a*u)-float64(m.b*(t-rest)))*slotH), u
}

type planSlot struct {
	price float64
	peak  bool
}

// plan is the best setpoint for the slot now, and what the plan and the
// owner's setpoint cost over the horizon. Heat left over or missing at the
// end is valued at the last four hours' prices, so that lowering never looks
// free because the reheating falls outside.
func (f *Floors) plan(m room, t0, base, lo, hi, comfort float64, slots []planSlot) (set, saving, costBase float64) {
	const grid = .1
	kwh := m.kw * slotH
	tail := slots[max(0, len(slots)-16):]
	var mean, lowest = 0.0, math.Inf(1)
	for _, s := range tail {
		mean += s.price
		lowest = min(lowest, s.price)
	}
	mean /= float64(len(tail))
	end := func(t float64) float64 {
		if t < base {
			return (base - t) * m.kwhPerK * mean
		}
		return (base - t) * m.kwhPerK * lowest
	}
	sets := []float64{base}
	for x := int(lo * 2); x <= int(hi*2); x++ {
		if v := float64(x) * .5; v != base {
			sets = append(sets, v)
		}
	}
	sort.Float64s(sets)
	var avg float64
	for _, s := range slots {
		avg += s.price
	}
	avg /= float64(len(slots))
	allowed := make([][]float64, len(slots))
	for k, s := range slots {
		if s.peak {
			allowed[k] = sets
			continue
		}
		least := base
		if s.price >= f.DearFactor*avg {
			least = base - f.LowerMaxK
		}
		for i, v := range sets {
			if v >= least {
				allowed[k] = sets[i:]
				break
			}
		}
	}
	tmin, tmax := min(lo, t0)-1, max(hi, t0)+.5
	n := int(math.RoundToEven((tmax-tmin)/grid)) + 1
	at := func(v []float64, t float64) float64 {
		x := (t - tmin) / grid
		if x <= 0 {
			return v[0] + float64((v[1]-v[0])*x)
		}
		if x >= float64(n-1) {
			return v[n-1] + float64((v[n-1]-v[n-2])*(x-float64(n-1)))
		}
		i := int(x)
		return v[i] + float64((v[i+1]-v[i])*(x-float64(i)))
	}
	rest := func(k int) float64 {
		if k < responseH*4 {
			return m.rest
		}
		return m.later
	}
	value := make([][]float64, len(slots)+1)
	price := func(k int, t, set float64) float64 {
		next, u := m.step(t, set, rest(k))
		mid, s := (t+next)/2, slots[k]
		c := s.price * kwh * u
		if !s.peak {
			c += comfort * max(0, base-mid) * slotH
		}
		c += f.StoreCost * max(0, mid-base) * slotH
		return c + at(value[k+1], next)
	}
	value[len(slots)] = make([]float64, n)
	for i := range value[len(slots)] {
		value[len(slots)][i] = end(tmin + float64(float64(i)*grid))
	}
	for k := len(slots) - 1; k >= 0; k-- {
		value[k] = make([]float64, n)
		for i := range value[k] {
			t, best := tmin+float64(float64(i)*grid), math.Inf(1)
			for _, v := range allowed[k] {
				best = min(best, price(k, t, v))
			}
			value[k][i] = best
		}
	}
	follow := func(choose func(k int, t float64) float64) (first, cost float64) {
		t := t0
		for k, s := range slots {
			v := choose(k, t)
			if k == 0 {
				first = v
			}
			var u float64
			t, u = m.step(t, v, rest(k))
			cost += s.price * kwh * u
		}
		return first, cost + end(t)
	}
	set, cost := follow(func(k int, t float64) float64 {
		best, bestC := base, math.Inf(1)
		for _, v := range allowed[k] {
			if c := price(k, t, v) + 1e-6*math.Abs(v-base); c < bestC {
				best, bestC = v, c
			}
		}
		if price(k, t, base)-price(k, t, best) < f.SlotMin {
			return base
		}
		return best
	})
	_, costBase = follow(func(int, float64) float64 { return base })
	return set, costBase - cost, costBase
}

func tenths(c float64) int { return int(math.RoundToEven(c * 10)) }

// up is the next half degree, in tenths.
func up(t float64) int { return int(math.Ceil(t/5) * 5) }

// full is why more heat would not help the room, or empty.
func (f *Floors) full(c FloorRoom, in FloorIn, st *FloorState, air *int, now float64) string {
	if air == nil || in.FloorC == nil {
		return ""
	}
	floor := float64(tenths(*in.FloorC)) / 10
	if st.Full {
		st.Full = floor >= c.FloorMaxC-f.HysteresisK
	} else {
		st.Full = floor >= c.FloorMaxC
	}
	if st.Full {
		return "the floor holds all it may"
	}
	var seen []airAt
	for _, h := range st.History {
		if float64(h.At) >= now-float64(f.SteadyH)*3600 {
			seen = append(seen, h)
		}
	}
	if len(seen) < 2 || now-float64(seen[0].At) < (float64(f.SteadyH)-.5)*3600 {
		return ""
	}
	lo, hi, on := seen[0].Air, seen[0].Air, 0
	for _, h := range seen {
		lo, hi = min(lo, h.Air), max(hi, h.Air)
		if h.Heat {
			on++
		}
	}
	if float64(hi-lo)/10 <= f.SteadyK && float64(on)/float64(len(seen)) >= f.SteadyShare {
		return "the air is steady and the heater already runs"
	}
	return ""
}

// Decide is what every room's thermostat should be set to now. It changes
// st, and nothing else.
func (f *Floors) Decide(in FloorsIn, st *FloorsState, loc *time.Location) []FloorOut {
	out := make([]FloorOut, len(f.Rooms))
	if len(in.Rooms) != len(f.Rooms) {
		return out
	}
	if len(st.Rooms) != len(f.Rooms) {
		st.Rooms = make([]FloorState, len(f.Rooms))
	}
	now := in.Now
	local := time.Unix(int64(now), 0).In(loc)
	mean, known := DayMean(in.Slots, now, loc)
	economy := f.Economy.on(mean, known)
	lower, extraShare, comfortCost := 0.0, 0.0, f.ComfortCost
	if known && f.DearDay > f.CheapDay {
		extraShare = max(0, min(1, (f.DearDay-mean)/(f.DearDay-f.CheapDay)))
	}
	if economy {
		comfortCost = f.EconomyCost
		if f.Economy.LowerC > 0 {
			lower, extraShare = f.Economy.LowerC, 0
		}
	}

	// The slots from now, with the peaks judged from PeakMaxH back, so that
	// one under way is not made longer as its start passes.
	var slots []planSlot
	slotStart := math.NaN()
	for _, x := range in.Slots {
		if x.Start <= now && now < x.end() {
			slotStart = x.Start
			break
		}
	}
	if !math.IsNaN(slotStart) {
		var price []float64
		before := 0
		for _, x := range in.Slots {
			if x.Start < slotStart-float64(f.PeakMaxH)*3600 || x.Start >= now+float64(f.HorizonH)*3600 {
				continue
			}
			if x.Start < slotStart {
				before++
			}
			price = append(price, x.Price)
		}
		peak := f.peaks(price)
		for i := before; i < len(price) && len(slots) < f.HorizonH*4; i++ {
			slots = append(slots, planSlot{price[i], peak[i]})
		}
	}
	const minSlots = 8
	if len(slots) < minSlots {
		st.Saving = false
	}

	var saved float64
	for pass := 0; pass < 2; pass++ {
		if pass == 1 && len(slots) >= minSlots {
			perDay := saved * 24 / min(24, float64(len(slots))/4)
			if st.Saving {
				st.Saving = perDay >= f.SavePerDay*f.KeepShare
			} else {
				st.Saving = perDay >= f.SavePerDay
			}
		}
		for i, c := range f.Rooms {
			r, rs := in.Rooms[i], &st.Rooms[i]
			set, air, saving, reasons := f.room(c, r, rs, in, slots, slotStart, local, lower, extraShare, comfortCost, economy, st.Saving, pass == 0)
			if pass == 0 {
				saved += saving
				continue
			}
			out[i] = FloorOut{Saving: saving, Reasons: reasons}
			if set != nil && r.SetpointC != nil && *set != tenths(*r.SetpointC) {
				v := float64(*set) / 10
				out[i].SetC = &v
			}
			if air != nil {
				rs.History = append(rs.History, airAt{int64(now), *air, r.Heating})
				if n := f.SteadyH*60 + 30; len(rs.History) > n {
					rs.History = rs.History[len(rs.History)-n:]
				}
			}
		}
	}
	return out
}

func (f *Floors) room(c FloorRoom, r FloorIn, rs *FloorState, in FloorsIn, slots []planSlot, slotStart float64, local time.Time,
	lower, extraShare, comfortCost float64, economy, gate, first bool) (set, air *int, saving float64, reasons []string) {
	say := func(s string) { reasons = append(reasons, s) }
	off := 0
	if r.OnFloor {
		off = int(f.FloorOverAirK * 10)
	}
	if r.AirC != nil {
		v := tenths(*r.AirC) - off
		air = &v
	}
	if r.SetpointC == nil || tenths(*r.SetpointC) <= 0 {
		rs.Plan, rs.Lift = nil, nil
		return nil, air, 0, []string{"off"}
	}
	own := tenths(*r.SetpointC)
	minSet, maxSet := tenths(c.MinSetC), tenths(c.MaxSetC)
	base := own
	lo := max(minSet, int((f.MinC-lower)*10)+off)
	if base < lo {
		lo = max(minSet, base)
	}
	hi := min(maxSet, int(f.MaxC*10)+off)
	if lower > 0 {
		base = max(own-int(lower*10/5+.5)*5, min(lo, own))
	}
	active := f.active(local)
	if c.RestAirK != nil && !active {
		k := tenths(*c.RestAirK)
		lo = max(minSet, lo-k)
		base = max(lo, base-k)
	}
	target := base
	level := 0 // below or above the base: the plan lowers or stores
	switch {
	case !r.Response.usable():
		rs.Plan = nil
		say("the house model is not ready: the owner's setpoint")
	case len(slots) < 8:
		rs.Plan = nil
		say("too few prices are known")
	default:
		p := rs.Plan
		if p == nil || p.Slot != slotStart || p.Base != base || p.Economy != economy {
			t0 := float64(base-off) / 10
			if air != nil {
				t0 = float64(*air) / 10
			}
			b := float64(base-off) / 10
			v, save, costBase := f.plan(rs.model(r.Response), t0, b, float64(lo-off)/10, float64(max(hi, base)-off)/10, comfortCost, slots)
			now := tenths(v) + off
			p = &roomPlan{Slot: slotStart, Base: base, Economy: economy, Set: base}
			if save >= max(f.SaveMin, f.SaveShare*max(0, costBase)) {
				p.Set, p.Saving = now, save
			}
			if c.DearMinusK != nil && now < base {
				p.Lower = &now
			}
			rs.Plan = p
		}
		saving = p.Saving
		if gate {
			target = p.Set
		}
		if p.Lower != nil && target >= base {
			target = *p.Lower
		}
		if target > base && r.DoorOpen {
			target = base
			say("the door is open: no heat is stored")
		}
		if target > base && !r.OnFloor {
			if why := f.full(c, r, rs, air, in.Now); why != "" {
				target = base
				say(why + ": no more is stored")
			}
		}
		target = int(math.RoundToEven(float64(max(lo, min(max(hi, base), target)))/5) * 5)
		switch {
		case target > base:
			level = 1
			say("storing heat")
		case target < base:
			level = -1
			say("lowered in dear hours")
		}
	}
	if first {
		return nil, air, saving, nil
	}

	// The floor's own comfort.
	least := c.FloorMinC
	var want *float64
	if least != nil {
		v := *least
		want = &v
	}
	floorLeast := func(v float64) float64 {
		if least != nil {
			return max(*least, v)
		}
		return v
	}
	if c.ComfortC != nil {
		v := *c.ComfortC
		if lower > 0 {
			v = floorLeast(v - lower)
		}
		if c.CheapDayC != nil && extraShare > 0 {
			v = round(v+float64(extraShare*(*c.CheapDayC-v)), 1)
		}
		want = &v
	}
	resting := c.RestFloorK != nil && !active
	if want != nil && resting {
		*want = floorLeast(round(*want-*c.RestFloorK, 1))
		say("resting")
	}
	if want != nil && len(slots) > 0 {
		next := slots[:min(48, len(slots))]
		now, avg, pmin, pmax := next[0].price, 0.0, math.Inf(1), math.Inf(-1)
		for _, s := range next {
			avg += s.price
			pmin, pmax = min(pmin, s.price), max(pmax, s.price)
		}
		avg /= float64(len(next))
		peak := now >= f.FloorPeak.MinPrice && now >= f.FloorPeak.Factor*pmin && now-pmin >= f.FloorPeak.MinDiff
		dear := now >= f.DearFactor*avg
		cheap := now <= f.CheapFactor*avg && pmax >= f.CheapPeak*avg
		switch {
		case peak && c.PeakMinusK != nil:
			if economy {
				if least != nil {
					*want = *least
				}
			} else {
				*want = floorLeast(*want - *c.PeakMinusK)
			}
			say("the floor is let down through a peak")
		case dear && c.DearMinusK != nil:
			k := *c.DearMinusK
			if economy {
				k = c.EconomyDearMinusK
			}
			*want = floorLeast(*want - k)
			say("the floor is let down in dear hours")
		case cheap && c.StoreK != nil && !r.DoorOpen:
			if c.PumpFirst && in.PumpPreheating {
				say("the heat pump preheats: the floor does not")
			} else if c.RestFloorK == nil || f.beforeActive(local) {
				v := *want
				if resting {
					v += *c.RestFloorK
				}
				*want = min(c.FloorMaxC-f.HysteresisK, round(v+*c.StoreK, 1))
				say("heat is stored in the floor")
			}
		}
	}
	if level < 0 && (c.DearMinusK == nil || (len(slots) > 0 && slots[0].peak)) {
		want = least
	}
	switch {
	case want == nil || r.FloorC == nil || r.Limited:
		rs.Lift = nil
	case least != nil && *want > *least && f.waits(float64(tenths(*r.FloorC)), *least, slots):
		rs.Lift = nil
		if float64(tenths(*r.FloorC)) < *want*10 {
			say("the floor waits for a cheaper hour")
		}
	case r.OnFloor:
		rs.Lift = nil
		if float64(target) < *want*10 {
			target = max(lo, min(hi, up(*want*10)))
			say("the floor is under its comfort")
		}
	default:
		floor := float64(tenths(*r.FloorC))
		if rs.Lift == nil && floor < *want*10 && !r.DoorOpen {
			t := base
			if r.AirC != nil && tenths(*r.AirC) != 0 {
				t = tenths(*r.AirC)
			}
			v := max(lo, min(hi, up(float64(t)+f.LiftK*10)))
			rs.Lift = &v
		} else if rs.Lift != nil && floor >= (*want+f.HysteresisK)*10 {
			rs.Lift = nil
		}
		if rs.Lift != nil {
			target = max(target, *rs.Lift)
			say("the floor is under its comfort")
		}
	}
	return &target, air, saving, reasons
}

func (f *Floors) waits(floor, least float64, slots []planSlot) bool {
	if len(slots) < 2 || floor < (least+f.WaitMarginK)*10 {
		return false
	}
	low := math.Inf(1)
	for _, s := range slots[1:min(len(slots), f.WaitH*4+1)] {
		low = min(low, s.price)
	}
	return low <= f.WaitFactor*slots[0].price
}
