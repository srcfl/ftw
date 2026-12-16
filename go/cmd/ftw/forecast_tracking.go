package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/srcfl/ftw/go/internal/forecast"
	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/pvmodel"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
	sqlite "modernc.org/sqlite/lib"
)

type forecastSite struct {
	IdentityPending       bool
	WeatherSinceMS        int64
	LearningRevision      string
	Revision              string
	SiteID                string
	Meter                 string
	Latitude, Longitude   float64
	HasLocation           bool
	HasPVScale            bool
	Timezone              string
	Options               telemetry.ForecastOptions
	HistoryOptions        telemetry.ForecastOptions // chart and site energy; outside every revision
	HistorySun            historySun                // where unknown PV reads as 0 W after sunset; outside every revision
	PVLearningStartedMS   int64
	LoadLearningStartedMS int64
}

// forecastCandidate is a host adapter around the compiled model. State is
// captured at forecast origin; later observations cannot alter that request.
type forecastCandidate interface {
	Snapshot() json.RawMessage
	Update(context.Context, forecastSite, forecasting.Observation, *state.ForecastPoint, bool) error
	Predict(context.Context, forecastSite, forecasting.Issue, json.RawMessage, map[int64]bool) (forecasting.Issue, error)
	Close() error
}

type forecastJob struct {
	issue forecasting.Issue
}

type forecastTracker struct {
	refreshIdentity      func()
	configMu             *sync.RWMutex
	store                *state.Store
	tele                 *telemetry.Store
	pv                   *pvmodel.Service
	load                 *loadmodel.Service
	site                 func() forecastSite
	away                 func(time.Time) bool
	curtailed            func(time.Time) bool
	candidate            forecastCandidate
	queue                chan forecastJob
	scoreWake            chan struct{}
	cancel               context.CancelFunc
	wg                   sync.WaitGroup
	mu                   sync.RWMutex
	errors               []forecasting.ErrorSample
	observations         []forecasting.Observation
	lastRevision         string
	pvAccumulator        telemetry.ForecastAccumulator
	pendingPV            map[int64]forecasting.Observation // PV quarters waiting for their household decision
	loadNextMS           int64                             // first quarter whose household load is undecided
	stopped              bool
	clock                func() time.Time
	learningMu           sync.RWMutex
	learningPeriods      forecastLearningPeriods
	learningErrors       map[string]error
	requestReplan        func(string)
	pendingObservations  []forecastObservationJob // owned by runObservations
	observationError     string                   // guarded by mu
	observationOverflow  bool
	observationDrops     uint64
	observationCheckedMS int64
	observationPVValid   bool
	// pvValidSinceMS is when PV last became valid and uncurtailed; 0 while it
	// is not. Measured PV feeds the plan only once it has held for a full window.
	pvValidSinceMS       int64
	observationLoadValid bool
	issueArchiveError    bool
	sourceChoice         forecastSourceChoice // guarded by mu
	// plannedUnconfirmed is set while the last inputs the planner got were
	// captured before the hardware proved its identity. Guarded by mu.
	plannedUnconfirmed bool

	learningRecoveryChecked string // guarded by learningMu; physical learning identity
	learningRecoveryAfterMS int64  // a pre-sync clock retries when archived evidence becomes available
}

func (f *forecastTracker) Start(ctx context.Context) error {
	initCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	err := f.store.InitForecastArchive(initCtx)
	cancel()
	if err != nil {
		return err
	}
	if err := f.restoreLearning(ctx); err != nil {
		return err
	}
	f.queue = make(chan forecastJob, 8)
	f.scoreWake = make(chan struct{}, 1)
	workerCtx, stop := context.WithCancel(ctx)
	f.cancel = stop
	f.wg.Add(3)
	go func() { defer f.wg.Done(); f.run(workerCtx) }()
	go func() { defer f.wg.Done(); f.runScoring(workerCtx) }()
	go func() { defer f.wg.Done(); f.runObservations(workerCtx) }()
	return nil
}
func (f *forecastTracker) Stop() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	if f.cancel != nil {
		f.cancel()
	}
	f.wg.Wait()
	if f.candidate != nil {
		_ = f.candidate.Close()
	}
}

func (f *forecastTracker) now() time.Time {
	if f.clock != nil {
		return f.clock().UTC()
	}
	return time.Now().UTC()
}

func (f *forecastTracker) run(ctx context.Context) {
	var pending *forecastJob
	defer func() {
		f.mu.Lock()
		f.stopped = true
		f.mu.Unlock()
		// Finish archiving the already issued primary and shadow together under
		// a fresh bounded context. Their frozen inputs cannot be recreated.
		drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		save := func(job forecastJob) {
			if err := saveForecastIssueWithRetry(drainCtx, job.issue, f.store.SaveForecastIssue); err != nil {
				slog.Warn("forecast archive: shutdown issue unavailable", "id", job.issue.ID, "err", err)
			}
		}
		if pending != nil {
			save(*pending)
		}
		for {
			select {
			case job := <-f.queue:
				save(job)
			default:
				return
			}
		}
	}()
	f.refreshEvidence(ctx, f.now())
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-f.queue:
			pending = &job
			err := saveForecastIssueWithRetry(ctx, job.issue, f.store.SaveForecastIssue)
			f.mu.Lock()
			f.issueArchiveError = err != nil
			f.mu.Unlock()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				pending = nil
				slog.Warn("forecast archive: issue not saved", "id", job.issue.ID, "err", err)
				continue
			}
			pending = nil
		}
	}
}

func saveForecastIssueWithRetry(ctx context.Context, issue forecasting.Issue, save func(context.Context, forecasting.Issue) error) error {
	const attempts = 3
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Allow SQLite's five-second busy wait to finish. This worker is outside
		// the planner, and its queue and retry count stay bounded.
		writeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		err := save(writeCtx, issue)
		writeErr := writeCtx.Err()
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// database/sql may report a rolled-back transaction after the deadline.
		if writeErr != nil {
			err = errors.Join(err, writeErr)
		}
		if attempt == attempts || !forecastArchiveRetryable(err) {
			return fmt.Errorf("save forecast issue after %d attempt(s): %w", attempt, err)
		}
		slog.Warn("forecast archive: retrying issue", "id", issue.ID, "attempt", attempt+1, "err", err)
		wait := time.NewTimer(time.Duration(attempt) * 250 * time.Millisecond)
		select {
		case <-ctx.Done():
			wait.Stop()
			return ctx.Err()
		case <-wait.C:
		}
	}
}

func forecastArchiveRetryable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var code interface{ Code() int }
	if errors.As(err, &code) {
		// Extended SQLite result codes retain the primary code in the low byte.
		return code.Code()&0xff == sqlite.SQLITE_BUSY || code.Code()&0xff == sqlite.SQLITE_LOCKED
	}
	return false
}

// replanOnceConfirmed replaces a plan made before the hardware proved its
// identity. That plan has no solar forecast and no learned house load, and
// the next scheduled plan can be 15 minutes away.
func (f *forecastTracker) replanOnceConfirmed() {
	f.mu.Lock()
	unconfirmed := f.plannedUnconfirmed
	f.plannedUnconfirmed = false
	f.mu.Unlock()
	if !unconfirmed {
		return
	}
	f.learningMu.RLock()
	replan := f.requestReplan
	f.learningMu.RUnlock()
	if replan != nil {
		replan("site_identity_confirmed")
	}
}

func (f *forecastTracker) observe(ctx context.Context) {
	if f.refreshIdentity != nil {
		f.refreshIdentity()
	}
	f.reconcileLearning(ctx)
	if f.configMu != nil {
		f.configMu.RLock()
	}
	site := f.site()
	if site.IdentityPending {
		if f.configMu != nil {
			f.configMu.RUnlock()
		}
		f.pvAccumulator = telemetry.ForecastAccumulator{}
		f.pendingPV, f.loadNextMS = nil, 0
		f.lastRevision = ""
		return
	}

	// A delayed tick only wakes the observer. Capture time under the telemetry
	// lock so fresh polls are not compared with an old scheduled timestamp.
	r := f.tele.ForecastMeasurementNow(site.Meter, site.Options)
	now := r.At.UTC()
	if f.configMu != nil {
		f.configMu.RUnlock()
	}
	f.replanOnceConfirmed()
	if f.curtailed != nil && f.curtailed(now) {
		r.PVValid = false
		r.PVReason = "curtailed"
	}
	f.mu.Lock()
	f.observationCheckedMS = now.UnixMilli()
	f.observationPVValid, f.observationLoadValid = r.PVValid, r.Valid
	f.notePVValidLocked(r.PVValid, f.observationCheckedMS)
	f.mu.Unlock()
	var jobs []forecastObservationJob
	for _, o := range f.observationIntervals(ctx, r, site, now) {
		job := forecastObservationJob{observation: o, site: site, away: f.away != nil && f.away(time.UnixMilli(o.StartMS))}
		rows, _ := f.store.LoadForecasts(o.StartMS-time.Hour.Milliseconds(), o.EndMS)
		if weather := forecastRow(usableTrackingWeather(rows, o.AvailableAtMS), o.StartMS, o.AvailableAtMS); weather != nil && weather.FetchedAtMs >= site.WeatherSinceMS {
			frozen := *weather
			job.weather = &frozen
		}
		jobs = append(jobs, job)
	}
	// A slow disk must not make draining a backlog postpone measurement capture.
	flushCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	f.acceptObservations(flushCtx, jobs, f.flushObservations)
}

// notePVValidLocked tracks how long measured PV has been usable. f.mu is held.
func (f *forecastTracker) notePVValidLocked(valid bool, nowMS int64) {
	switch {
	case !valid:
		f.pvValidSinceMS = 0
	case f.pvValidSinceMS == 0:
		f.pvValidSinceMS = nowMS
	}
}

// pvNowcastMaxObservationAge is how old the last validity check may be when a
// plan uses measured PV. The observer runs every 10 s.
const pvNowcastMaxObservationAge = 30 * time.Second

// maxHouseholdDecisionWait bounds how long a PV quarter waits for history to
// close the same quarter. Past it, PV goes alone and that load is given up.
const maxHouseholdDecisionWait = 2 * time.Minute

// observationIntervals keeps the two measurement claims independent. Unknown
// battery power invalidates household load, but cannot erase valid PV evidence.
// Household load comes from closed history intervals, the evidence behind
// daily Home use. Observations are immutable, so PV waits until history has
// decided its quarter and each quarter is emitted once.
func (f *forecastTracker) observationIntervals(ctx context.Context, r telemetry.ForecastReading, site forecastSite, now time.Time) []forecasting.Observation {
	const quarter = int64(15 * time.Minute / time.Millisecond)
	nowMS := now.UnixMilli()
	if site.Revision != f.lastRevision || f.loadNextMS == 0 {
		// Start at the next whole quarter: one observed under an earlier
		// revision, or before this process, never becomes a label.
		f.pvAccumulator = telemetry.ForecastAccumulator{}
		f.pendingPV = map[int64]forecasting.Observation{}
		f.loadNextMS = (nowMS + quarter - 1) / quarter * quarter
		f.lastRevision = site.Revision
	}
	pv := r
	pv.Valid = r.PVValid
	pv.HouseholdW = 0
	pv.Latest = r.PVLatest
	for _, v := range f.pvAccumulator.Observe(pv) {
		if v.End.UnixMilli() <= f.loadNextMS {
			continue // its quarter is decided and may already be archived
		}
		key := v.Start.UnixMilli()
		f.pendingPV[key] = forecasting.Observation{StartMS: key, EndMS: v.End.UnixMilli(), Quality: "complete_pv_v1", ConfigVersion: site.Revision, PVW: math.Max(0, -v.PVW), PVKnown: v.PVValid}
	}
	byStart := map[int64]forecasting.Observation{}
	if f.store != nil {
		loads, closed, err := f.store.HouseholdIntervals(ctx, f.loadNextMS, nowMS, quarter)
		if err != nil {
			slog.Warn("forecast: household intervals unavailable", "err", err)
		}
		for _, v := range loads {
			byStart[v.StartMS] = forecasting.Observation{StartMS: v.StartMS, EndMS: v.EndMS, LoadW: v.LoadW, LoadKnown: true, Quality: state.HouseholdIntervalQuality, ConfigVersion: site.Revision}
		}
		f.loadNextMS = max(f.loadNextMS, closed)
	}
	for key, o := range f.pendingPV {
		if o.EndMS > f.loadNextMS && f.store != nil && nowMS-o.EndMS < maxHouseholdDecisionWait.Milliseconds() {
			continue
		}
		// A released quarter is decided: history cannot add its load later.
		f.loadNextMS = max(f.loadNextMS, o.EndMS)
		if load, ok := byStart[key]; ok {
			load.PVW, load.PVKnown = o.PVW, o.PVKnown
			o = load
		}
		byStart[key] = o
		delete(f.pendingPV, key)
	}
	out := make([]forecasting.Observation, 0, len(byStart))
	for _, o := range byStart {
		o.AvailableAtMS = nowMS
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartMS < out[j].StartMS })
	return out
}

type forecastErrorKey struct {
	Series, Config string
	Start, End     int64
	Lead           int
}

func mergeForecastErrors(dst map[forecastErrorKey]forecasting.ErrorSample, src []forecasting.ErrorSample) {
	for _, e := range src {
		key := forecastErrorKey{e.Series, e.ConfigVersion, e.StartMS, e.EndMS, e.Lead}
		old, ok := dst[key]
		if !ok || e.OriginMS > old.OriginMS || (e.OriginMS == old.OriginMS && (e.IssuedAtMS > old.IssuedAtMS || (e.IssuedAtMS == old.IssuedAtMS && e.IssueID > old.IssueID))) {
			dst[key] = e
		}
	}
}
func forecastErrorValues(m map[forecastErrorKey]forecasting.ErrorSample) []forecasting.ErrorSample {
	out := make([]forecasting.ErrorSample, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.StartMS != b.StartMS {
			return a.StartMS < b.StartMS
		}
		if a.Series != b.Series {
			return a.Series < b.Series
		}
		if a.ConfigVersion != b.ConfigVersion {
			return a.ConfigVersion < b.ConfigVersion
		}
		if a.Lead != b.Lead {
			return a.Lead < b.Lead
		}
		return a.EndMS < b.EndMS
	})
	return out
}

func (f *forecastTracker) refreshEvidence(ctx context.Context, now time.Time) {
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	errors, err := f.store.LoadForecastErrors(readCtx, now.Add(-30*24*time.Hour).UnixMilli(), now.UnixMilli(), true)
	if err != nil {
		slog.Warn("forecast calibration unavailable", "err", err)
		return
	}
	observations, err := f.store.LoadForecastObservations(readCtx, now.Add(-8*24*time.Hour).UnixMilli(), now.UnixMilli())
	if err != nil {
		slog.Warn("forecast baselines unavailable", "err", err)
		return
	}
	f.mu.Lock()
	f.errors = errors
	f.observations = observations
	f.mu.Unlock()
}

func forecastHash(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func forecastRow(rows []state.ForecastPoint, target, origin int64) *state.ForecastPoint {
	for i := range rows {
		r := &rows[i]
		length := r.SlotLenMin
		if length <= 0 {
			length = 60
		}
		if target >= r.SlotTsMs && target < r.SlotTsMs+int64(length)*60000 &&
			r.FetchedAtMs > 0 && r.FetchedAtMs <= origin && origin-r.FetchedAtMs <= mpc.ForecastMaxAge.Milliseconds() {
			return r
		}
	}
	return nil
}

func (f *forecastTracker) Snapshot(_ time.Time, weather []state.ForecastPoint) mpc.ForecastInputs {
	if f.refreshIdentity != nil {
		f.refreshIdentity()
	}
	f.reconcileLearning(context.Background())
	if f.configMu != nil {
		f.configMu.RLock()
		defer f.configMu.RUnlock()
	}
	f.learningMu.RLock()
	defer f.learningMu.RUnlock()
	captureAt := f.now()
	site := f.learningSiteLocked(f.site())
	if site.IdentityPending {
		// Keep persisted learning untouched and unused until the running hardware
		// proves its binding. An explicit empty weather slice prevents fallback to
		// old rows. The house still draws power, so the planner gets the
		// unlearned prior at the configured annual level.
		f.mu.Lock()
		f.plannedUnconfirmed = true
		f.mu.Unlock()
		prior := f.load.PriorModel(site.Timezone)
		return mpc.ForecastInputs{Weather: []state.ForecastPoint{}, Load: prior.PredictNoTemp}
	}
	site.Options.ExpectedFlows = append([]telemetry.ForecastFlow(nil), site.Options.ExpectedFlows...)
	pv := f.pv.ForecastSnapshot()
	load := f.load.Snapshot()
	f.mu.Lock()
	f.plannedUnconfirmed = false
	history := f.errors
	observations := f.observations
	pvValidSinceMS, pvCheckedMS := f.pvValidSinceMS, f.observationCheckedMS
	f.mu.Unlock()
	history, observations = learningEvidence(history, observations, site.PVLearningStartedMS, site.LoadLearningStartedMS)
	candidateState := json.RawMessage(nil)
	if f.candidate != nil {
		candidateState = append(json.RawMessage(nil), f.candidate.Snapshot()...)
	}
	away := make(map[int64]bool)
	start := captureAt.Truncate(15 * time.Minute)
	for i := 0; i < 193; i++ {
		at := start.Add(time.Duration(i) * 15 * time.Minute)
		away[at.UnixMilli()] = f.away != nil && f.away(at)
	}
	frozen := cloneForecastRows(weather)
	if !site.HasPVScale {
		for i := range frozen {
			if frozen[i].Source != "forecast_solar" {
				frozen[i].PVWEstimated = nil
			}
		}
	}
	origin := f.now() // all models, occupancy and weather captured before inference
	frozen = usableTrackingWeather(frozen, origin.UnixMilli())
	if site.WeatherSinceMS > 0 {
		fresh := frozen[:0]
		for _, row := range frozen {
			if row.FetchedAtMs >= site.WeatherSinceMS {
				fresh = append(fresh, row)
			}
		}
		frozen = fresh
	}
	calibrator := forecasting.NewCalibrator(history, site.Revision, origin.UnixMilli())
	riskCalibrator := forecasting.NewCalibrator(riskEvidence(history), site.Revision, origin.UnixMilli())
	choice := chooseForecastSources(history, site.Revision, origin.UnixMilli())
	f.noteSourceChoice(choice)
	pvFn := mpc.PVPredictor(nil)
	if f.pv != nil && site.HasLocation {
		pvFn = func(t time.Time, cloud float64) float64 {
			return pv.Structural(t, forecast.ClearSkyWm2(site.Latitude, site.Longitude, t), cloud)
		}
	}
	loadFn := func(t time.Time) float64 {
		profile := load.ActiveProfile
		if away[t.Truncate(15*time.Minute).UnixMilli()] {
			profile = loadmodel.ProfileAway
		}
		m := load.Profiles[profile]
		temp := math.NaN()
		if row := forecastRow(frozen, t.UnixMilli(), origin.UnixMilli()); row != nil && row.TempC != nil {
			temp = *row.TempC
		}
		return m.Predict(t, temp)
	}
	in := mpc.ForecastInputs{PV: pvFn, PVResidualCorrect: pv.ResidualCorrect, Load: loadFn, Weather: frozen}
	in.PVWeight = func(t time.Time) float64 {
		if !site.HasPVScale {
			return 1
		}
		return mpc.PlannerRadiationWeight * pv.Model.Trust(t)
	}
	// Measured PV anchors the plan only when telemetry has been valid and
	// uncurtailed for the whole window it averages. Curtailed PV is not what
	// the panels could have made, and stale PV is not a measurement.
	if at := origin.UnixMilli(); pvValidSinceMS > 0 && at-pvValidSinceMS >= pvmodel.NowcastWindow.Milliseconds() && at-pvCheckedMS <= pvNowcastMaxObservationAge.Milliseconds() {
		if measuredW, ok := pv.MeasuredNowW(origin); ok {
			in.PVNowcast = func(inflightW, forecastW float64, dt time.Duration) float64 {
				return pvmodel.NowcastW(measuredW, inflightW, forecastW, dt)
			}
		}
	}
	models := []forecasting.ModelState{}
	latest := int64(0)
	if f.pv != nil {
		data, _ := json.Marshal(struct {
			Model     pvmodel.Model                 `json:"model"`
			Residuals []pvmodel.ResidualObservation `json:"residuals"`
		}{pv.Model, pv.Residuals})
		updated := int64(0)
		quality := "cold_start"
		if !pv.LatestInput.IsZero() {
			updated = pv.LatestInput.UnixMilli()
			quality = forecasting.ModelQualityWarm
		}
		models = append(models, forecasting.ModelState{Name: "legacy_pv", Version: pv.Revision, UpdatedAtMS: updated, Quality: quality, State: data})
		latest = max(latest, updated)
	}
	for _, profile := range loadmodel.Profiles() {
		m, ok := load.Profiles[profile]
		if !ok {
			continue
		}
		data, _ := json.Marshal(m)
		quality := "cold_start"
		if m.LastMs > 0 {
			quality = forecasting.ModelQualityWarm
		}
		models = append(models, forecasting.ModelState{Name: "legacy_load_" + string(profile), Version: forecastHash(m),
			UpdatedAtMS: m.LastMs, Quality: quality, State: data})
		latest = max(latest, m.LastMs)
	}
	for _, r := range frozen {
		if r.FetchedAtMs <= origin.UnixMilli() {
			latest = max(latest, r.FetchedAtMs)
		}
	}
	for _, o := range observations {
		if o.ConfigVersion == site.Revision && o.AvailableAtMS <= origin.UnixMilli() {
			latest = max(latest, o.AvailableAtMS)
		}
	}
	for _, e := range history {
		if e.ConfigVersion == site.Revision && e.AvailableAtMS <= origin.UnixMilli() {
			latest = max(latest, e.AvailableAtMS)
		}
	}
	makeIssue := func(base []mpc.Slot, issued int64) forecasting.Issue {
		issue := forecasting.Issue{Schema: forecasting.Schema, ID: uuid.NewString(),
			OriginMS: origin.UnixMilli(), IssuedAtMS: max(issued, origin.UnixMilli()), LatestInputMS: latest, ConfigVersion: site.Revision, Site: forecastSiteContext(site), Models: cloneForecastModels(models)}
		for i := 0; i < 193; i++ {
			at := start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli()
			issue.Occupancy = append(issue.Occupancy, forecasting.Occupancy{StartMS: at, EndMS: at + 900000, AvailableAtMS: issue.OriginMS, Home: !away[at]})
			issue.LatestInputMS = max(issue.LatestInputMS, issue.OriginMS)
		}
		for _, r := range frozen {
			if r.FetchedAtMs <= 0 || r.FetchedAtMs > issue.OriginMS {
				continue
			}
			length := r.SlotLenMin
			if length <= 0 {
				length = 60
			}
			var directPV *float64
			if r.Source == "forecast_solar" {
				directPV = r.PVWEstimated
			}
			issue.Weather = append(issue.Weather, forecasting.Weather{StartMS: r.SlotTsMs, EndMS: r.SlotTsMs + int64(length)*60000,
				AvailableAtMS: r.FetchedAtMs, Source: r.Source, GHIWm2: r.SolarWm2, CloudPct: r.CloudCoverPct, TempC: r.TempC, DirectPVW: directPV, EstimatedPVW: r.PVWEstimated})
		}
		issue.Series = append(issue.Series, forecasting.Series{Name: "champion", ModelVersion: forecastModelRevision(models), Points: forecastPoints(base, frozen, site, origin, load)})
		return issue
	}
	candidate := f.candidate
	var legacy []mpc.Slot
	var prediction *forecasting.Issue
	var selected []forecasting.Point
	in.Resolve = func(ctx context.Context, base []mpc.Slot) []mpc.Slot {
		legacy = append([]mpc.Slot(nil), base...)
		issued := makeIssue(base, origin.UnixMilli())
		selected = append([]forecasting.Point(nil), issued.Series[0].Points...)
		for i := range selected {
			selected[i].PVSource, selected[i].LoadSource = "legacy", "legacy"
		}
		prediction = nil
		if candidate == nil {
			return append([]mpc.Slot(nil), base...)
		}
		workCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		out, err := candidate.Predict(workCtx, site, issued, candidateState, away)
		if err == nil {
			err = workCtx.Err()
		}
		if err != nil {
			slog.Debug("primary forecast unavailable; using legacy", "err", err)
			return append([]mpc.Slot(nil), base...)
		}
		// The worker client validates its wire response. The host also binds the
		// completed forecast to this capture before it can alter planner inputs.
		if out.OriginMS != issued.OriginMS || out.ConfigVersion != issued.ConfigVersion || out.LatestInputMS > issued.OriginMS || len(out.Series) != 1 || out.Series[0].Name != "energyplan" {
			slog.Warn("primary forecast binding invalid; using legacy")
			return append([]mpc.Slot(nil), base...)
		}
		applyForecastBandsWith(&out, calibrator)
		if err := out.Validate(); err != nil {
			slog.Warn("primary forecast invalid; using legacy", "err", err)
			return append([]mpc.Slot(nil), base...)
		}
		prediction = &out
		resolved := append([]mpc.Slot(nil), base...)
		byStart := make(map[int64]forecasting.Point, len(out.Series[0].Points))
		for _, point := range out.Series[0].Points {
			byStart[point.StartMS] = point
		}
		for i, slot := range base {
			point, ok := byStart[slot.StartMs]
			if !ok || point.EndMS != slot.StartMs+int64(slot.LenMin)*60000 {
				continue
			}
			if point.StartMS < issued.OriginMS && point.PredictionStartMS != issued.OriginMS {
				continue
			}
			selected[i].PredictionStartMS = point.PredictionStartMS
			// Measured errors keep legacy PV only where legacy has weather for
			// this interval; elsewhere the quality rule decides.
			lead := forecasting.LeadBucket(issued.OriginMS, point.StartMS)
			pvChoice := choice.PV[lead].Source
			if pvChoice == "legacy" && !selected[i].PVKnown {
				pvChoice = ""
			}
			if pvChoice != "legacy" && usablePrimaryForecast(point.PVKnown, point.PVQuality, point.PVW) {
				resolved[i].PVW = -point.PVW
				selected[i].PVW, selected[i].PVKnown, selected[i].PVQuality = point.PVW, true, point.PVQuality
				selected[i].PVSource, selected[i].ModelPV = "energyplan", point.ModelPV
			}
			// Without measured evidence a cold load can still be the worker's
			// generic prior, so the frozen profile and heating prior stay.
			loadChoice := choice.Load[lead].Source
			loadReady := point.LoadQuality != "cold_start" || loadChoice == "energyplan"
			if loadChoice != "legacy" && loadReady && usablePrimaryForecast(point.LoadKnown, point.LoadQuality, point.LoadW) {
				resolved[i].LoadW = point.LoadW
				selected[i].LoadW, selected[i].LoadKnown, selected[i].LoadQuality = point.LoadW, true, point.LoadQuality
				selected[i].LoadSource, selected[i].ModelLoad = "energyplan", point.ModelLoad
			}
		}
		return resolved
	}
	// Calibrate each slot on the errors its own sources made. A Rust
	// prediction does not inherit the old model's residual spread or its
	// training trust threshold, and a source switch keeps its history.
	in.Risk = func(base, planning []mpc.Slot, k float64) {
		if k <= 0 || math.IsNaN(k) || math.IsInf(k, 0) {
			return
		}
		for i, s := range base {
			pvSeries, loadSeries := "legacy_shadow", "legacy_shadow"
			if i < len(selected) {
				pvSeries, loadSeries = forecastSeriesOf(selected[i].PVSource), forecastSeriesOf(selected[i].LoadSource)
			}
			net := s.LoadW + s.PVW
			end := s.StartMs + int64(s.LenMin)*time.Minute.Milliseconds()
			band := riskCalibrator.BandForSiteInterval(forecastMixSeries(pvSeries, loadSeries), "net", forecastSiteContext(site), max(s.StartMs, origin.UnixMilli()), end, net)
			if band.Method == forecasting.BandMethodEmpirical {
				extra := math.Max(0, k*(band.HighW-net))
				pvLoss := math.Min(-s.PVW, extra)
				planning[i].PVW = s.PVW + pvLoss
				planning[i].LoadW = s.LoadW + extra - pvLoss
			} else if i < len(selected) && selected[i].PVSource == "energyplan" {
				loss := .5 * (-s.PVW)
				if evidence := selected[i].ModelPV; evidence != nil {
					loss = math.Max(0, -s.PVW-evidence.LowerW)
				}
				planning[i].PVW = s.PVW + math.Min(-s.PVW, k*loss)
			} else {
				loss := .5 * (-s.PVW)
				if relative := pv.RelativeUncertainty(); relative > 0 {
					loss = relative * (-s.PVW)
				} else if absolute := pv.ResidualStdW(origin); absolute > 0 {
					loss = absolute
				}
				planning[i].PVW = s.PVW + math.Min(-s.PVW, k*loss)
			}
			if band.Method != forecasting.BandMethodEmpirical {
				// Until joint errors can set the margin, cover load upside as
				// well as PV downside. This also works at night and without PV.
				loadBand := riskCalibrator.BandForInterval(loadSeries, "load", max(s.StartMs, origin.UnixMilli()), end, s.LoadW)
				loadLoss := math.Max(0, loadBand.HighW-s.LoadW)
				if loadBand.Method != forecasting.BandMethodEmpirical && i < len(selected) && selected[i].ModelLoad != nil {
					loadLoss = math.Max(loadLoss, selected[i].ModelLoad.UpperW-s.LoadW)
				}
				planning[i].LoadW = s.LoadW + k*loadLoss
			}
		}
	}
	in.Record = func(base, planning []mpc.Slot, recoveredLoad []bool, decisionID string, issued int64) {
		issue := makeIssue(base, issued)
		issue.DecisionID = decisionID
		if prediction != nil {
			issue.Models = append(issue.Models, cloneForecastModels(prediction.Models)...)
			issue.LatestInputMS = max(issue.LatestInputMS, prediction.LatestInputMS)
		}
		version := forecastModelRevision(issue.Models)
		issue.Series[0].ModelVersion = version
		// Core may recover with a prior after the selected model fails. Keep
		// its accepted inputs separate from the raw worker and legacy series.
		selected = recoveredForecastSources(selected, recoveredLoad)
		issue.Series[0].Points = primaryForecastPoints(base, issue.Series[0].Points, selected)
		issue.Series = append(issue.Series, forecasting.Series{Name: "planning", ModelVersion: version,
			Points: primaryForecastPoints(planning, forecastPoints(planning, frozen, site, origin, load), selected)})
		shadow := legacy
		if shadow == nil {
			shadow = base // Compatibility with callers that only archive legacy.
		}
		shadowPoints := forecastPoints(shadow, frozen, site, origin, load)
		for i := range shadowPoints {
			shadowPoints[i].PVSource, shadowPoints[i].LoadSource = "legacy", "legacy"
		}
		issue.Series = append(issue.Series, forecasting.Series{Name: "legacy_shadow", ModelVersion: forecastModelRevision(models), Points: shadowPoints})
		if prediction != nil {
			issue.Series = append(issue.Series, prediction.Series...)
		}
		issue.Series = append(issue.Series, forecastBaselines(base, frozen, observations, site, origin)...)
		applyForecastBandsWith(&issue, calibrator)
		job := forecastJob{issue: issue}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.stopped {
			slog.Warn("forecast archive stopped; issue unavailable for evaluation", "decision_id", decisionID)
			return
		}
		select {
		case f.queue <- job:
		default:
			slog.Warn("forecast archive queue full; issue unavailable for evaluation", "decision_id", decisionID)
		}
	}
	return in
}

func usablePrimaryForecast(known bool, quality string, watts float64) bool {
	return known && (quality == "cold_start" || quality == "learning" || quality == "ready") && watts >= 0 && !math.IsNaN(watts) && !math.IsInf(watts, 0)
}

// A load Core recovered belongs to that recovery, not the model whose raw
// prediction was rejected. Risk adjustments keep the recovered source.
func recoveredForecastSources(selected []forecasting.Point, recoveredLoad []bool) []forecasting.Point {
	out := append([]forecasting.Point(nil), selected...)
	for i, recovered := range recoveredLoad {
		if recovered && i < len(out) {
			out[i].LoadSource, out[i].LoadQuality = "core_recovery", "fallback"
			out[i].ModelLoad = nil
		}
	}
	return out
}

// Preserve the source and quality used for each signal, while recording the
// actual capped or risk-adjusted watts passed through MPC.
func primaryForecastPoints(slots []mpc.Slot, fallback, selected []forecasting.Point) []forecasting.Point {
	for i, slot := range slots {
		fallback[i].PVSource, fallback[i].LoadSource = "legacy", "legacy"
		if i < len(selected) && selected[i].StartMS == slot.StartMs && selected[i].EndMS == slot.StartMs+int64(slot.LenMin)*60000 {
			fallback[i] = selected[i]
		}
		fallback[i].PVW, fallback[i].LoadW = math.Max(0, -slot.PVW), math.Max(0, slot.LoadW)
	}
	return fallback
}

func usableTrackingWeather(rows []state.ForecastPoint, origin int64) []state.ForecastPoint {
	out := make([]state.ForecastPoint, 0, len(rows))
	for _, r := range rows {
		length := r.SlotLenMin
		if length <= 0 {
			length = 60
		}
		if r.Source == "" || r.FetchedAtMs <= 0 || r.FetchedAtMs > origin || origin-r.FetchedAtMs > mpc.ForecastMaxAge.Milliseconds() || length > 60 {
			continue
		}
		if !forecastFinite(r.PVWEstimated) || (r.PVWEstimated != nil && *r.PVWEstimated < 0) {
			r.PVWEstimated = nil
		}
		if !forecastFinite(r.SolarWm2) || (r.SolarWm2 != nil && *r.SolarWm2 < 0) {
			r.SolarWm2 = nil
		}
		if !forecastFinite(r.CloudCoverPct) || (r.CloudCoverPct != nil && (*r.CloudCoverPct < 0 || *r.CloudCoverPct > 100)) {
			r.CloudCoverPct = nil
		}
		if !forecastFinite(r.TempC) {
			r.TempC = nil
		}
		out = append(out, r)
	}
	return out
}

func cloneForecastRows(rows []state.ForecastPoint) []state.ForecastPoint {
	out := append([]state.ForecastPoint(nil), rows...)
	copyNumber := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		copy := *v
		return &copy
	}
	for i := range out {
		r := &out[i]
		r.CloudCoverPct = copyNumber(r.CloudCoverPct)
		r.TempC = copyNumber(r.TempC)
		r.SolarWm2 = copyNumber(r.SolarWm2)
		r.PVWEstimated = copyNumber(r.PVWEstimated)
	}
	return out
}
func cloneForecastModels(models []forecasting.ModelState) []forecasting.ModelState {
	out := append([]forecasting.ModelState(nil), models...)
	for i := range out {
		out[i].State = append(json.RawMessage(nil), out[i].State...)
	}
	return out
}
func forecastModelRevision(models []forecasting.ModelState) string {
	revisions := make(map[string]string, len(models))
	for _, m := range models {
		revisions[m.Name] = m.Version
	}
	return forecastHash(revisions)
}

func forecastFinite(v *float64) bool { return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) }
func forecastPVKnown(row *state.ForecastPoint, site forecastSite) bool {
	if row == nil {
		return false
	}
	if row.Source == "forecast_solar" {
		return forecastFinite(row.PVWEstimated) && *row.PVWEstimated >= 0
	}
	if !site.HasLocation || !site.HasPVScale {
		return false
	}
	return (forecastFinite(row.CloudCoverPct) && *row.CloudCoverPct >= 0 && *row.CloudCoverPct <= 100) || (forecastFinite(row.SolarWm2) && *row.SolarWm2 >= 0)
}
func forecastPoints(slots []mpc.Slot, weather []state.ForecastPoint, site forecastSite, origin time.Time, loads ...loadmodel.Snapshot) []forecasting.Point {
	out := make([]forecasting.Point, 0, len(slots))
	for _, s := range slots {
		row := forecastRow(weather, s.StartMs, origin.UnixMilli())
		known := forecastPVKnown(row, site)
		quality := "pv_input_unknown"
		if known {
			quality = "weather_model"
			if row.Source == "forecast_solar" {
				quality = "weather_direct"
			}
		}
		loadQuality := "cold_start"
		if len(loads) > 0 {
			snap := loads[0]
			m := snap.Profiles[snap.ActiveProfile]
			if m.LastMs > 0 {
				loadQuality = "learning"
				if m.Coverage(time.UnixMilli(s.StartMs)) == 0 {
					loadQuality = "uncovered"
				}
			}
		}
		predictionStart := int64(0)
		if s.StartMs < origin.UnixMilli() && origin.UnixMilli() < s.StartMs+int64(s.LenMin)*60000 {
			predictionStart = origin.UnixMilli()
		}
		out = append(out, forecasting.Point{PredictionStartMS: predictionStart, StartMS: s.StartMs, EndMS: s.StartMs + int64(s.LenMin)*60000,
			PVW: math.Max(0, -s.PVW), LoadW: math.Max(0, s.LoadW), PVKnown: known, LoadKnown: true,
			PVQuality: quality, LoadQuality: loadQuality})
	}
	return out
}

// baselineObservation averages a fully covered source interval by energy.
// It never stretches one quarter's observation across an hour or fills a gap.
func baselineObservation(obs []forecasting.Observation, site forecastSite, start, end, origin int64) (forecasting.Observation, bool) {
	return coverBaseline(indexBaselineObservations(obs, site, origin), start, end, site.Revision)
}
func indexBaselineObservations(obs []forecasting.Observation, site forecastSite, origin int64) map[int64]forecasting.Observation {
	byStart := make(map[int64]forecasting.Observation)
	for _, o := range obs {
		if o.ConfigVersion != site.Revision || o.AvailableAtMS > origin || o.Validate() != nil {
			continue
		}
		if old, ok := byStart[o.StartMS]; !ok || o.EndMS > old.EndMS {
			byStart[o.StartMS] = o
		}
	}
	return byStart
}
func coverBaseline(byStart map[int64]forecasting.Observation, start, end int64, revision string) (forecasting.Observation, bool) {
	out := forecasting.Observation{StartMS: start, EndMS: end, PVKnown: true, LoadKnown: true, ConfigVersion: revision, Quality: "observed_baseline"}
	var pvEnergy, loadEnergy float64
	for cursor := start; cursor < end; {
		o, ok := byStart[cursor]
		if !ok || o.EndMS <= cursor || o.EndMS > end {
			return forecasting.Observation{}, false
		}
		duration := float64(o.EndMS - o.StartMS)
		pvEnergy += o.PVW * duration
		loadEnergy += o.LoadW * duration
		out.PVKnown = out.PVKnown && o.PVKnown
		out.LoadKnown = out.LoadKnown && o.LoadKnown
		out.AvailableAtMS = max(out.AvailableAtMS, o.AvailableAtMS)
		cursor = o.EndMS
	}
	if end <= start {
		return forecasting.Observation{}, false
	}
	out.PVW = pvEnergy / float64(end-start)
	out.LoadW = loadEnergy / float64(end-start)
	return out, true
}
func baselineDayShift(target int64, days int, zone string) (int64, bool) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	return baselineDayShiftAt(target, days, loc)
}
func baselineDayShiftAt(target int64, days int, loc *time.Location) (int64, bool) {
	local := time.UnixMilli(target).In(loc)
	shifted := local.AddDate(0, 0, days)
	// A spring-forward wall hour may not exist on the source day.
	if shifted.Hour() != local.Hour() || shifted.Minute() != local.Minute() {
		return 0, false
	}
	return shifted.UnixMilli(), true
}
func forecastBaselines(slots []mpc.Slot, weather []state.ForecastPoint, obs []forecasting.Observation, site forecastSite, origin time.Time) []forecasting.Series {
	out := []forecasting.Series{}
	index := indexBaselineObservations(obs, site, origin.UnixMilli())
	loc, err := time.LoadLocation(site.Timezone)
	if err != nil {
		loc = time.UTC
	}
	for _, name := range []string{"weather_prior", "previous_day", "previous_week", "persistence"} {
		series := forecasting.Series{Name: name, ModelVersion: "baseline-v2-local-interval"}
		for _, s := range slots {
			p := forecasting.Point{StartMS: s.StartMs, EndMS: s.StartMs + int64(s.LenMin)*60000, PVQuality: "missing", LoadQuality: "missing"}
			if p.StartMS < origin.UnixMilli() && origin.UnixMilli() < p.EndMS {
				p.PredictionStartMS = origin.UnixMilli()
			}
			switch name {
			case "weather_prior":
				if row := forecastRow(weather, p.StartMS, origin.UnixMilli()); forecastPVKnown(row, site) && forecastFinite(row.PVWEstimated) {
					p.PVW = math.Max(0, *row.PVWEstimated)
					p.PVKnown = true
					p.PVQuality = "weather"
				}
				p.LoadW = s.LoadW
				p.LoadKnown = true
				p.LoadQuality = "champion_load"
			default:
				target, valid := p.StartMS, true
				if name == "previous_day" {
					target, valid = baselineDayShiftAt(p.StartMS, -1, loc)
				}
				if name == "previous_week" {
					target, valid = baselineDayShiftAt(p.StartMS, -7, loc)
				}
				length := p.EndMS - p.StartMS
				if name == "persistence" {
					// The most recent complete interval of the same duration is available
					// even if observation delivery lagged the latest quarter boundary.
					target = 0
					for _, o := range obs {
						if o.ConfigVersion == site.Revision && o.AvailableAtMS <= origin.UnixMilli() && o.EndMS <= origin.UnixMilli() && o.EndMS-length > target {
							target = o.EndMS - length
						}
					}
					valid = target > 0
				}
				if valid {
					if o, ok := coverBaseline(index, target, target+length, site.Revision); ok {
						p.PVW, p.LoadW, p.PVKnown, p.LoadKnown = o.PVW, o.LoadW, o.PVKnown, o.LoadKnown
						p.PVQuality, p.LoadQuality = "observed_baseline", "observed_baseline"
					}
				}
			}
			series.Points = append(series.Points, p)
		}
		out = append(out, series)
	}
	return out
}

func applyForecastBandsWith(issue *forecasting.Issue, calibrator *forecasting.Calibrator) {
	for i := range issue.Series {
		s := &issue.Series[i]
		for j := range s.Points {
			p := &s.Points[j]
			start := max(p.StartMS, p.PredictionStartMS)
			p.PVBand = calibrator.BandForSiteInterval(s.Name, "pv", issue.Site, start, p.EndMS, p.PVW)
			p.LoadBand = calibrator.BandForInterval(s.Name, "load", start, p.EndMS, p.LoadW)
			p.NetBand = calibrator.BandForSiteInterval(s.Name, "net", issue.Site, start, p.EndMS, p.LoadW-p.PVW)
		}
	}
}
func applyForecastBands(issue *forecasting.Issue, history []forecasting.ErrorSample) {
	applyForecastBandsWith(issue, forecasting.NewCalibrator(history, issue.ConfigVersion, issue.OriginMS))
}

func forecastSiteContext(site forecastSite) *forecasting.SiteContext {
	if !site.HasLocation {
		site.Latitude, site.Longitude = 0, 0
	}
	if site.SiteID == "" || site.Timezone == "" {
		return nil
	}
	return &forecasting.SiteContext{SiteID: site.SiteID, LearningRevision: rustConfigRevision(site), Timezone: site.Timezone,
		HasLocation: site.HasLocation, Latitude: site.Latitude, Longitude: site.Longitude}
}
