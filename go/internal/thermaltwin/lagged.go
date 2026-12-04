package thermaltwin

import (
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/modelstate"
)

// Emitter names the physical heating family of a zone so the twin starts with
// sensible bounds, lag depth, and priors for that kind of emitter instead of
// fitting unconstrained weights from scratch.
type Emitter string

const (
	EmitterElectricFloor Emitter = "electric_floor"
	EmitterHydronic      Emitter = "hydronic"
	EmitterRoomAir       Emitter = "room_air"
)

type emitterProfile struct {
	activeLags int
	lam        float64
	huberK     float64
	warmMissK  float64
	th0        [laggedDim]float64
	h0         [laggedDim]float64
	lb         [laggedDim]float64
	ub         [laggedDim]float64
}

func resolveEmitter(boundary string, emitter Emitter) Emitter {
	if emitter != "" {
		return emitter
	}
	if boundary != "" {
		return EmitterElectricFloor
	}
	return EmitterRoomAir
}

func profileFor(e Emitter) emitterProfile {
	switch e {
	case EmitterElectricFloor:
		return emitterProfile{
			activeLags: 6,
			lam:        0.996,
			huberK:     0.7,
			warmMissK:  warmMissFloorK,
			th0:        [laggedDim]float64{0.20, 1.0, 0.0, 1.5, -0.3, -0.2, -0.2, -0.1, -0.1},
			h0:         [laggedDim]float64{0.35, 0.15, 0.15, 0.2, 0.6, 0.8, 1.0, 1.5, 2.0},
			lb:         [laggedDim]float64{0.08, 0.0, -1.5, 0.0, -2.5, -1.5, -1.5, -1.0, -1.0},
			ub:         [laggedDim]float64{2.00, 12.0, 2.5, 12.0, 4.0, 2.0, 2.0, 2.0, 2.0},
		}
	case EmitterHydronic:
		return emitterProfile{
			activeLags: 2,
			lam:        0.997,
			huberK:     0.3,
			warmMissK:  warmMissK,
			th0:        [laggedDim]float64{0.015, 0.04, 0.0, 0.06, 0.0, 0, 0, 0, 0},
			h0:         [laggedDim]float64{1.5, 0.5, 0.5, 0.5, 1.5, 1, 1, 1, 1},
			lb:         [laggedDim]float64{0.004, 0.0, -0.5, 0.0, 0.0, 0, 0, 0, 0},
			ub:         [laggedDim]float64{0.20, 2.0, 0.5, 2.0, 1.0, 0, 0, 0, 0},
		}
	default: // EmitterRoomAir
		return emitterProfile{
			activeLags: 6,
			lam:        0.998,
			huberK:     0.6,
			warmMissK:  warmMissK,
			th0:        [laggedDim]float64{0.015, 0.05, 0.0, 0, 0, 0, 0, 0, 0},
			h0:         [laggedDim]float64{100.0, 25.0, 4.0, 15.0, 20.0, 25.0, 30.0, 35.0, 40.0},
			lb:         [laggedDim]float64{0.004, 0.0, -1.0, 0.0, -5.0, -5.0, -5.0, -5.0, -5.0},
			ub:         [laggedDim]float64{0.50, 5.0, 1.5, 5.0, 2.0, 2.0, 2.0, 2.0, 2.0},
		}
	}
}

// Lagged is a typed, bounded, outlier-robust thermal twin run beside the
// baseline 1-node twin. It uses information-form RLS with exponential
// forgetting toward a physical emitter prior, exact box constraints so heat
// loss stays positive, and Huber weighting so sudden disturbances (fireplaces,
// open doors, sensor glitches) do not corrupt learned parameters.
type Lagged struct {
	Theta [laggedDim]float64            `json:"theta"`
	H     [laggedDim][laggedDim]float64 `json:"h"`
	G     [laggedDim]float64            `json:"g"`

	// History is the heat input of the latest contiguous windows, newest
	// first, at most lagWindows of them.
	History []float64       `json:"history,omitempty"`
	Pending []laggedPending `json:"pending,omitempty"`

	Samples     int64   `json:"samples"`
	Skipped     int64   `json:"skipped,omitempty"`
	WasTrusted  bool    `json:"was_trusted"`
	PowerSource string  `json:"power_source,omitempty"`
	Boundary    string  `json:"boundary,omitempty"`
	Emitter     Emitter `json:"emitter,omitempty"`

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
	// It learns from persistent error over a whole judged stretch, which the
	// half-hour step cannot see when drift is below sensor quantization.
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
	// longWarmupSamples skips scoring twelve-hour stretches started from an
	// untrained cold-start prior before a full day of observations (and after
	// Huber weighting engages at 20 samples) have arrived.
	longWarmupSamples = 48

	lagWindows = 6 // three hours of earlier heat
	laggedDim  = 3 + lagWindows

	// Heat is off when mean power over the 3 h stretch stays below offKW
	// (< 0.09 kWh total) with no real heating burst (at most a 1–2 min relay
	// blip inside and <= 3 min at a 30-min boundary edge).
	offKW        = 0.03
	innerOffKW   = 0.06
	edgeOffKW    = 0.09
	wasOnWindows = 3

	// A zone more than warmMissK colder than predicted is a miss (0.5 K for
	// room air / hydronic houses, 0.75 K for lively electric floors that swing
	// 1.5–2.5 K in 3 h), and at most maxWarmMissShare of the week's stretches
	// may be one. A trusted candidate keeps its standing a little past both limits.
	warmMissK          = 0.5
	warmMissFloorK     = 0.75
	maxWarmMissShare   = 0.10
	driftSkill         = 0.9
	driftWarmMissShare = 0.15

	corrGain      = 0.006
	corrDeadbandK = 0.06
	corrMaxKPerH  = 0.5
)

// NewLagged returns a candidate at the inferred emitter prior for boundary.
func NewLagged(boundary string) *Lagged {
	return NewLaggedFor(boundary, "")
}

// NewLaggedFor returns a candidate initialized to the physical prior of emitter.
func NewLaggedFor(boundary string, emitter Emitter) *Lagged {
	em := resolveEmitter(boundary, emitter)
	prof := profileFor(em)
	l := &Lagged{
		Boundary: boundary,
		Emitter:  em,
		Theta:    prof.th0,
	}
	for i := range l.H {
		l.H[i][i] = prof.h0[i]
		l.G[i] = prof.h0[i] * prof.th0[i]
	}
	return l
}

func (l *Lagged) profile() emitterProfile {
	return profileFor(resolveEmitter(l.Boundary, l.Emitter))
}

// theta is what the candidate predicts with: the learned rate plus the
// correction its judged stretches have taught it.
func (l *Lagged) theta() [laggedDim]float64 {
	t := l.Theta
	t[2] += l.CorrKPerH
	return t
}

// correct moves the correction against persistent stretch error beyond a small
// deadband so small noise wiggles do not cause overshoot.
func (l *Lagged) correct(errK, hours float64) {
	eff := 0.0
	if errK > corrDeadbandK {
		eff = errK - corrDeadbandK
	} else if errK < -corrDeadbandK {
		eff = errK + corrDeadbandK
	}
	if eff == 0 {
		return
	}
	l.CorrKPerH = math.Max(-corrMaxKPerH, math.Min(corrMaxKPerH, l.CorrKPerH-corrGain*eff/hours))
}

// Params returns effective steady-state 1-node physical parameters derived from
// the learned model so the planner can use bounded, Huber-clean dynamics even
// when the unconstrained baseline twin has drifted unphysical.
func (l *Lagged) Params() Params {
	p := Params{OtherGainKPerH: l.Theta[2] + l.CorrKPerH}
	if l.Samples < 24 {
		return p
	}
	a := l.Theta[0]
	if a > 0 {
		tau := 1 / a
		p.TauH = &tau
	}
	bSum := l.Theta[1]
	for i := 3; i < laggedDim; i++ {
		bSum += l.Theta[i]
	}
	if bSum > 0.01 && (l.Emitter == EmitterHydronic || bSum >= 0.25*l.Theta[1]) {
		c := 1 / bSum
		p.CapacityKWhPerK = &c
		if a > 0 {
			ua := 1000 * a / bSum
			p.UAWPerK = &ua
		}
	}
	return p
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
	if s.Suspect {
		// Frozen sensor or phantom heating: keep power history intact, drop
		// in-flight evaluation stretches, and skip parameter learning.
		l.Skipped++
		l.Pending, l.LongPending = nil, nil
		l.pushHistory(s.PowerKW)
		return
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
		if l.slow() && l.Samples >= longWarmupSamples {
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
		midC := 0.5 * (s.TInStartC + s.TInEndC)
		l.update(laggedRegressor(midC, s.TOutC, s.PowerKW, lags),
			(s.TInEndC-s.TInStartC)/s.durationH())
		l.Samples++
	}
	_ = l.Status() // records a first trust, so later error reads as drift
	l.pushHistory(s.PowerKW)
}

func (l *Lagged) pushHistory(powerKW float64) {
	l.History = append([]float64{powerKW}, l.History...)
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
	l.Long.add(errK, twinErrK, math.Abs(first.TInStartC-measured), varied, l.profile().warmMissK)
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
	var before, peak, sumP, innerPeak float64
	low := math.Inf(1)
	for _, p := range first.LagsKW[:wasOnWindows] {
		before += p / wasOnWindows
	}
	for i, w := range l.Pending {
		peak, low = math.Max(peak, w.PowerKW), math.Min(low, w.PowerKW)
		sumP += w.PowerKW
		if i > 0 && i < len(l.Pending)-1 {
			innerPeak = math.Max(innerPeak, w.PowerKW)
		}
	}
	meanP := sumP / float64(len(l.Pending))
	varied := peak >= heatVariedMinKW && low <= heatVariedRatio*peak
	missK := l.profile().warmMissK
	l.All.add(errK, twinErrK, persistenceK, varied, missK)
	if !l.slow() {
		// A slow zone learns its correction from the twelve hours instead:
		// three hours of a house are mostly its sensor's step.
		l.correct(errK, EvalHorizonWindows*windowH)
	}
	if before >= heatVariedMinKW && meanP < offKW && innerPeak <= innerOffKW && peak <= edgeOffKW {
		l.AfterOff.add(errK, twinErrK, persistenceK, varied, missK)
	}
}

func (c *LaggedScore) add(errK, twinErrK, persistenceK float64, varied bool, missK float64) {
	c.Evaluations++
	n := math.Min(float64(c.Evaluations), skillMemory)
	for _, m := range []struct {
		mean *float64
		v    float64
	}{
		{&c.MAEK, math.Abs(errK)}, {&c.BiasK, errK},
		{&c.TwinMAEK, math.Abs(twinErrK)}, {&c.TwinBiasK, twinErrK},
		{&c.PersistenceMAEK, persistenceK},
		{&c.WarmMissShare, share(errK > missK)}, {&c.HeatVariedShare, share(varied)},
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

// update performs one Huber-weighted information-form RLS step with
// exponential forgetting toward the emitter's physical prior, followed by an
// exact box-constrained QP solve so physical bounds stay consistent across all
// parameters (especially constant gain c).
func (l *Lagged) update(x [laggedDim]float64, y float64) {
	prof := l.profile()
	// Zero out inactive lag columns so unused lags never couple into H.
	for i := 3 + prof.activeLags; i < laggedDim; i++ {
		x[i] = 0
	}
	weight := 1.0
	if prof.huberK > 0 && l.Samples >= 20 {
		r := math.Abs(y - dotLagged(l.Theta, x))
		if r > prof.huberK {
			weight = prof.huberK / r
		}
	}
	lam := prof.lam
	oml := 1 - lam
	var nextH [laggedDim][laggedDim]float64
	var nextG [laggedDim]float64
	for i := range nextH {
		for j := range nextH[i] {
			nextH[i][j] = lam*l.H[i][j] + weight*x[i]*x[j]
		}
		nextH[i][i] += oml * prof.h0[i]
		nextG[i] = lam*l.G[i] + oml*prof.h0[i]*prof.th0[i] + weight*x[i]*y
		if math.IsNaN(nextG[i]) || math.IsInf(nextG[i], 0) {
			return
		}
	}
	// Symmetrize H to guard against floating-point drift.
	for i := range nextH {
		for j := i + 1; j < laggedDim; j++ {
			m := 0.5 * (nextH[i][j] + nextH[j][i])
			nextH[i][j], nextH[j][i] = m, m
		}
	}
	nextTheta := solveBoxQP(nextH, nextG, l.Theta, prof.lb, prof.ub)
	for _, v := range nextTheta {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return
		}
	}
	l.H, l.G, l.Theta = nextH, nextG, nextTheta
}

// solveBoxQP minimizes 0.5*x^T*H*x - g^T*x subject to lb <= x <= ub via
// projected Gauss-Seidel, warm-started from start. Since H is tiny (9x9) and
// strictly positive definite (bounded below by (1-lam)*h0), this converges to
// machine tolerance in microseconds.
func solveBoxQP(H [laggedDim][laggedDim]float64, g, start, lb, ub [laggedDim]float64) [laggedDim]float64 {
	x := start
	for i := range x {
		if x[i] < lb[i] {
			x[i] = lb[i]
		}
		if x[i] > ub[i] {
			x[i] = ub[i]
		}
	}
	for iter := 0; iter < 120; iter++ {
		maxDiff := 0.0
		for i := range x {
			if lb[i] == ub[i] {
				x[i] = lb[i]
				continue
			}
			diag := H[i][i]
			if !(diag > 1e-12) {
				continue
			}
			sum := g[i]
			for j := range x {
				if j != i {
					sum -= H[i][j] * x[j]
				}
			}
			nx := sum / diag
			if nx < lb[i] {
				nx = lb[i]
			}
			if nx > ub[i] {
				nx = ub[i]
			}
			if d := math.Abs(nx - x[i]); d > maxDiff {
				maxDiff = d
			}
			x[i] = nx
		}
		if maxDiff < 1e-9 {
			break
		}
	}
	return x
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
	probe := append(x[:], windowH, EvalHorizonWindows, skillMemory, longHorizonWindows, longWarmupSamples, offKW, innerOffKW, edgeOffKW, wasOnWindows, warmMissK, warmMissFloorK, corrGain, corrDeadbandK)
	return modelstate.Fingerprint("thermaltwin lagged v2.1: typed bounded info-form + huber", probe)
}

// LaggedForecast predicts a zone from where it is, for checking a plan made
// with the simpler model.
type LaggedForecast struct {
	theta [laggedDim]float64
	// heat of the windows up to end, newest first.
	heat []float64
	end  time.Time
	// WarmBiasK is how much colder than predicted the zone has ended on
	// average after heat went off (or over 12h for slow zones), never below zero.
	WarmBiasK float64
}

const minAfterOffForForecast = 10

// Forecast is the candidate for checking a plan, nil until it has earned it.
// Slow outdoor zones (houses) are judged over their twelve-hour score and do
// not require heat-off stretches, whereas fast floor zones must beat the twin
// both overall and after shutoff.
func (l *Lagged) Forecast(end time.Time) *LaggedForecast {
	if len(l.History) < lagWindows || l.Status() == StatusDrifting {
		return nil
	}
	skill := skillVsPersistence
	if l.WasTrusted {
		skill = driftSkill
	}
	if l.slow() {
		if l.Long.Evaluations < minEvaluationsForTrust ||
			l.Long.MAEK > skill*l.Long.PersistenceMAEK ||
			l.Long.WarmMissShare > driftWarmMissShare {
			return nil
		}
		return &LaggedForecast{
			theta:     l.theta(),
			heat:      append([]float64(nil), l.History...),
			end:       end,
			WarmBiasK: math.Max(0, l.Long.BiasK),
		}
	}
	if l.All.Evaluations < minEvaluationsForTrust ||
		l.AfterOff.Evaluations < minAfterOffForForecast ||
		l.All.MAEK >= l.All.TwinMAEK || l.AfterOff.MAEK >= l.AfterOff.TwinMAEK ||
		l.All.MAEK > skill*l.All.PersistenceMAEK {
		return nil
	}
	return &LaggedForecast{
		theta:     l.theta(),
		heat:      append([]float64(nil), l.History...),
		end:       end,
		WarmBiasK: math.Max(0, l.AfterOff.BiasK),
	}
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
