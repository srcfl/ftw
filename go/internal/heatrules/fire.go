package heatrules

import "math"

// A fire in a stove is heat the heating system did not make: one room rises
// fast and the next does not follow. When the heating starts again after a
// stop both rise alike, and that is no fire.

func anyNaN(xs ...float64) bool {
	for _, x := range xs {
		if math.IsNaN(x) {
			return true
		}
	}
	return false
}

// burning marks the quarters a fire warmed the house, in the room with the
// stove, one beside it, and one more that may be nil.
func (f *FireRule) burning(stove, beside, third []float64) []bool {
	n := len(stove)
	out := make([]bool, n)
	for i := 4; i < n; {
		a, b, c, d := stove[i-4], stove[i], beside[i-4], beside[i]
		if anyNaN(a, b, c, d) || b-a < f.RiseK || d-c > f.BesideShare*(b-a) {
			i++
			continue
		}
		start, top := i-4, i
		for top+1 < n && !math.IsNaN(stove[top+1]) && stove[top+1] >= stove[top]-.05 && top-i < 24 {
			top++
		}
		end := min(n, top+int(f.MaxAfterH*4))
		j := top + int(f.MinAfterH*4)
		for ; j < end; j++ {
			flat := stove[j-8]-stove[j] < .2
			if third != nil && !anyNaN(third[j], third[j-8]) {
				flat = flat && third[j-8]-third[j] < .2
			}
			if flat {
				break
			}
		}
		for q := start; q < min(j, n); q++ {
			out[q] = true
		}
		i = max(j, i+1)
	}
	return out
}

// remember adds the rooms' readings to their last day of quarters.
func (r *run) remember() {
	if r.Fire == nil {
		r.st.History = nil
		return
	}
	k := int64(r.in.Now) / 900
	if len(r.st.History) != len(r.Rooms) {
		r.st.History = make([]map[int64]*Mean, len(r.Rooms))
	}
	for i, room := range r.in.Rooms {
		h := r.st.History[i]
		if h == nil {
			h = map[int64]*Mean{}
			r.st.History[i] = h
		}
		for q := range h {
			if q < k-95 {
				delete(h, q)
			}
		}
		if room.TempC == nil || !room.Fresh {
			continue
		}
		if h[k] == nil {
			h[k] = &Mean{}
		}
		h[k].Sum += *room.TempC
		h[k].N++
	}
}

func (r *run) quarters(room int, k1 int64) []float64 {
	out := make([]float64, 96)
	for i := range out {
		out[i] = math.NaN()
		if m := r.st.History[room][k1-95+int64(i)]; m != nil && m.N > 0 {
			out[i] = m.Sum / float64(m.N)
		}
	}
	return out
}

// margin is how far above its level before the fire the room must be for the
// heat pump to stay paused. It starts wide, shrinks with each fire that left
// the room warm enough, and grows with each that did not.
func (f *FireRule) margin(fires []Fire) float64 {
	low := 0
	for _, x := range fires {
		if x.TooLow {
			low++
		}
	}
	return min(3, max(f.MarginMinK, f.MarginK-f.MarginStepK*float64(len(fires)-low))+f.MarginLowK*float64(low))
}

// fire follows a fire and says whether the heat pump may stay paused on its
// heat. It learns from each fire when it is over.
func (r *run) fire(cur int, lowest float64, all bool) bool {
	f, st, now := r.Fire, r.st, r.in.Now
	if f == nil {
		return false
	}
	last := int64(-1)
	for q := range r.st.History[f.Room] {
		last = max(last, q)
	}
	if last < 0 {
		return false
	}
	stove := r.quarters(f.Room, last)
	temp := stove[95]
	var third []float64
	if f.Third != nil {
		third = r.quarters(*f.Third, last)
	}
	m := f.burning(stove, r.quarters(f.Beside, last), third)
	if !m[95] {
		if st.Fire != nil {
			st.Fires = append(st.Fires, *st.Fire)
			st.Fire, st.FirePaused = nil, nil
		}
		return false
	}
	i := 95
	for i > 0 && m[i-1] {
		i--
	}
	top := math.Inf(-1)
	for _, v := range stove[i:] {
		if !math.IsNaN(v) {
			top = max(top, v)
		}
	}
	start := (last - 95 + int64(i)) * 900
	if e := st.Fire; e == nil || max(e.Start-start, start-e.Start) > 3600 {
		st.Fire = &Fire{Start: start, NormC: round(stove[i], 2), TopC: round(top, 2)}
	}
	e := st.Fire
	e.TopC = round(max(e.TopC, top), 2)
	if temp < e.TopC-.5 {
		v := temp
		if e.LowC != nil {
			v = min(v, *e.LowC)
		}
		v = round(v, 2)
		e.LowC = &v
	}
	if temp < e.NormC-f.TooLowK {
		e.TooLow = true
	}
	margin := f.margin(st.Fires)
	var kept []int64
	for _, t := range st.FirePauses {
		if float64(t) > now-86400 {
			kept = append(kept, t)
		}
	}
	st.FirePauses = kept
	rest := now < st.FireRest
	if st.FirePaused != nil && now-float64(*st.FirePaused) >= f.MaxMinutes*60 {
		st.FireRest = now + f.RestMinutes*60
		st.FirePaused = nil
		rest = true
	}
	ahead := r.dayAhead()
	mean := 0.0
	if len(ahead) > 0 {
		mean = sum(ahead, cost) / sum(ahead, secs)
	}
	hw, hwMin := 99.0, math.Inf(-1)
	if r.in.HotWaterC != nil {
		hw = *r.in.HotWaterC
	}
	if r.HotWater != nil {
		hwMin = r.HotWater.MinC
	}
	why := ""
	switch {
	case temp-e.NormC < margin:
		why = "near its ordinary level"
	case cur < 0 || mean == 0 || r.in.Slots[cur].Price == 0 || r.in.Slots[cur].Price < f.PriceFactor*mean:
		why = "the price is not above the mean"
	case !all || lowest < r.minC():
		why = "a room is too cold or has no fresh reading"
	case hw < hwMin:
		why = "the hot water is too cold"
	case r.tooCold() != "":
		why = r.tooCold()
	case rest:
		why = "resting after a pause"
	case float64(len(kept)*r.EveryMinutes) >= f.MaxMinutesPerDay:
		why = "the day's limit is reached"
	}
	if why != "" {
		st.FirePaused = nil
		r.say("fire, no pause: " + why)
		return false
	}
	if st.FirePaused == nil {
		t := int64(now)
		st.FirePaused = &t
	}
	if f.Act {
		st.FirePauses = append(st.FirePauses, int64(now))
		r.say("paused on a fire")
	} else {
		r.say("fire: would pause")
	}
	return true
}
