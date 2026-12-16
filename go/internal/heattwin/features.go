// Package heattwin is one model for everything in the house that holds heat:
// rooms, floors and the heat pump.
//
// All of them get the same 41 factors and learn in the same way. Each finds
// its own weights from its own history, zero where a factor does not matter.
// A start weight is only a push while there is little to learn from.
//
// Two run side by side: the twin, and a challenger that holds back the factors
// that have misled it. Neither plans or commands anything.
package heattwin

import (
	"math"
	"time"
)

// The factors, in order.
const (
	fLevel = iota
	fAhead1
	fAhead2
	fAhead3
	fHeat30m
	fHeat1h
	fHeat2h
	fHeat3h
	fHeat12h
	fHeat24h
	fHeatMemory
	fTrend1h
	fTrend3h
	fTrend12h
	fMean6h
	fMean24h
	fMean48h
	fPair
	fInside
	fBath
	fOutNow
	fOut36h
	fOutAhead
	fSun
	fHousehold
	fSin
	fCos
	fSin2
	fCos2
	fNextAhead
	fNextBack
	fLoopNow
	fLoopBack
	fLoopDiff
	fBlock1
	fBlock2
	fBlockBack
	fPre
	fPreBack
	fHotWater
	fPower
	nFeat
)

const slotS = 900

// Row is one quarter of the house: means over it, by signal. Weather is what
// the forecast said when the quarter began.
type Row struct {
	K int64              `json:"k"` // unix seconds / 900
	V map[string]float64 `json:"v"`
	// Flag names floors with a shower or an open door in the quarter. "fire"
	// is the stove, and spoils every room; markFires finds it.
	Flag []string `json:"flag,omitempty"`
}

// data is the history as even series.
type data struct {
	k0   int64
	n    int
	raw  map[string][]float64 // NaN where nothing was read
	held map[string][]float64 // last reading kept
	flag map[string][]bool
}

func series(rows []Row) *data {
	d := &data{raw: map[string][]float64{}, held: map[string][]float64{}, flag: map[string][]bool{}}
	if len(rows) == 0 {
		return d
	}
	d.k0 = rows[0].K
	d.n = int(rows[len(rows)-1].K-d.k0) + 1
	for _, r := range rows {
		i := int(r.K - d.k0)
		if i < 0 {
			continue
		}
		for name, v := range r.V {
			a := d.raw[name]
			if a == nil {
				a = make([]float64, d.n)
				for j := range a {
					a[j] = math.NaN()
				}
				d.raw[name] = a
			}
			a[i] = v
		}
		for _, name := range r.Flag {
			if d.flag[name] == nil {
				d.flag[name] = make([]bool, d.n)
			}
			d.flag[name][i] = true
		}
	}
	for name, a := range d.raw {
		h := make([]float64, d.n)
		last := math.NaN()
		for _, v := range a {
			if !math.IsNaN(v) {
				last = v
				break
			}
		}
		for i, v := range a {
			if !math.IsNaN(v) {
				last = v
			}
			h[i] = last
		}
		d.held[name] = h
	}
	return d
}

// get is a held series, zero when the house has no such signal.
func (d *data) get(name string) []float64 {
	if a := d.held[name]; a != nil {
		return a
	}
	return make([]float64, d.n)
}

func (d *data) rawOf(name string) []float64 {
	if a := d.raw[name]; a != nil {
		return a
	}
	a := make([]float64, d.n)
	for i := range a {
		a[i] = math.NaN()
	}
	return a
}

func (d *data) flagged(name string, from, to int) bool {
	a := d.flag[name]
	for i := max(0, from); i < to && i < len(a); i++ {
		if a[i] {
			return true
		}
	}
	return false
}

// mean over [from, to), as much of it as there is.
func mean(a []float64, from, to int) float64 {
	from, to = max(0, from), min(to, len(a))
	if to <= from {
		return 0
	}
	var s float64
	for _, v := range a[from:to] {
		s += v
	}
	return s / float64(to-from)
}

func memory(a []float64, tauH float64) []float64 {
	out := make([]float64, len(a))
	if len(a) == 0 {
		return out
	}
	c := 1 - math.Exp(-.25/tauH)
	e := a[0]
	for i, v := range a {
		e += c * (v - e)
		out[i] = e
	}
	return out
}

// sameHours is the mean of the same hours the last three days.
func sameHours(a []float64, i, h int) float64 {
	var s, n float64
	for d := 1; d <= 3; d++ {
		if j := i - 96*d; j >= 0 {
			s += mean(a, j, j+h)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return s / n
}

func anyNaN(a []float64, from, to int) bool {
	for i := from; i < to; i++ {
		if i < 0 || i >= len(a) || math.IsNaN(a[i]) {
			return true
		}
	}
	return false
}

// kind is what a zone is, which only decides its start weights and how far
// ahead it looks.
// Kind is what a part of the house is.
type Kind string

const (
	KindAir   Kind = "air"
	KindFloor Kind = "floor"
	KindLoop  Kind = "water_floor"
	KindFlow  Kind = "supply"
	KindHot   Kind = "hot_water"
	KindPower Kind = "power"
)

// startWeights is the push, in standard deviations.
func startWeights(k Kind) map[int]float64 {
	switch k {
	case KindAir, KindFloor:
		return map[int]float64{fAhead1: .3, fAhead2: .3, fAhead3: .25, fHeat24h: -.1, fMean48h: .2, fInside: .1, fOut36h: .03}
	case KindLoop:
		return map[int]float64{fAhead1: .1, fAhead2: .08, fAhead3: .05, fHeat12h: .12, fHeatMemory: .2, fPair: .2, fOut36h: .2, fOutAhead: .2}
	case KindFlow:
		return map[int]float64{fMean48h: .5, fOutAhead: -.3, fOut36h: .1}
	}
	return map[int]float64{fMean48h: .6}
}

// steer is what is meant to happen ahead: the zone's own heat in thirds of
// the horizon, and blocking and preheating of the pump in halves.
type steer struct {
	heat   [3]float64
	block  [2]float64
	pre    float64
	outC   float64 // forecast mean
	outOK  bool
	useOut bool // take outC rather than the stored forecast
}

// signals are the series one zone's factors are made of.
type signals struct {
	t, heat, pair, inside, next []float64
	nextAhead                   bool // expect the last day's heat next door
	loop, loopDiff              []float64

	m6, m48, q36 []float64
}

// common are the series every zone shares.
type common struct {
	d                                                 *data
	out, out36, sun, house, bath, block, pre, hw, pow []float64
	ahead                                             map[int][]float64
}

func (c *common) prepare(s *signals) {
	s.m6, s.m48, s.q36 = memory(s.t, 6), memory(s.t, 48), memory(s.heat, 36)
}

// factors at slot i, looking h slots ahead. Only st looks past i.
func (c *common) factors(s *signals, i, h int, st steer) []float64 {
	x := make([]float64, nFeat)
	t0 := s.t[i-1]
	back := func(a []float64, n int) float64 { return mean(a, i-n, i) }
	x[fLevel] = t0
	x[fAhead1], x[fAhead2], x[fAhead3] = st.heat[0], st.heat[1], st.heat[2]
	x[fHeat30m] = mean(s.heat, i-2, i)
	x[fHeat1h] = mean(s.heat, i-4, i-2)
	x[fHeat2h] = mean(s.heat, i-8, i-4)
	x[fHeat3h] = mean(s.heat, i-12, i-8)
	x[fHeat12h] = mean(s.heat, i-48, i-12)
	x[fHeat24h] = mean(s.heat, i-96, i-48)
	x[fHeatMemory] = s.q36[i-1]
	x[fTrend1h] = t0 - s.t[i-5]
	x[fTrend3h] = t0 - s.t[i-13]
	x[fTrend12h] = t0 - s.t[max(0, i-49)]
	x[fMean6h] = s.m6[i-1] - t0
	x[fMean24h] = back(s.t, 96) - t0
	x[fMean48h] = s.m48[i-1] - t0
	x[fPair] = s.pair[i-1] - t0
	x[fInside] = s.inside[i-1] - t0
	x[fBath] = c.bath[i-1] - t0
	x[fOutNow] = c.out[i-1] - t0
	x[fOut36h] = c.out36[i-1] - t0
	if st.useOut {
		x[fOutAhead] = st.outC - t0
	} else if a := c.ahead[h]; a != nil && i < len(a) && !math.IsNaN(a[i]) {
		x[fOutAhead] = a[i] - t0
	} else {
		x[fOutAhead] = c.out[i-1] - t0
	}
	x[fSun] = sameHours(c.sun, i, h)
	x[fHousehold] = sameHours(c.house, i, h)
	lt := time.Unix((c.d.k0+int64(i))*slotS, 0).Local()
	a := (float64(lt.Hour()) + float64(lt.Minute())/60) / 24 * 2 * math.Pi
	x[fSin], x[fCos], x[fSin2], x[fCos2] = math.Sin(a), math.Cos(a), math.Sin(2*a), math.Cos(2*a)
	if s.nextAhead {
		x[fNextAhead] = back(s.next, 96)
	}
	x[fNextBack] = back(s.next, 12)
	x[fLoopNow] = s.loop[i-1]
	x[fLoopBack] = back(s.loop, 24)
	if s.loopDiff != nil {
		x[fLoopDiff] = s.loopDiff[i-1]
	}
	x[fBlock1], x[fBlock2] = st.block[0], st.block[1]
	x[fBlockBack] = back(c.block, 12)
	x[fPre] = st.pre
	x[fPreBack] = back(c.pre, 12)
	x[fHotWater] = c.hw[i-1]
	x[fPower] = back(c.pow, 12)
	return x
}

// was is the steering that did happen from i.
func (c *common) was(i, h int) steer {
	return steer{
		block: [2]float64{mean(c.block, i, i+h/2), mean(c.block, i+h/2, i+h)},
		pre:   mean(c.pre, i, i+h),
	}
}

func thirds(a []float64, i, h int) [3]float64 {
	return [3]float64{mean(a, i, i+h/3), mean(a, i+h/3, i+2*h/3), mean(a, i+2*h/3, i+h)}
}
