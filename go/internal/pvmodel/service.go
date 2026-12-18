package pvmodel

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/modelstate"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// stateKey is the config k/v key where we persist the model JSON.
// The `_utc` suffix invalidates pre-UTC-coercion models: learned β
// coefficients were fitted against local-zone hour-of-day harmonic
// features and would silently misalign if restored under the current
// UTC-based Features(). Fresh state must earn new coverage.
const stateKey = "pvmodel/state_utc"

// ClearSkyFunc is injected by main.go to decouple pvmodel from the
// forecast package. Returns clear-sky GHI (W/m²) for the site's lat/lon
// baked into the closure.
type ClearSkyFunc func(t time.Time) float64

// CloudFunc returns the cloud-cover percentage (0..100) for a given
// time, based on the latest forecast. Returns (value, ok) where ok is
// false if no forecast covers `t`.
type CloudFunc func(t time.Time) (float64, bool)

// SnowHour is forecast fresh snowfall in the hour that ends at End, in cm.
type SnowHour struct {
	End time.Time `json:"end"`
	Cm  float64   `json:"cm"`
}

// SnowFunc returns the forecast hours with snow that end in (from, to].
type SnowFunc func(from, to time.Time) []SnowHour

// snowCovered says whether forecast snow lies on the panels at t: at least
// snowCoverCm in the hours ending within snowCoverWindow before t, the last
// of them after the panels last produced.
func snowCovered(m Model, hours []SnowHour, t time.Time) bool {
	var cm float64
	var last time.Time
	for _, h := range hours {
		if h.Cm > 0 && h.End.After(t.Add(-snowCoverWindow)) && !h.End.After(t) {
			cm += h.Cm
			if h.End.After(last) {
				last = h.End
			}
		}
	}
	return cm >= snowCoverCm && last.UnixMilli() > m.ProducedMs
}

// snowCoverCm of forecast snow within snowCoverWindow before a time, fallen
// after the panels last produced, is taken to cover them then. The panels
// producing again ends it, as it ends a measured cover.
const (
	snowCoverCm     = 1.0
	snowCoverWindow = 24 * time.Hour
)

// Service owns the online-learning loop for the PV twin. It samples
// measured PV telemetry once per SampleInterval, pulls the matching
// clear-sky + cloud values for that instant, and runs one RLS update.
// The model is persisted to state every PersistEvery samples.
type Service struct {
	Store    *state.Store
	Tele     *telemetry.Store
	ClearSky ClearSkyFunc
	Cloud    CloudFunc
	// Snow, when set, is forecast snowfall at the site.
	Snow           SnowFunc
	SampleInterval time.Duration
	PersistEvery   int64 // samples between SQLite writes
	// CurtailmentActive must include commands awaiting release confirmation.
	// Curtailed production is not available PV and cannot train the model.
	CurtailmentActive func() bool
	forecastOptions   telemetry.ForecastOptions
	siteMeter         string

	mu         sync.RWMutex
	model      *Model
	generation uint64     // invalidates samples read before a site reset
	persistMu  sync.Mutex // serialises SQLite writes so a stale persist can't clobber a Reset

	// Residuals captures (predicted_at_t, actual_at_t) pairs to compute a
	// short-horizon additive correction the MPC applies on top of the
	// structural prediction. See residual.go for the math + gates. Lives
	// for the lifetime of the Service; cleared by Reset().
	Residuals *ResidualBuffer

	stop chan struct{}
	done chan struct{}
}

// NewService constructs the service. If model state exists in the DB,
// it's restored; otherwise a fresh prior is initialized using ratedW.
func NewService(st *state.Store, tel *telemetry.Store, cs ClearSkyFunc, cf CloudFunc, ratedW float64) *Service {
	if !finite(ratedW) || ratedW < 0 || ratedW > maxLearningW {
		ratedW = 0
	}
	s := &Service{
		Store:          st,
		Tele:           tel,
		ClearSky:       cs,
		Cloud:          cf,
		SampleInterval: 60 * time.Second,
		PersistEvery:   10,
		Residuals:      NewResidualBuffer(),
		stop:           make(chan struct{}),
		done:           make(chan struct{}),
	}
	if st != nil {
		if js, ok := st.LoadConfig(stateKey); ok && js != "" {
			var m Model
			res := modelstate.Unwrap(js, FeatureHash(), &m)
			reason := res.Reason
			if res.OK() && m.Forgetting <= 0 {
				// No forgetting factor means no usable RLS state, whatever
				// the envelope says. Kept as a second net below the hash.
				reason = "no forgetting factor"
			}
			if reason != "" {
				// Info, not Warn: a cold start is the designed response to
				// state we cannot vouch for. Both hashes let an operator
				// tell "the features changed under me" from "the file is
				// damaged" without a debugger.
				slog.Info("pvmodel: discarding learned state, cold starting",
					"reason", reason,
					"stored_hash", res.StoredHash,
					"current_hash", FeatureHash())
			} else {
				m.RatedW = ratedW // config may have changed rated value
				// Migrate pre-#134 persisted models: Beta[0] was a free
				// intercept that drifted during training and leaked into
				// night predictions. Features() now holds x[0]=0, making
				// the slot a dead coefficient — zero it on load so any
				// drifted value doesn't linger until the first Update()
				// self-heal kicks in.
				m.Beta[0] = 0
				s.model = &m
				slog.Info("pvmodel restored",
					"samples", m.Samples, "mae_w", m.MAE, "quality", m.Quality())
			}
		}
	}
	if s.model == nil {
		s.model = NewModel(ratedW)
	}
	return s
}

// Model returns the current model (safe for reads; copies are cheap).
func (s *Service) Model() Model {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return *s.model
}

// SetRated updates the scale prior without resetting the learned coefficients.
// It is a soft prior; only SetACLimit may impose a hardware boundary.
func (s *Service) SetRated(w float64) {
	if s == nil || !finite(w) || w < 0 || w > maxLearningW {
		return
	}
	s.mu.Lock()
	prev := s.model.RatedW
	s.model.RatedW = w
	s.mu.Unlock()
	if prev != w {
		slog.Info("pvmodel rated updated", "old_w", prev, "new_w", w)
	}
}

// SetACLimit sets a verified inverter AC limit. Zero means unknown.
// A configured DC nameplate or inferred rating must never be passed here.
func (s *Service) SetACLimit(w float64) {
	if s == nil || !finite(w) || w < 0 || w > maxLearningW {
		return
	}
	s.mu.Lock()
	s.model.ACLimitW = w
	s.mu.Unlock()
}

func (s *Service) SetForecastOptions(options telemetry.ForecastOptions) {
	if s == nil {
		return
	}
	options.ExpectedFlows = append([]telemetry.ForecastFlow(nil), options.ExpectedFlows...)
	s.mu.Lock()
	s.forecastOptions = options
	s.generation++ // an in-flight sample may have used the previous identity gate
	s.mu.Unlock()
}

// Reconfigure replaces the site function and binds the model to its config
// revision in the same persisted JSON. A changed or previously absent revision
// clears learned state. Without a revision it always resets. A sampler that
// read old inputs cannot train the new model. Set any new rating first.
func (s *Service) Reconfigure(clearSky ClearSkyFunc, revision ...string) {
	if s == nil || clearSky == nil {
		return
	}
	s.mu.Lock()
	s.ClearSky = clearSky
	if len(revision) == 0 || revision[0] == "" || revision[0] != s.model.ConfigRevision {
		s.resetLocked()
	} else {
		s.generation++
	}
	if len(revision) > 0 {
		s.model.ConfigRevision = revision[0]
	}
	s.mu.Unlock()
	s.persist()
}

// PredictStructural returns the RLS-driven prediction WITHOUT the
// now-anchor live-telemetry correction. This is the surface the MPC and
// residual-buffer sampler consume: the residual buffer measures and
// corrects exactly the same structural-vs-live bias the now-anchor
// would otherwise apply, so layering both produces a double-correction
// bug (PR #381 follow-up). Keep `Predict` (anchored) for any path that
// wants the live-blended prediction (UI overlays, dispatch "now" gate).
func (s *Service) PredictStructural(t time.Time, cloudPct float64) float64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	clearSky, m := s.ClearSky, *s.model
	s.mu.RUnlock()
	if clearSky == nil || s.snowCovers(m, t) {
		return 0
	}
	return m.Predict(clearSky(t), cloudPct, t)
}

// snowCovers says whether forecast snow lies on the panels at t: enough of
// it within snowCoverWindow before t, falling after they last produced.
func (s *Service) snowCovers(m Model, t time.Time) bool {
	if s.Snow == nil {
		return false
	}
	return snowCovered(m, s.Snow(t.Add(-snowCoverWindow), t), t)
}

// Predict is the main integration point for the UI + dispatch live-reading
// path: it returns the twin's prediction with the live-telemetry "now
// anchor" folded in. The MPC and the residual-buffer sampler should use
// PredictStructural instead — see that method's doc for why.
//
// Near-future predictions are anchored to live telemetry: if the model's
// "what PV should be doing right now" disagrees with what PV IS doing
// right now, a multiplicative correction is applied to the base
// prediction and decayed linearly over NowAnchorHorizon so the
// correction fades as the prediction reaches further into the future
// (weather shifts blur the correction). See applyNowAnchor for the math.
//
// This guards against systematically-wrong forecasts (met.no predicts
// cloudy, sky is clear) while the structural model learns more slowly.
func (s *Service) Predict(t time.Time, cloudPct float64) float64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	clearSky, m := s.ClearSky, *s.model
	s.mu.RUnlock()
	if clearSky == nil {
		return 0
	}
	if s.snowCovers(m, t) {
		return 0
	}
	basePred := m.Predict(clearSky(t), cloudPct, t)
	rated := m.ACLimitW

	actualNow, ok := s.liveActualPV()
	if !ok {
		return basePred
	}
	now := time.Now()
	cloudNow := 50.0
	if s.Cloud != nil {
		if v, ok := s.Cloud(now); ok {
			cloudNow = v
		}
	}
	priorNow := m.Predict(clearSky(now), cloudNow, now)

	anchored := applyNowAnchor(basePred, priorNow, actualNow, t.Sub(now))
	if rated > 0 && anchored > rated {
		anchored = rated
	}
	return anchored
}

// NowAnchorHorizon is how far into the future the "reality vs model"
// correction from applyNowAnchor is trusted. At t=now the correction
// is applied in full; at t=now+NowAnchorHorizon it fades to zero so
// the base model (which reflects what we've learned about this site's
// diurnal + cloud pattern) takes over for longer-horizon decisions.
//
// 2 hours is a compromise: long enough to cover the MPC's near-term
// dispatch decisions (the current + next slot), short enough that a
// weather front rolling in at t=now doesn't distort the full-day plan.
const NowAnchorHorizon = 2 * time.Hour

// NowAnchorClamp bounds the multiplicative correction to [1/x, x] so
// a momentary inverter restart (actualNow ~ 0) or sensor spike can't
// slash or explode the prediction. The asymmetric tolerance comes from
// the outlier rejection in model.Update — the upward cap (5×) matches
// the rated-power sanity envelope, the downward floor (1/5 = 0.2) keeps
// predictions sane when a fleeting 0 W reading sneaks through.
const NowAnchorClamp = 5.0

// applyNowAnchor returns basePred multiplied by a decayed (actual/prior)
// correction. Pure function — no I/O. All guards live here so the
// caller stays simple and tests can exercise every edge case without
// wiring a telemetry store.
//
//	basePred : model.Predict(t, cloudPct_t)           — in W
//	priorNow : model.Predict(now, cloudPct_now)       — in W
//	actualNow: summed live PV telemetry right now     — in W (≥ 0)
//	dt       : t − now (signed)
//
// Rules:
//   - dt > NowAnchorHorizon → no correction (return basePred).
//   - dt < 0 → treated as 0 (slot already started; full correction).
//     This also tolerates the microsecond drift between the caller's
//     time.Now() and the one we read inside Predict.
//   - priorNow < 50 W → no correction (night / near-night, ratio meaningless).
//   - actualNow < 50 W → no correction (driver outage or near-night).
//   - correction = actualNow / priorNow, clamped to [1/NowAnchorClamp, NowAnchorClamp].
//   - decay = 1 − dt/NowAnchorHorizon, clamped to [0, 1].
//   - result = basePred × (1 + (correction − 1) × decay), floored at 0.
func applyNowAnchor(basePred, priorNow, actualNow float64, dt time.Duration) float64 {
	if basePred < 0 {
		basePred = 0
	}
	dtS := dt.Seconds()
	horS := NowAnchorHorizon.Seconds()
	if dtS > horS {
		return basePred
	}
	if dtS < 0 {
		dtS = 0
	}
	if priorNow < 50 || actualNow < 50 {
		return basePred
	}
	correction := actualNow / priorNow
	if correction > NowAnchorClamp {
		correction = NowAnchorClamp
	}
	if correction < 1.0/NowAnchorClamp {
		correction = 1.0 / NowAnchorClamp
	}
	decay := 1.0 - dtS/horS
	if decay < 0 {
		decay = 0
	}
	if decay > 1 {
		decay = 1
	}
	anchored := basePred * (1 + (correction-1)*decay)
	if anchored < 0 {
		anchored = 0
	}
	return anchored
}

// liveActualPV returns fresh raw generation across all expected PV flows.
// Healthy zero is valid; missing, stale and actively curtailed data are not.
func (s *Service) liveActualPV() (float64, bool) {
	return s.liveActualPVAt(time.Now())
}

func (s *Service) liveActualPVAt(now time.Time) (float64, bool) {
	pvW, _, valid := s.livePVMeasurementAt(now)
	return pvW, valid
}

func (s *Service) livePVMeasurementAt(now time.Time) (float64, time.Time, bool) {
	if s.Tele == nil || (s.CurtailmentActive != nil && s.CurtailmentActive()) {
		return 0, time.Time{}, false
	}
	s.mu.RLock()
	options := s.forecastOptions
	s.mu.RUnlock()
	m := s.Tele.ForecastMeasurement(now, "", options)
	return -m.PVW, m.PVEarliest, m.PVValid
}

// PredictNow returns the twin's prediction for right now using the
// latest cloud cover from the forecast cache. Used by the UI to
// overlay predicted vs actual PV on the live chart.
func (s *Service) PredictNow() float64 {
	if s == nil {
		return 0
	}
	now := time.Now()
	cloud := 50.0
	if s.Cloud != nil {
		if v, ok := s.Cloud(now); ok {
			cloud = v
		}
	}
	return s.Predict(now, cloud)
}

// Start begins the online-learning loop. Safe to call multiple times.
func (s *Service) Start(ctx context.Context) {
	if s == nil {
		return
	}
	go s.loop(ctx)
}

// Stop terminates the learner + flushes a final persist.
func (s *Service) Stop() {
	if s == nil {
		return
	}
	close(s.stop)
	<-s.done
}

func (s *Service) loop(ctx context.Context) {
	defer close(s.done)
	t := time.NewTicker(s.SampleInterval)
	defer t.Stop()
	// Initial sample so we don't wait a full interval.
	s.sample()
	for {
		select {
		case <-s.stop:
			s.persist()
			return
		case <-ctx.Done():
			s.persist()
			return
		case <-t.C:
			s.sample()
		}
	}
}

// SetSiteMeter names the site meter. A silent inverter counts toward
// covered panels only while that meter reads and the site does not export.
func (s *Service) SetSiteMeter(driver string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.siteMeter = driver
	s.mu.Unlock()
}

// observeSilent counts a silent inverter in daylight as one that gives
// nothing, toward covered panels: many inverters stop answering when snow
// leaves them without power. It never trains the model. A site that exports
// has PV producing, and a link lost then says nothing.
func (s *Service) observeSilent(now time.Time, cs, cloud float64, generation uint64) {
	if s.Tele == nil || (s.CurtailmentActive != nil && s.CurtailmentActive()) {
		return
	}
	s.mu.RLock()
	options, meter := s.forecastOptions, s.siteMeter
	s.mu.RUnlock()
	if meter == "" {
		return
	}
	m := s.Tele.ForecastMeasurement(now, meter, options)
	silent := false
	for _, prefix := range []string{"offline:", "stale:", "missing:"} {
		silent = silent || strings.HasPrefix(m.PVReason, prefix)
	}
	if !silent || !m.Known[telemetry.DerMeter] || m.GridW < 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != s.generation {
		return
	}
	s.model.observeCover(cs, cloud, now, 0)
}

// sample reads current PV telemetry, pulls current clear-sky + cloud,
// and runs one RLS update.
func (s *Service) sample() {
	s.sampleAt(time.Now())
}

func (s *Service) sampleAt(now time.Time) {
	s.mu.RLock()
	clearSky, generation, learningStartedMS := s.ClearSky, s.generation, s.model.LearningStartedMS
	s.mu.RUnlock()
	if clearSky == nil {
		return
	}
	cs := clearSky(now)
	if !finite(cs) || cs < 50 || cs > 2000 {
		slog.Debug("pvmodel: skip (night)", "cs", cs)
		return // night / near-night — no signal
	}
	cloud, cloudOK := 0.0, false
	if s.Cloud != nil {
		if v, ok := s.Cloud(now); ok && finite(v) && v >= 0 && v <= 100 {
			cloud, cloudOK = v, true
		}
	}
	// Aggregate PV across all drivers. PV telemetry is stored as
	// site-sign (negative = generating), so flip to positive.
	pvW, earliest, valid := s.livePVMeasurementAt(now)
	if !valid {
		if cloudOK {
			s.observeSilent(now, cs, cloud, generation)
		}
		return
	}
	if learningStartedMS > 0 && earliest.UnixMilli() < learningStartedMS {
		return
	}

	// Capture (predicted_at_now, actual_at_now) for the residual buffer
	// BEFORE running the RLS update — otherwise the model's prediction
	// already incorporates the sample we're about to use as ground
	// truth, and the residual collapses to ~0. Predict against the
	// structural model only (no now-anchor) since the residual layer
	// is correcting that structural output. The Residuals buffer
	// itself applies the gates / fade / variance check.
	s.mu.Lock()
	if generation != s.generation {
		s.mu.Unlock()
		return
	}
	predicted := s.model.Predict(cs, cloud, now)
	updated := false
	if cloudOK {
		updated = s.model.Update(cs, cloud, now, pvW)
	}
	samples := s.model.Samples
	mae := s.model.MAE
	if s.Residuals != nil && cloudOK {
		s.Residuals.Add(now, predicted, pvW)
	}
	s.mu.Unlock()

	slog.Info("pvmodel: sample", "cs_wm2", cs, "cloud_pct", cloud, "pv_w", pvW, "samples", samples, "mae_w", mae, "updated", updated)

	if updated && s.PersistEvery > 0 && samples%s.PersistEvery == 0 {
		s.persist()
	}
}

func (s *Service) persist() error {
	// Serialise the entire marshal+save so a sample-loop persist that
	// started before a Reset cannot finish after Reset's persist and
	// clobber the clean state with stale coefficients.
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.persistLocked()
}

// persistLocked writes one snapshot while persistMu is held.
func (s *Service) persistLocked() error {
	if s.Store == nil {
		return nil
	}
	s.mu.RLock()
	js, err := modelstate.Wrap(FeatureHash(), s.model)
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	if err := s.Store.SaveConfig(stateKey, string(js)); err != nil {
		slog.Warn("pvmodel persist", "err", err)
		return err
	}
	return nil
}

// Reset clears the model to a fresh prior (useful after a system change
// — new panels, cleaning, etc.). Also clears the residual buffer so a
// stale set of "old-model" residuals doesn't bias the fresh prior's
// predictions during the cold-start blend.
func (s *Service) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.resetLocked()
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		slog.Warn("pvmodel persist", "err", err)
	}
}

func (s *Service) resetLocked() {
	rated := s.model.RatedW
	ac := s.model.ACLimitW
	revision := s.model.ConfigRevision
	learningStartedMS := s.model.LearningStartedMS
	s.model = NewModel(rated)
	s.model.ACLimitW = ac
	s.model.ConfigRevision = revision
	s.model.LearningStartedMS = learningStartedMS
	s.Residuals = NewResidualBuffer()
	s.generation++
}

// RestartLearning starts a new learned-model epoch. A replay of the same or an
// older cutoff only persists the current state, so a boot-time retry repairs a
// failed write without erasing samples learned after the reset.
func (s *Service) RestartLearning(at time.Time) error {
	if s == nil {
		return nil
	}
	startedMS := at.UnixMilli()
	if at.IsZero() || startedMS <= 0 {
		return fmt.Errorf("pvmodel learning cutoff must be after the Unix epoch")
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if startedMS > s.model.LearningStartedMS {
		s.resetLocked()
		s.model.LearningStartedMS = startedMS
	}
	s.mu.Unlock()
	return s.persistLocked()
}

// LearningStartedMS returns the current learned-model epoch cutoff.
func (s *Service) LearningStartedMS() int64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.model.LearningStartedMS
}

// ResidualCorrect is the integration point for the MPC. Returns the
// additive correction (W) to apply to a base prediction targeting
// tTarget, computed at wall time `now`. Returns 0 when residuals are
// unavailable, insufficient, or noise-dominated. See ResidualBuffer.Correct.
//
// Sign convention: this returns generation-positive W (same as the
// underlying pvmodel.Predict). Callers consuming site-sign PV (e.g.
// mpc.buildSlots which negates) should match the sign at their boundary.
func (s *Service) ResidualCorrect(now, tTarget time.Time, basePrediction float64) float64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	residuals := s.Residuals
	s.mu.RUnlock()
	return residuals.Correct(now, tTarget, basePrediction)
}

// ResidualDiagSnapshot returns the current residual-buffer state for
// /api/pvmodel diagnostics. Zero-valued when the buffer is empty.
func (s *Service) ResidualDiagSnapshot() ResidualDiag {
	if s == nil {
		return ResidualDiag{WindowMinutes: int(ResidualBufferWindow.Minutes())}
	}
	s.mu.RLock()
	residuals := s.Residuals
	s.mu.RUnlock()
	return residuals.Diag(time.Now())
}

// ResidualStdW returns the std (W) of recent PV-prediction residuals — the
// live PV forecast-error magnitude. The MPC uses it as σ for downside-PV
// safety planning (forecast − k·σ). 0 when there's no error history yet
// (no hedge until the twin has learned how wrong it tends to be).
func (s *Service) ResidualStdW() float64 {
	return s.ResidualDiagSnapshot().StdW
}

// RelativeUncertainty returns the twin's learned relative forecast error
// (0..1): mean |error| as a share of the prediction it belongs to. The MPC
// uses it to size each slot's downside against that slot's own expected
// generation, so the hedge is large on a variable cloudy day and vanishes at
// night and on a clear one. 0 means the twin has not learned it yet — the
// planner then keeps the flat k·σ haircut.
func (s *Service) RelativeUncertainty() float64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.model == nil {
		return 0
	}
	return s.model.RelMAE
}
