package heattwin

import (
	"fmt"
	"math"
)

// carried is the heat the water takes to the house, kW, reckoned from its
// temperature alone. The constants are one house's. The factors are
// standardised and every zone learns its own weights, so the scale does not
// matter; the temperature where heat starts does, a little.
func carried(flowC float64) float64 { return max(0, flowC-20.5) * .256 }

const (
	skill      = .8
	driftSkill = .9
)

// part is one thing guessed, by the twin and the challenger.
type part struct {
	id, name string
	kind     Kind
	sensor   string
	power    string // the room's own heater, "<driver>/<metric>"
	h        int
	l        [2]learner // twin, challenger

	// The guess from now.
	now     float64
	nowOK   bool
	guess   [2][2]*float64 // [twin, challenger][as now, off or blocked]
	samples int
	resp    *Response
	sigs    *signals
}

// Response is what a planner needs of a room: where it ends at the horizon
// with the floor off and at full power throughout, and how much of one degree
// now is still there then.
type Response struct {
	Now  float64 `json:"now"`
	Off  float64 `json:"off"`
	Full float64 `json:"full"`
	Keep float64 `json:"keep"`
	KW   float64 `json:"kw"`
}

// Physics reads the response, made for horizonH hours, as a room that loses
// heat at one rate: its inertia in hours, the heat one kelvin holds, and the
// temperature it drifts to with its heater off. ok is false for a response no
// such room would give.
func (r Response) Physics(horizonH float64) (tauH, kwhPerK, restC float64, ok bool) {
	for _, v := range []float64{r.Now, r.Off, r.Full, r.Keep, r.KW, horizonH} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, 0, 0, false
		}
	}
	if horizonH <= 0 || r.KW <= 0 || r.Full-r.Off < .3 || r.Keep < .2 || r.Keep > 1.05 || math.Abs(r.Off-r.Now) > 4 {
		return 0, 0, 0, false
	}
	keep := min(.97, r.Keep) // a room that never cooled would store for free
	tauH = -horizonH / math.Log(keep)
	return tauH, r.KW * tauH * (1 - keep) / (r.Full - r.Off), (r.Off - r.Now*keep) / (1 - keep), true
}

// steering is the variant a planner outside follows: the challenger.
const (
	steering     = 1
	steeringName = "challenger"
)

// response is the steering variant's, for a room with an electric floor.
func (c *common) response(p *part, n int, kw float64, look Outlook, rooms int) *Response {
	st := steer{useOut: true, outC: c.out[n-1]}
	if o, ok := look[p.h]; ok {
		st.outC = o
	}
	ask := func(x []float64) (float64, bool) { return p.l[steering].guess(x) }
	off := c.factors(p.sigs, n, p.h, st)
	st.heat = [3]float64{kw, kw, kw}
	full := c.factors(p.sigs, n, p.h, st)
	// The room and its floor a degree warmer, nothing else.
	warm := append([]float64(nil), off...)
	warm[fLevel]++
	for _, j := range []int{fInside, fOutNow, fOut36h, fOutAhead} {
		warm[j]--
	}
	warm[fBath] -= 1 - 1/float64(rooms)
	a, ok1 := ask(off)
	b, ok2 := ask(full)
	w, ok3 := ask(warm)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	now := p.sigs.t[n-1]
	return &Response{Now: now, Off: now + a, Full: now + b, Keep: 1 + w - a, KW: kw}
}

// Model is the house.
type Model struct {
	spec  Spec
	parts []*part
	k0    int64
}

func newModel(spec Spec) *Model {
	m := &Model{spec: spec}
	add := func(id, name, sensor string, k Kind, h int) {
		p := &part{id: id, name: name, kind: k, sensor: sensor, h: h}
		for v, brake := range []float64{8, 400} {
			p.l[v] = learner{h: h, start: startWeights(k), brake: brake}
		}
		m.parts = append(m.parts, p)
	}
	if key := spec.signal("flow"); key != "" {
		add("flow8", "Supply water", key, KindFlow, 32)
		add("flow12", "Supply water", key, KindFlow, 48)
	}
	if key := spec.signal("hw"); key != "" {
		add("hw3", "Hot water", key, KindHot, 12)
	}
	if key := spec.signal("el"); key != "" {
		add("power3", "Power", key, KindPower, 12)
		add("power8", "Power", key, KindPower, 32)
		add("power12", "Power", key, KindPower, 48)
	}
	for _, z := range spec.Loops {
		sensor, _ := spec.loopKeys(z)
		add(fmt.Sprintf("l%d", z.Zone), z.Name, sensor, KindLoop, 48)
	}
	for _, f := range spec.heated() {
		add("r:"+f.id, f.name+", air", f.room, KindAir, 12)
		m.parts[len(m.parts)-1].power = f.power
		if f.floor != "" {
			add("f:"+f.id, f.name+", floor", f.floor, KindFloor, 12)
		}
	}
	return m
}

func (m *Model) part(id string) *part {
	for _, p := range m.parts {
		if p.id == id {
			return p
		}
	}
	return nil
}

func sumOf(n int, as ...[]float64) []float64 {
	out := make([]float64, n)
	for _, a := range as {
		for i := range out {
			out[i] += a[i]
		}
	}
	return out
}

func meanOf(n int, as ...[]float64) []float64 {
	out := sumOf(n, as...)
	for i := range out {
		if len(as) > 0 {
			out[i] /= float64(len(as))
		}
	}
	return out
}

// Outlook is the weather forecast's mean over the next h slots, as the house's
// own outdoor sensor would show it.
type Outlook map[int]float64

// update learns everything the rows have settled and guesses from their end.
func (m *Model) update(rows []Row, look Outlook) {
	d := series(rows)
	if d.n < 100 {
		return
	}
	d.markFires(m.spec)
	m.k0 = d.k0
	n := d.n
	flow := d.get("flow")
	heat := make([]float64, n) // the heat the water carries to the house, kW
	for i, v := range flow {
		heat[i] = carried(v)
	}
	var rooms, powers, loops, open [][]float64
	own := m.spec.heated()
	for _, f := range own {
		rooms = append(rooms, d.get("r:"+f.id))
		powers = append(powers, d.get("p:"+f.id))
	}
	for _, z := range m.spec.Loops {
		loops = append(loops, d.get(fmt.Sprintf("l%d", z.Zone)))
		open = append(open, d.get(fmt.Sprintf("o%d", z.Zone)))
	}
	out := d.get("out")
	c := &common{d: d, out: out, out36: memory(out, 36), sun: memory(d.get("sun"), 2), house: memory(d.get("house"), 2),
		bath: meanOf(n, rooms...), block: d.get("block"), pre: d.get("pre"), hw: d.get("hw"), pow: d.get("el"),
		ahead: map[int][]float64{12: d.rawOf("wx3"), 32: d.rawOf("wx8"), 48: d.rawOf("wx12")}}
	allPower, loopMean, openMean := sumOf(n, powers...), meanOf(n, loops...), meanOf(n, open...)
	last := n // the slot a guess from now would start at

	guess := func(p *part, v, scenario int, st steer) {
		o, ok := look[p.h]
		st.outC, st.useOut = o, true
		if !ok {
			st.outC = out[n-1]
		}
		p.now, p.nowOK = p.sigs.t[n-1], true
		if y, ok := p.l[v].guess(c.factors(p.sigs, last, p.h, st)); ok {
			y += p.now
			p.guess[v][scenario] = &y
		} else {
			p.guess[v][scenario] = nil
		}
	}
	blocked := func(h int) [2]float64 { // blocked the first three hours
		return [2]float64{min(1, 12/float64(h/2)), max(0, float64(12-h/2)) / float64(h/2)}
	}

	// The heat source first: the water it is guessed to send is the rooms' heat.
	{
		vh, el := d.get("vh"), d.get("el")
		pw := memory(el, 3)
		for _, p := range m.parts {
			s := &signals{heat: vh, inside: loopMean, pair: flow, next: allPower, loop: openMean}
			var raw []float64
			switch p.kind {
			case KindFlow:
				s.t, s.pair, raw = flow, c.hw, d.rawOf("flow")
			case KindHot:
				s.t, raw = c.hw, d.rawOf("hw")
			case KindPower:
				s.t, raw = pw, d.rawOf("el")
			default:
				continue
			}
			p.sigs = s
			c.prepare(s)
			var all []sample
			for i := 101; i+p.h <= n; i++ {
				if (d.k0+int64(i))%2 != 0 || anyNaN(raw, i-12, i+p.h) || d.flagged("fire", i-12, i+p.h) {
					continue
				}
				var y, base float64
				switch p.kind {
				case KindFlow:
					y = mean(flow, i, i+p.h)
					base = mean(flow, i-2, i)
				case KindHot:
					y = mean(c.hw, i+p.h-2, i+p.h)
					base = mean(c.hw, i-2, i)
				case KindPower:
					y = mean(el, i, i+p.h)
					base = mean(el, i-12, i)
				}
				ref := s.t[i-1]
				if p.kind == KindPower {
					ref = base
				}
				all = append(all, sample{i, c.factors(s, i, p.h, c.was(i, p.h)), y - ref, y - base, mean(c.block, i, i+12) > .05})
			}
			p.run(all, 96*3, n)
			for v := range p.l {
				guess(p, v, 0, steer{})
				guess(p, v, 1, steer{block: blocked(p.h)})
				if p.kind == KindPower {
					for k, g := range p.guess[v] {
						if g != nil {
							y := max(0, *g-p.now+mean(el, n-12, n))
							p.guess[v][k] = &y
						}
					}
				}
			}
			if p.kind == KindPower {
				p.now = mean(el, n-12, n)
			}
		}
	}

	for j, z := range m.spec.Loops {
		p := m.part(fmt.Sprintf("l%d", z.Zone))
		t, raw := loops[j], d.rawOf(p.id)
		other, othersOpen := make([][]float64, 0), make([][]float64, 0)
		for q := range loops {
			if q != j {
				other, othersOpen = append(other, loops[q]), append(othersOpen, open[q])
			}
		}
		// Rooms on the same water are not measured against each other unless
		// their loops differ.
		om, oo := meanOf(n, other...), meanOf(n, othersOpen...)
		dif, side := make([]float64, n), make([]float64, n)
		for i := range dif {
			if x := open[j][i] - oo[i]; len(other) > 0 && math.Abs(x) > .2 {
				dif[i] = x
				side[i] = math.Abs(x) * (om[i] - t[i])
			}
		}
		s := &signals{t: t, heat: heat, pair: flow, inside: t, next: allPower, nextAhead: true, loop: dif, loopDiff: side}
		p.sigs = s
		c.prepare(s)
		var idx []int
		for i := 200; i+p.h < n; i++ {
			if (d.k0+int64(i))%2 != 0 || anyNaN(raw, i-1, i) || anyNaN(raw, i-13, i-12) || anyNaN(raw, i-49, i-48) || anyNaN(raw, i+p.h-1, i+p.h) || d.flagged("fire", i, i+p.h) {
				continue
			}
			miss := 0
			for q := i - 96; q < i+p.h; q++ {
				if math.IsNaN(raw[q]) {
					miss++
				}
			}
			if float64(miss) < .1*float64(96+p.h) {
				idx = append(idx, i)
			}
		}
		fp := m.part("flow12")
		for v := range p.l {
			var all []sample
			for _, i := range idx {
				st := c.was(i, p.h)
				q := mean(heat, i-96, i)
				if fp != nil {
					for _, k := range []int{i, i - 1, i + 1} {
						if y, ok := fp.l[v].pred[k]; ok {
							q = carried(y + flow[k-1])
							break
						}
					}
				}
				st.heat = [3]float64{q, q, q}
				y := t[i+p.h-1] - t[i-1]
				all = append(all, sample{i, c.factors(s, i, p.h, st), y, y, mean(c.block, i, i+12) > .05})
			}
			p.runOne(v, all, 96*4, n)
			for k := 0; k < 2; k++ {
				var st steer
				q := mean(heat, n-96, n)
				if fp != nil && fp.guess[v][k] != nil {
					q = carried(*fp.guess[v][k])
				}
				st.heat = [3]float64{q, q, q}
				if k == 1 {
					st.block = blocked(p.h)
				}
				guess(p, v, k, st)
			}
		}
	}

	// The house around these rooms: the first loop, or without one their mean.
	hall := c.bath
	if len(loops) > 0 {
		hall = loops[0]
	}
	for j, f := range own {
		air, power := rooms[j], powers[j]
		ra, rp := d.rawOf("r:"+f.id), d.rawOf("p:"+f.id)
		floor, rf := air, ra // a room without a floor sensor is its own pair
		if f.floor != "" {
			floor, rf = d.get("f:"+f.id), d.rawOf("f:"+f.id)
		}
		var idx []int
		for i := 201; i+12 < n; i++ {
			if (d.k0+int64(i))%2 != 0 || anyNaN(ra, i-5, i+12) || anyNaN(rf, i-5, i+12) || anyNaN(rp, i-5, i+12) ||
				d.flagged(f.id, i-4, i+12) || d.flagged("fire", i-4, i+12) {
				continue
			}
			idx = append(idx, i)
		}
		for _, p := range []*part{m.part("r:" + f.id), m.part("f:" + f.id)} {
			if p == nil {
				continue
			}
			t, pair := air, floor
			if p.kind == KindFloor {
				t, pair = floor, air
			}
			s := &signals{t: t, heat: power, pair: pair, inside: hall, next: heat, nextAhead: true, loop: openMean}
			p.sigs = s
			c.prepare(s)
			var all []sample
			for _, i := range idx {
				st := c.was(i, p.h)
				st.heat = thirds(power, i, p.h)
				y := t[i+p.h-1] - t[i-1]
				all = append(all, sample{i, c.factors(s, i, p.h, st), y, y, mean(power, i, i+p.h) < .03})
			}
			p.run(all, 96*3, n)
			for v := range p.l {
				q := mean(power, n-96, n)
				guess(p, v, 0, steer{heat: [3]float64{q, q, q}})
				guess(p, v, 1, steer{})
			}
			if p.kind == KindAir && f.kw > 0 {
				p.resp = c.response(p, n, f.kw, look, len(rooms))
			}
		}
	}
	for _, p := range m.parts {
		p.sigs = nil
	}
}

func (p *part) run(all []sample, warm, n int) {
	for v := range p.l {
		p.runOne(v, all, warm, n)
	}
}

func (p *part) runOne(v int, all []sample, warm, n int) {
	p.samples = len(all)
	l := &p.l[v]
	if len(all) == 0 {
		return
	}
	if l.from == 0 {
		l.from = all[0].i + warm
		l.seen = max(0, n-replayCap)
	}
	l.advance(all)
	if len(l.hist) > 2000 {
		l.hist = l.hist[len(l.hist)-1000:]
	}
	if len(l.scores) > 2000 {
		l.scores = l.scores[len(l.scores)-1000:]
	}
	// A guess from now may use all that has settled since the last fit.
	if l.cur != nil && len(all) >= minTrain {
		l.live = l.fit(all, n)
	}
}

// status is whether one variant has earned trust, in the same way for all.
func (p *part) status(v int) string {
	l := &p.l[v]
	share, _, n := l.share(false)
	if p.samples < weekEvals || n < minEvals {
		return "learning"
	}
	limit, miss := skill, .10
	if l.trust {
		limit, miss = driftSkill, .15
	}
	ok := share <= limit
	switch p.kind {
	case KindFlow, KindHot:
		if bs, _, bn := l.share(true); bn >= 48 {
			ok = ok && bs <= limit
		}
	case KindLoop:
		ok = ok && l.warmMiss(.5) <= miss
	case KindAir, KindFloor: // a small bathroom swings more than a house
		ok = ok && l.warmMiss(.75) <= miss
	}
	if ok {
		l.trust = true
		return "trusted"
	}
	if l.trust {
		return "drifting"
	}
	return "unproven"
}
