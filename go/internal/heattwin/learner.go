package heattwin

import (
	"math"
	"sort"
)

const (
	refit     = 24      // slots between fits: six hours
	minTrain  = 96      // samples before the first fit
	histSlots = 96 * 10 // how far back the mix of the three weightings looks
	replayCap = 96 * 60 // slots replayed at start
	weekEvals = 7 * 48
	minEvals  = 2 * 48
	nExperts  = 4
)

// sample is one half hour: what was known, what then happened, and how far
// "nothing changes" was from it.
type sample struct {
	i     int
	x     []float64
	y, p  float64
	block bool
}

// fit is one set of weights: a nudge from start weights, free weights, free
// weights where each factor may be switched off, and no change at all.
type fit struct {
	mu, sd []float64
	c      [nExperts][]float64
	lo, hi float64
}

type scored struct {
	i     int
	e, p  float64
	block bool
}

// learner walks forward in time. It never learns from what had not yet
// happened when it guessed.
type learner struct {
	h     int // slots ahead
	start map[int]float64
	brake float64
	from  int // first slot it may guess

	seen   int // last slot taken
	next   int
	cur    *fit
	live   *fit // from everything settled by now; never scores
	mix    [nExperts]float64
	hist   []histRow
	scores []scored
	pred   map[int]float64
	trust  bool
}

type histRow struct {
	i int
	e [nExperts]float64
}

// braked are the factors the challenger holds back hard: the rooms next door,
// the floor loops, the sun and the household.
var braked = []int{fInside, fBath, fSun, fHousehold, fNextAhead, fNextBack, fLoopNow, fLoopBack, fLoopDiff}

func (l *learner) advance(all []sample) {
	if l.pred == nil {
		l.pred = map[int]float64{}
	}
	for q, s := range all {
		if s.i <= l.seen || s.i < l.from {
			continue
		}
		l.seen = s.i
		if s.i >= l.next {
			if !l.refit(all[:q], s.i) {
				continue
			}
			l.next = s.i + refit
		}
		pe := l.cur.predict(s.x)
		var r histRow
		r.i = s.i
		var v float64
		for k, p := range pe {
			r.e[k] = math.Abs(p - s.y)
			v += l.mix[k] * p
		}
		l.hist = append(l.hist, r)
		l.pred[s.i] = v
		l.scores = append(l.scores, scored{s.i, v - s.y, s.p, s.block})
	}
}

func (l *learner) refit(past []sample, now int) bool {
	n := 0
	for _, s := range past {
		if s.i+l.h <= now {
			n++
		}
	}
	if n < minTrain {
		return false
	}
	l.cur = l.fit(past[:n], now)
	var e [nExperts]float64
	m := 0
	for _, r := range l.hist {
		if r.i+l.h <= now && r.i > now-histSlots {
			for k := range e {
				e[k] += r.e[k]
			}
			m++
		}
	}
	if m >= 30 {
		for k := range e {
			e[k] = math.Max(e[k]/float64(m), 1e-9)
		}
	} else {
		e = [nExperts]float64{1, 1.3, 1.3, 1.1}
	}
	best := math.Inf(1)
	for _, v := range e {
		best = math.Min(best, v)
	}
	var sum float64
	for k := range e {
		l.mix[k] = math.Pow(best/e[k], 8)
		sum += l.mix[k]
	}
	for k := range l.mix {
		l.mix[k] /= sum
	}
	return true
}

func (l *learner) fit(tr []sample, now int) *fit {
	n, k := len(tr), nFeat+1
	f := &fit{mu: make([]float64, k), sd: make([]float64, k)}
	col := func(s sample, j int) float64 {
		if j == 0 {
			return 1
		}
		return s.x[j-1]
	}
	for j := 1; j < k; j++ {
		for _, s := range tr {
			f.mu[j] += col(s, j) / float64(n)
		}
		var v float64
		for _, s := range tr {
			d := col(s, j) - f.mu[j]
			v += d * d
		}
		if v = math.Sqrt(v / float64(n)); v >= 1e-6 {
			f.sd[j] = v
		}
	}
	z := make([][]float64, n)
	y := make([]float64, n)
	var my float64
	for q, s := range tr {
		z[q] = f.norm(s.x)
		y[q] = s.y
		my += s.y / float64(n)
	}
	sy := std(y)
	s := math.Min(1, 2/float64(l.h))
	// The start weights only give a first push: the free weightings forget
	// them over a few days.
	w0, w0f := make([]float64, k), make([]float64, k)
	fade := math.Exp(-float64(now-l.from) / 96 / 5)
	for j, v := range l.start {
		w0[j+1] = v * sy
		w0f[j+1] = v * sy * fade
	}
	w0[0], w0f[0] = my, my*fade
	a := gram(z, s)
	pen, strong := make([]float64, k), make([]float64, k)
	for j := range pen {
		pen[j] = 8
	}
	for _, j := range braked {
		pen[j+1] = l.brake
	}
	for j := range pen {
		strong[j] = math.Max(60, pen[j])
	}
	f.c[0] = ridge(a, z, y, w0, s, strong)
	f.c[1] = ridge(a, z, y, w0f, s, pen)
	f.c[2] = ard(a, z, y, w0f, s)
	f.c[3] = make([]float64, k)
	sort.Float64s(y)
	f.lo, f.hi = math.Min(quantile(y, .005), 0), math.Max(quantile(y, .995), 0)
	return f
}

func (f *fit) norm(x []float64) []float64 {
	z := make([]float64, len(x)+1)
	z[0] = 1
	for j, v := range x {
		if sd := f.sd[j+1]; sd > 0 {
			z[j+1] = math.Max(-3, math.Min(3, (v-f.mu[j+1])/sd))
		}
	}
	return z
}

func (f *fit) predict(x []float64) (p [nExperts]float64) {
	z := f.norm(x)
	for k, c := range f.c {
		p[k] = math.Max(f.lo, math.Min(f.hi, dot(c, z)))
	}
	return p
}

// guess is the change ahead from x with everything learned so far.
func (l *learner) guess(x []float64) (float64, bool) {
	if l.live == nil {
		return 0, false
	}
	var v float64
	for k, p := range l.live.predict(x) {
		v += l.mix[k] * p
	}
	return v, !math.IsNaN(v)
}

// share is the mean error over the latest week against "nothing changes".
func (l *learner) share(blockOnly bool) (share, mae float64, n int) {
	sc := l.scores
	if len(sc) > weekEvals {
		sc = sc[len(sc)-weekEvals:]
	}
	var e, p float64
	for _, s := range sc {
		if blockOnly && !s.block {
			continue
		}
		e += math.Abs(s.e)
		p += math.Abs(s.p)
		n++
	}
	if n == 0 || p == 0 {
		return 1, 0, n
	}
	return e / p, e / float64(n), n
}

func (l *learner) warmMiss(limit float64) float64 {
	sc := l.scores
	if len(sc) > weekEvals {
		sc = sc[len(sc)-weekEvals:]
	}
	if len(sc) == 0 {
		return 1
	}
	n := 0
	for _, s := range sc {
		if s.e > limit {
			n++
		}
	}
	return float64(n) / float64(len(sc))
}

func std(x []float64) float64 {
	var m, v float64
	for _, a := range x {
		m += a / float64(len(x))
	}
	for _, a := range x {
		v += (a - m) * (a - m)
	}
	return math.Sqrt(v / float64(len(x)))
}

// quantile of a sorted slice, linear between ranks.
func quantile(x []float64, q float64) float64 {
	p := q * float64(len(x)-1)
	i := int(p)
	if i+1 >= len(x) {
		return x[len(x)-1]
	}
	return x[i] + (p-float64(i))*(x[i+1]-x[i])
}

func dot(a, b []float64) (s float64) {
	for i, v := range a {
		s += v * b[i]
	}
	return s
}

func gram(z [][]float64, s float64) [][]float64 {
	k := len(z[0])
	a := square(k)
	for _, r := range z {
		for i := 0; i < k; i++ {
			if v := r[i] * s; v != 0 {
				for j := 0; j <= i; j++ {
					a[i][j] += v * r[j]
				}
			}
		}
	}
	for i := range a {
		for j := 0; j < i; j++ {
			a[j][i] = a[i][j]
		}
	}
	return a
}

func square(k int) [][]float64 {
	b := make([]float64, k*k)
	a := make([][]float64, k)
	for i := range a {
		a[i] = b[i*k : (i+1)*k]
	}
	return a
}

// inverse of a symmetric positive definite matrix.
func inverse(a [][]float64) [][]float64 {
	k := len(a)
	l := square(k)
	for i := 0; i < k; i++ {
		for j := 0; j <= i; j++ {
			v := a[i][j] - dot(l[i][:j], l[j][:j])
			if i == j {
				l[i][i] = math.Sqrt(math.Max(v, 1e-12))
			} else {
				l[i][j] = v / l[j][j]
			}
		}
	}
	// inv(L), then its transpose times itself.
	m := square(k)
	for j := 0; j < k; j++ {
		m[j][j] = 1 / l[j][j]
		for i := j + 1; i < k; i++ {
			var v float64
			for q := j; q < i; q++ {
				v -= l[i][q] * m[q][j]
			}
			m[i][j] = v / l[i][i]
		}
	}
	out := square(k)
	for q := 0; q < k; q++ {
		for i := 0; i <= q; i++ {
			v := m[q][i]
			for j := 0; j <= q; j++ {
				out[i][j] += v * m[q][j]
			}
		}
	}
	return out
}

func residual(z [][]float64, y, w []float64) []float64 {
	r := make([]float64, len(y))
	for q := range y {
		r[q] = y[q] - dot(z[q], w)
	}
	return r
}

func project(z [][]float64, r []float64, s float64) []float64 {
	b := make([]float64, len(z[0]))
	for q, row := range z {
		for j, v := range row {
			b[j] += v * r[q] * s
		}
	}
	return b
}

func times(a [][]float64, b []float64) []float64 {
	out := make([]float64, len(a))
	for i := range a {
		out[i] = dot(a[i], b)
	}
	return out
}

func ridge(a [][]float64, z [][]float64, y, w0 []float64, s float64, pen []float64) []float64 {
	k := len(a)
	m := square(k)
	for i := range a {
		copy(m[i], a[i])
		if i == 0 {
			m[0][0] += 1e-9
		} else {
			m[i][i] += pen[i]
		}
	}
	c := times(inverse(m), project(z, residual(z, y, w0), s))
	for j := range c {
		c[j] += w0[j]
	}
	return c
}

// ard gives every factor its own brake, learned from the data, so that one
// that does not help ends at zero.
func ard(a [][]float64, z [][]float64, y, w0 []float64, s float64) []float64 {
	k, n := len(a), float64(len(y))
	r := residual(z, y, w0)
	sy := std(r) + 1e-9
	var rr float64
	for q := range r {
		r[q] /= sy
		rr += r[q] * r[q] * s
	}
	b := project(z, r, s)
	al := make([]float64, k)
	for j := range al {
		al[j] = 30
	}
	al[0] = 1e-6
	be := 1.0
	var c []float64
	m := square(k)
	for it := 0; it < 30; it++ {
		for i := range a {
			for j := range a[i] {
				m[i][j] = be * a[i][j]
			}
			m[i][i] += al[i]
		}
		inv := inverse(m)
		c = times(inv, b)
		for j := range c {
			c[j] *= be
		}
		var gs float64
		g := make([]float64, k)
		for j := range g {
			g[j] = math.Max(0, math.Min(1, 1-al[j]*inv[j][j]))
			gs += g[j]
		}
		rest := rr - 2*dot(c, b) + dot(c, times(a, c))
		be = math.Min(1e4, math.Max(1, s*n-gs)/math.Max(1e-6, rest))
		for j := range al {
			al[j] = (g[j] + .5) / (c[j]*c[j] + .0005)
		}
		al[0] = 1e-6
	}
	for j := range c {
		c[j] = w0[j] + c[j]*sy
	}
	return c
}
