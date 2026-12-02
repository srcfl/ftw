package thermaltwin

import (
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/modelstate"
)

// Lagged is a candidate form of the twin, run beside it and compared with
// it. The twin lets heat warm the zone in the window it is delivered. A
// water-heated floor answers about half an hour late, then settles as the
// heat spreads through the slab, so this form also sees the heat input of
// the windows before.
//
// The planner does not plan with it: its zone has one time constant and one
// capacity, which this form cannot be reduced to. It checks the plan.
type Lagged struct {
	Theta [laggedDim]float64            `json:"theta"`
	P     [laggedDim][laggedDim]float64 `json:"p"`

	// History is the heat input of the latest contiguous windows, newest
	// first, at most lagWindows of them.
	History []float64       `json:"history,omitempty"`
	Pending []laggedPending `json:"pending,omitempty"`

	Samples     int64  `json:"samples"`
	WasTrusted  bool   `json:"was_trusted"`
	PowerSource string `json:"power_source,omitempty"`
	Boundary    string `json:"boundary,omitempty"`

	All LaggedScore `json:"all"`
	// AfterOff scores the stretches a dear price would ask for: heat was
	// on, then off throughout.
	AfterOff LaggedScore `json:"after_off"`

	// Long is the candidate's standing over twelve hours, kept only for a
	// zone that loses heat to outdoors. A house on always-open loops moves a
	// tenth of a kelvin in three hours, the sensor's own step, so nothing can
	// beat "no change" there.
	Long        LaggedScore     `json:"long"`
	LongPending []laggedPending `json:"long_pending,omitempty"`

	// CorrKPerH is added to the learned rate when the candidate predicts.
	// It learns from the error over a whole judged stretch, which the
	// half-hour step cannot see: a house drifting 0.04 K/h is a fiftieth of
	// a kelvin in one window, under its sensor's step, and half a kelvin in
	// twelve hours.
	CorrKPerH float64 `json:"corr_k_per_h,omitempty"`
}

// LaggedScore compares the two forms over the same three-hour stretches.
// Signed errors are prediction minus measurement: above zero is a zone that
// got colder than predicted. Means cover the last week of evaluations.
type LaggedScore struct {
	Evaluations     int64   `json:"evaluations"`
	MAEK            float64 `json:"mae_3h_k"`
	BiasK           float64 `json:"bias_3h_k"`
	TwinMAEK        float64 `json:"twin_mae_3h_k"`
	TwinBiasK       float64 `json:"twin_bias_3h_k"`
	PersistenceMAEK float64 `json:"persistence_mae_3h_k"`
	// WarmMissShare is how often the zone ended more than warmMissK colder
	// than predicted: the miss that leaves a floor cold.
	WarmMissShare   float64 `json:"warm_miss_share"`
	HeatVariedShare float64 `json:"heat_varied_share"`
}

type laggedPending struct {
	TInStartC float64             `json:"t_in_start_c"`
	TInEndC   float64             `json:"t_in_end_c"`
	TOutC     float64             `json:"t_out_c"`
	DurationH float64             `json:"duration_h"`
	PowerKW   float64             `json:"power_kw"`
	LagsKW    [lagWindows]float64 `json:"lags_kw"`
	Theta     [laggedDim]float64  `json:"theta"`
	// TwinTheta is the twin when the stretch began; long stretches only.
	TwinTheta [3]float64 `json:"twin_theta,omitempty"`
}

const (
	// longHorizonWindows is twelve hours: long enough for a house to move
	// more than its sensor's step, short enough for a week to hold many.
	longHorizonWindows = 24

	lagWindows = 6 // three hours of earlier heat
	laggedDim  = 3 + lagWindows

	lagPriorVar = 1.0
	// Heat is off below offKW. It was on before when its mean over the
	// preceding wasOnWindows reached heatVariedMinKW.
	offKW        = 0.03
	wasOnWindows = 3

	// A floor more than warmMissK colder than predicted is a miss, and at
	// most maxWarmMissShare of the week's stretches may be one. A trusted
	// candidate keeps its standing a little past both limits.
	warmMissK          = 0.5
	maxWarmMissShare   = 0.10
	driftSkill         = 0.9
	driftWarmMissShare = 0.15

	// corrGain is how much of a stretch's mean rate error one judgement
	// moves CorrKPerH: with one judgement a window, about a day to settle.
	// Measured on 2026-11-27..12-02: 0.05 overshot, 0.02 halved the house's
	// twelve-hour error and left its three-hour error and the floors as
	// they were. corrMaxKPerH bounds what it may add.
	corrGain     = 0.02
	corrMaxKPerH = 0.5
)

// NewLagged returns a candidate at the twin's prior, with no lagged effect.
func NewLagged(boundary string) *Lagged {
	base := NewFor(boundary)
	l := &Lagged{Boundary: boundary}
	copy(l.Theta[:3], base.Theta[:])
	for i := range l.P {
		if i < 3 {
			l.P[i][i] = base.P[i][i]
		} else {
			l.P[i][i] = lagPriorVar
		}
	}
	return l
}

// theta is what the candidate predicts with: the learned rate plus the
// correction its judged stretches have taught it.
func (l *Lagged) theta() [laggedDim]float64 {
	t := l.Theta
	t[2] += l.CorrKPerH
	return t
}

// correct moves the correction against a stretch's error, errK over hours.
func (l *Lagged) correct(errK, hours float64) {
	l.CorrKPerH = math.Max(-corrMaxKPerH, math.Min(corrMaxKPerH, l.CorrKPerH-corrGain*errK/hours))
}

func laggedRegressor(tInC, tOutC, powerKW float64, lags [lagWindows]float64) [laggedDim]float64 {
	var x [laggedDim]float64
	base := regressor(tInC, tOutC, powerKW)
	copy(x[:3], base[:])
	copy(x[3:], lags[:])
	return x
}

// Observe learns from the window the twin just learned from. twinErrK is the
// twin's signed error over the stretch ending here, if it judged one. A
// window the twin rejected must be reported with Break instead.
//
// twinTheta is the twin's parameters before it learned from the window.
func (l *Lagged) Observe(s Sample, twinTheta [3]float64, twinErrK float64, twinJudged bool) {
	if !s.Contiguous {
		l.Break()
	}
	if len(l.History) == lagWindows {
		var lags [lagWindows]float64
		copy(lags[:], l.History)
		l.Pending = append(l.Pending, laggedPending{
			TInStartC: s.TInStartC, TInEndC: s.TInEndC, TOutC: s.TOutC,
			DurationH: s.durationH(), PowerKW: s.PowerKW, LagsKW: lags, Theta: l.theta(),
		})
		if len(l.Pending) >= EvalHorizonWindows {
			if twinJudged {
				l.evaluate(twinErrK)
			}
			l.Pending = l.Pending[1:]
		}
		if l.slow() {
			l.LongPending = append(l.LongPending, laggedPending{
				TInStartC: s.TInStartC, TInEndC: s.TInEndC, TOutC: s.TOutC,
				DurationH: s.durationH(), PowerKW: s.PowerKW, LagsKW: lags,
				Theta: l.theta(), TwinTheta: twinTheta,
			})
			if len(l.LongPending) >= longHorizonWindows {
				l.evaluateLong()
				l.LongPending = l.LongPending[1:]
			}
		}
		l.update(laggedRegressor(s.TInStartC, s.TOutC, s.PowerKW, lags),
			(s.TInEndC-s.TInStartC)/s.durationH())
		l.Samples++
	}
	_ = l.Status() // records a first trust, so later error reads as drift
	l.History = append([]float64{s.PowerKW}, l.History...)
	if len(l.History) > lagWindows {
		l.History = l.History[:lagWindows]
	}
}

// Break ends the contiguous run: what came before is no longer the heat of
// the hours before.
func (l *Lagged) Break() { l.History, l.Pending, l.LongPending = nil, nil, nil }

// slow is whether the zone is judged over twelve hours: it loses heat to
// outdoors, as a whole house does, rather than to the room above a floor.
func (l *Lagged) slow() bool { return l.Boundary == "" }

// evaluateLong scores both forms over the long stretch, each from the
// parameters it had when the stretch began.
func (l *Lagged) evaluateLong() {
	first := l.LongPending[0]
	measured := l.LongPending[len(l.LongPending)-1].TInEndC
	errK := simulate(l.LongPending, func(t float64, w laggedPending) float64 {
		return dotLagged(first.Theta, laggedRegressor(t, w.TOutC, w.PowerKW, w.LagsKW))
	}) - measured
	twinErrK := simulate(l.LongPending, func(t float64, w laggedPending) float64 {
		return dot(first.TwinTheta, regressor(t, w.TOutC, w.PowerKW))
	}) - measured
	if math.IsNaN(errK) || math.IsInf(errK, 0) || math.IsNaN(twinErrK) || math.IsInf(twinErrK, 0) {
		return
	}
	var peak float64
	low := math.Inf(1)
	for _, w := range l.LongPending {
		peak, low = math.Max(peak, w.PowerKW), math.Min(low, w.PowerKW)
	}
	varied := peak >= heatVariedMinKW && low <= heatVariedRatio*peak
	l.Long.add(errK, twinErrK, math.Abs(first.TInStartC-measured), varied)
	l.correct(errK, longHorizonWindows*windowH)
}

// simulate runs a rate over the windows, the gap between two windows on the
// inputs of the one before.
func simulate(ws []laggedPending, rate func(tInC float64, w laggedPending) float64) float64 {
	temp := ws[0].TInStartC
	for i, w := range ws {
		if i > 0 {
			if gapH := windowH - ws[i-1].DurationH; gapH > 0 {
				temp += gapH * rate(temp, ws[i-1])
			}
		}
		temp += w.DurationH * rate(temp, w)
	}
	return temp
}

func (l *Lagged) evaluate(twinErrK float64) {
	first := l.Pending[0]
	errK := simulate(l.Pending, func(temp float64, w laggedPending) float64 {
		// A plan knows the outdoor forecast but not how the room will move,
		// and takes it as it is now. It is judged the same way.
		boundary := w.TOutC
		if l.Boundary != "" {
			boundary = first.TOutC
		}
		return dotLagged(first.Theta, laggedRegressor(temp, boundary, w.PowerKW, w.LagsKW))
	})
	measured := l.Pending[len(l.Pending)-1].TInEndC
	errK -= measured
	if math.IsNaN(errK) || math.IsInf(errK, 0) {
		return
	}
	persistenceK := math.Abs(first.TInStartC - measured)
	var before, peak float64
	low := math.Inf(1)
	for _, p := range first.LagsKW[:wasOnWindows] {
		before += p / wasOnWindows
	}
	for _, w := range l.Pending {
		peak, low = math.Max(peak, w.PowerKW), math.Min(low, w.PowerKW)
	}
	varied := peak >= heatVariedMinKW && low <= heatVariedRatio*peak
	l.All.add(errK, twinErrK, persistenceK, varied)
	if !l.slow() {
		// A slow zone learns its correction from the twelve hours instead:
		// three hours of a house are mostly its sensor's step.
		l.correct(errK, EvalHorizonWindows*windowH)
	}
	if peak < offKW && before >= heatVariedMinKW {
		l.AfterOff.add(errK, twinErrK, persistenceK, varied)
	}
}

func (c *LaggedScore) add(errK, twinErrK, persistenceK float64, varied bool) {
	c.Evaluations++
	n := math.Min(float64(c.Evaluations), skillMemory)
	for _, m := range []struct {
		mean *float64
		v    float64
	}{
		{&c.MAEK, math.Abs(errK)}, {&c.BiasK, errK},
		{&c.TwinMAEK, math.Abs(twinErrK)}, {&c.TwinBiasK, twinErrK},
		{&c.PersistenceMAEK, persistenceK},
		{&c.WarmMissShare, share(errK > warmMissK)}, {&c.HeatVariedShare, share(varied)},
	} {
		*m.mean += (m.v - *m.mean) / n
	}
}

func share(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Status is the candidate's standing. It is held to a share of "no change"
// and to how often a floor ends colder than predicted, not to one error in
// kelvin: a bathroom floor moves a kelvin in three hours and a house a tenth.
// Both are means over a week, so a lucky half day earns nothing. A slow zone
// is held to its twelve-hour score, and never has heat off long enough for
// the after-off one to be asked of it.
func (l *Lagged) Status() Status {
	a := l.All
	if l.slow() {
		a = l.Long
	} else if l.AfterOff.Evaluations < minAfterOffForForecast {
		return StatusLearning
	}
	if l.Samples < minSamplesForTrust || a.Evaluations < minEvaluationsForTrust {
		return StatusLearning
	}
	skill, missed := skillVsPersistence, maxWarmMissShare
	if l.WasTrusted {
		skill, missed = driftSkill, driftWarmMissShare
	}
	if a.MAEK <= skill*a.PersistenceMAEK && a.WarmMissShare <= missed && a.HeatVariedShare >= minHeatVariedShare {
		l.WasTrusted = true
		return StatusTrusted
	}
	if l.WasTrusted {
		return StatusDrifting
	}
	return StatusUnproven
}

// update is the twin's recursive-least-squares step in more dimensions.
func (l *Lagged) update(x [laggedDim]float64, y float64) {
	var px, k [laggedDim]float64
	for i := range px {
		for j := range x {
			px[i] += l.P[i][j] * x[j]
		}
	}
	denom := lambda + dotLagged(x, px)
	if !(denom > 0) || math.IsInf(denom, 0) {
		return
	}
	errY := y - dotLagged(l.Theta, x)
	next, nextP := l.Theta, l.P
	for i := range next {
		k[i] = px[i] / denom
		next[i] += k[i] * errY
		if math.IsNaN(next[i]) || math.IsInf(next[i], 0) {
			return
		}
	}
	forget := lambda
	for i := range nextP {
		// A direction with no input, such as heat in summer, would grow
		// without bound: stop forgetting there, and keep learning the rest.
		if (l.P[i][i]-k[i]*px[i])/lambda > maxCovariance {
			forget = 1
		}
	}
	for i := range nextP {
		for j := range nextP {
			nextP[i][j] = (l.P[i][j] - k[i]*px[j]) / forget
		}
	}
	for i := range nextP {
		for j := i + 1; j < laggedDim; j++ {
			m := (nextP[i][j] + nextP[j][i]) / 2
			nextP[i][j], nextP[j][i] = m, m
		}
	}
	l.Theta, l.P = next, nextP
}

func dotLagged(a, b [laggedDim]float64) float64 {
	var sum float64
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}

// LaggedFeatureHash fingerprints the candidate's form, apart from the twin's:
// changing one must not restart the other.
func LaggedFeatureHash() string {
	x := laggedRegressor(20, -5, 2, [lagWindows]float64{1, 2, 3, 4, 5, 6})
	probe := append(x[:], windowH, lambda, EvalHorizonWindows, skillMemory, longHorizonWindows, lagPriorVar, offKW, wasOnWindows, warmMissK)
	return modelstate.Fingerprint("thermaltwin lagged: twin plus heat input of the windows before", probe)
}

// LaggedForecast predicts a zone from where it is, for checking a plan made
// with the simpler model.
type LaggedForecast struct {
	theta [laggedDim]float64
	// heat of the windows up to end, newest first.
	heat []float64
	end  time.Time
	// WarmBiasK is how much colder than predicted the zone has ended on
	// average after heat went off, never below zero.
	WarmBiasK float64
}

const minAfterOffForForecast = 10

// Forecast is the candidate for checking a plan, nil until it has earned it:
// enough stretches, better than the twin over all of them and over those
// where heat had just gone off, and clearly better than "no change". end is
// the end of the newest window it learned.
func (l *Lagged) Forecast(end time.Time) *LaggedForecast {
	if len(l.History) < lagWindows || l.Status() == StatusDrifting || l.All.Evaluations < minEvaluationsForTrust ||
		l.AfterOff.Evaluations < minAfterOffForForecast ||
		l.All.MAEK >= l.All.TwinMAEK || l.AfterOff.MAEK >= l.AfterOff.TwinMAEK ||
		l.All.MAEK > skillVsPersistence*l.All.PersistenceMAEK {
		return nil
	}
	return &LaggedForecast{theta: l.theta(), heat: append([]float64(nil), l.History...), end: end,
		WarmBiasK: math.Max(0, l.AfterOff.BiasK)}
}

// Temps is the zone at the end of each slot, from startC at start, under a
// heat and a boundary per slot, each less lossKPerH. It reports false when
// the heat of the hours before start is not known.
func (f *LaggedForecast) Temps(start time.Time, startC float64, slot time.Duration, heatKW, boundaryC, lossKPerH []float64) ([]float64, bool) {
	if f == nil || slot <= 0 || Window%slot != 0 || start.Before(f.end) || start.Sub(f.end) >= 2*Window {
		return nil, false
	}
	n := len(heatKW)
	if len(boundaryC) != n || len(lossKPerH) != n {
		return nil, false
	}
	window := func(k int) int {
		return int(start.Add(time.Duration(k)*slot).Sub(f.end) / Window)
	}
	// Mean heat of each coming window, over the slots of it still ahead.
	ahead := []float64{}
	count := []float64{}
	for k, h := range heatKW {
		w := window(k)
		for len(ahead) <= w {
			ahead, count = append(ahead, 0), append(count, 0)
		}
		ahead[w] += h
		count[w]++
	}
	at := func(w int) float64 {
		if w < 0 {
			return f.heat[-w-1]
		}
		if w >= len(count) || count[w] == 0 {
			// The window in between, not closed yet when the plan is made.
			return f.heat[0]
		}
		return ahead[w] / count[w]
	}
	out, temp := make([]float64, n), startC
	for k := range heatKW {
		w := window(k)
		var lags [lagWindows]float64
		for j := range lags {
			lags[j] = at(w - 1 - j)
		}
		rate := dotLagged(f.theta, laggedRegressor(temp, boundaryC[k], at(w), lags)) - lossKPerH[k]
		temp += slot.Hours() * rate
		out[k] = temp
	}
	return out, true
}
