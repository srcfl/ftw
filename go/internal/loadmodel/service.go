package loadmodel

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/modelstate"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// TempFunc returns outdoor temperature (°C) for a given time, (value, ok).
// Same shape as pvmodel.CloudFunc — injected by main.go to decouple this
// package from the forecast module.
type TempFunc func(t time.Time) (float64, bool)

// legacyStateKey was bumped from "loadmodel/state" after HourOfWeek
// switched to UTC coercion. It remains as the one-time migration source
// for the default home profile.
const legacyStateKey = "loadmodel/state_utc"

const (
	stateKeyPrefix  = "loadmodel/state_utc:"
	profileStateKey = "loadmodel/profile"
)

// defaultSampleInterval is how often the service looks for closed intervals.
const defaultSampleInterval = time.Minute

// TrainingInterval is the width of one training label: the household mean
// over a closed quarter-hour of the same source energy as daily Home use.
const TrainingInterval = 15 * time.Minute

// legacyFeatureHash is the fingerprint of the feature space in force when the
// envelope was introduced. State written before then — both the per-profile
// keys and legacyStateKey — carries no fingerprint, but it was fitted against
// exactly this space, so it is still worth restoring, and only while the
// running build still computes that space.
//
// This constant is frozen. The first change to the bucket indexing or the
// heating shape moves FeatureHash() away from it, and unversioned state is
// discarded from then on, which is the whole point. Never update it to match
// a new FeatureHash(): that would re-arm the migration under features the old
// coefficients were never fitted against.
const legacyFeatureHash = "f79385ff0412d66b"

func stateKey(profile Profile) string { return stateKeyPrefix + string(profile) }

// ParseProfile normalizes a user/API supplied load-model profile.
func ParseProfile(v string) (Profile, bool) {
	p := Profile(strings.ToLower(strings.TrimSpace(v)))
	return p, p.valid()
}

// Snapshot is a concurrency-safe copy of the service state.
type Snapshot struct {
	ActiveProfile Profile           `json:"active_profile"`
	Profiles      map[Profile]Model `json:"profiles"`
}

// Service trains the load model online from closed household intervals in
// Store, the same evidence as daily Home use. Mirrors pvmodel.Service so
// operators + future code have one pattern. Tele and the forecast options are
// kept for callers; training no longer reads instantaneous telemetry.
type Service struct {
	Store          *state.Store
	Tele           *telemetry.Store
	SiteMeter      string   // driver name that carries the site's grid meter
	Temp           TempFunc // optional outdoor-temp source (forecast)
	SampleInterval time.Duration
	PersistEvery   int64

	mu                sync.RWMutex
	persistMu         sync.Mutex
	generation        uint64
	active            Profile
	models            map[Profile]*Model
	forecastOptions   telemetry.ForecastOptions
	timezone          string
	nextIntervalMS    int64 // first interval not yet trained; 0 waits for the next whole one
	configuredHeating *float64

	stop chan struct{}
	done chan struct{}
}

// NewService constructs + restores from state if present.
func NewService(st *state.Store, tel *telemetry.Store, siteMeter string, peakW, maxPlausibleW float64) *Service {
	s := &Service{
		Store:          st,
		Tele:           tel,
		SiteMeter:      siteMeter,
		SampleInterval: defaultSampleInterval,
		PersistEvery:   1,
		stop:           make(chan struct{}),
		done:           make(chan struct{}),
		active:         ProfileHome,
		models:         make(map[Profile]*Model),
		timezone:       "UTC",
	}
	for _, profile := range Profiles() {
		s.models[profile] = newProfileModel(peakW, profile)
		s.models[profile].MaxPlausibleW = 0
	}
	if st != nil {
		loadedProfiles := make(map[Profile]bool)
		if v, ok := st.LoadConfig(profileStateKey); ok {
			if profile, valid := ParseProfile(v); valid {
				s.active = profile
			}
		}
		for _, profile := range Profiles() {
			if js, ok := st.LoadConfig(stateKey(profile)); ok && js != "" {
				if m := restoreModel(js, peakW, maxPlausibleW, profile); m != nil {
					s.models[profile] = m
					loadedProfiles[profile] = true
					slog.Info("loadmodel restored",
						"profile", profile, "samples", m.Samples,
						"mae_w", m.MAE, "quality", m.Quality())
				}
			}
		}
		if js, ok := st.LoadConfig(legacyStateKey); ok && js != "" && !loadedProfiles[ProfileHome] {
			// The pre-profile key. It goes through the same restore as every
			// other blob, so the feature fingerprint gates it too: this is
			// the oldest state on any box, and the likeliest to have been
			// fitted against a feature space nobody remembers.
			if m := restoreModel(js, peakW, maxPlausibleW, ProfileHome); m != nil {
				s.models[ProfileHome] = m
				slog.Info("loadmodel migrated legacy state",
					"profile", ProfileHome, "samples", m.Samples,
					"mae_w", m.MAE, "quality", m.Quality())
			}
		}
	}
	if st != nil {
		if zone, ok := st.LoadConfig("loadmodel/timezone"); ok {
			if _, err := time.LoadLocation(zone); err == nil {
				s.timezone = zone
			}
		}
		for _, profile := range Profiles() {
			old := s.models[profile]
			zone := old.Timezone
			if zone == "" {
				zone = "UTC"
			}
			if old.Samples > 0 && zone != s.timezone {
				heating := old.HeatingW_per_degC
				s.models[profile] = freshProfile(old, profile, s.timezone, old.LearningStartedMS, &heating)
			}
			s.models[profile].Timezone = s.timezone
		}
		var latestEpoch int64
		for _, profile := range Profiles() {
			if m := s.models[profile]; m != nil && m.LearningStartedMS > latestEpoch {
				latestEpoch = m.LearningStartedMS
			}
		}
		if latestEpoch > 0 {
			for _, profile := range Profiles() {
				old := s.models[profile]
				if old != nil && old.LearningStartedMS < latestEpoch {
					s.models[profile] = freshProfile(old, profile, s.timezone, latestEpoch, nil)
				}
			}
		}
	}
	return s
}

// SetSiteMeter swaps the grid-boundary driver used for future training
// samples. It is safe to call from config hot reload while the sample loop is
// running.
func (s *Service) SetSiteMeter(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.SiteMeter = name
	s.generation++
	s.nextIntervalMS = 0
	s.mu.Unlock()
}

// restoreModel rebuilds one profile's model from stored state, or returns nil
// when that state cannot be trusted and the caller must cold start.
func restoreModel(js string, peakW, maxPlausibleW float64, profile Profile) *Model {
	var m Model
	res := modelstate.Unwrap(js, FeatureHash(), legacyFeatureHash, &m)
	if !res.OK() || m.Alpha <= 0 {
		reason := res.Reason
		if reason == "" {
			// Restored, but with no EMA coefficient it cannot predict.
			// Kept as a second net below the hash.
			reason = "no EMA coefficient"
		}
		// Info, not Warn: a cold start is the designed response to state we
		// cannot vouch for. Both hashes go in the line so an operator can
		// tell "the features changed under me" from "the file is damaged".
		// Unlike the PV twin this costs weeks of bucket coverage, which is
		// why the fingerprint is deliberately blind to prior retuning — see
		// featureProbe.
		slog.Info("loadmodel: discarding learned state, cold starting",
			"profile", profile, "reason", reason,
			"stored_hash", res.StoredHash, "current_hash", FeatureHash())
		return nil
	}
	m.PeakW = peakW     // config may have changed
	m.MaxPlausibleW = 0 // Grid fuse limits do not bound gross house load.
	if m.PriorScale <= 0 {
		m.PriorScale = newProfileModel(peakW, profile).PriorScale
	}
	// Repair nonfinite or negative stored means; retain valid low readings.
	m.repairPoisonedBuckets()
	return &m
}

// Model returns a snapshot.
func (s *Service) Model() Model {
	if s == nil {
		return Model{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return *s.activeModelLocked()
}

// Snapshot returns all profile models plus the active profile.
func (s *Service) Snapshot() Snapshot {
	if s == nil {
		return Snapshot{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := Snapshot{
		ActiveProfile: s.active,
		Profiles:      make(map[Profile]Model, len(s.models)),
	}
	for _, profile := range Profiles() {
		if m := s.models[profile]; m != nil {
			out.Profiles[profile] = *m
		}
	}
	return out
}

// Profile returns the currently active load-model profile.
func (s *Service) Profile() Profile {
	if s == nil {
		return ProfileHome
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.active
}

// SetProfile changes which profile trains and predicts from now on.
func (s *Service) SetProfile(profile Profile) error {
	if s == nil {
		return nil
	}
	if !profile.valid() {
		return fmt.Errorf("unknown load profile: %s", profile)
	}
	s.mu.Lock()
	if _, ok := s.models[profile]; !ok {
		peak := s.activeModelLocked().PeakW
		s.models[profile] = newProfileModel(peak, profile)
	}
	if s.active != profile {
		// An interval that spans the switch belongs to neither profile.
		s.nextIntervalMS = 0
	}
	s.active = profile
	s.mu.Unlock()
	return s.persistProfile(profile)
}

func (s *Service) activeModelLocked() *Model {
	if m := s.models[s.active]; m != nil {
		return m
	}
	if m := s.models[ProfileHome]; m != nil {
		return m
	}
	return NewModel(5000)
}

// Predict is the MPC's integration point — expected load at time t.
// If a temperature source is wired, the heating-gain correction is
// included; unknown weather retains the last known heat estimate.
func (s *Service) Predict(t time.Time) float64 {
	if s == nil {
		return 0
	}
	temp := math.NaN()
	if s.Temp != nil {
		if v, ok := s.Temp(t); ok {
			temp = v
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeModelLocked().Predict(t, temp)
}

// SetAnnualBase changes only the unlearned part of the household estimate.
// It neither trains buckets nor changes their sample counts or learning ID.
// Zero restores the generic prior. EV must already be removed. A baseline
// excludes separately modelled heat; a whole-house prior includes average
// heat and blends it only with the learned share of the temperature model.
func (s *Service) SetAnnualBase(kWh float64, includesHeating bool) {
	if s == nil || math.IsNaN(kWh) || math.IsInf(kWh, 0) || kWh < 0 {
		return
	}
	mean := 0.0
	for i := 0; i < Buckets; i++ {
		mean += typicalPrior(i) / Buckets
	}
	scale := 1.0
	if kWh > 0 {
		scale = kWh * 1000 / (365 * 24 * mean)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range Profiles() {
		if m := s.models[p]; m != nil {
			m.PriorScale = scale
			m.PriorIncludesHeating = kWh > 0 && includesHeating
			if p == ProfileAway {
				m.PriorScale *= awayPriorScale
			}
		}
	}
}

// PriorModel is the active profile before any learning: the generic shape at
// the configured annual level, in the given zone. It carries no learned
// bucket, heating fit or temperature.
func (s *Service) PriorModel(zone string) Model {
	m := NewModel(0)
	if s != nil {
		s.mu.RLock()
		active := s.activeModelLocked()
		m = newModel(active.PeakW, active.PriorScale)
		m.PriorIncludesHeating = active.PriorIncludesHeating
		s.mu.RUnlock()
	}
	m.Timezone = zone
	return *m
}

// PredictWith is like Predict but forces a specific profile's model,
// regardless of which profile is currently active. The calendar service
// (issue #498) uses it to predict reduced "away"-profile load for the slots
// inside a future away interval while the live active profile still tracks
// "now" — so an MPC horizon that crosses in and out of an away window gets
// the right per-slot load. An unknown or not-yet-trained profile falls back
// to the active model.
func (s *Service) PredictWith(t time.Time, profile Profile) float64 {
	if s == nil {
		return 0
	}
	if !profile.valid() {
		return s.Predict(t)
	}
	temp := math.NaN()
	if s.Temp != nil {
		if v, ok := s.Temp(t); ok {
			temp = v
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.models[profile]
	if m == nil {
		m = s.activeModelLocked()
	}
	return m.Predict(t, temp)
}

// Start kicks off the online-learning goroutine.
func (s *Service) Start(ctx context.Context) {
	if s == nil {
		return
	}
	go s.loop(ctx)
}

// Stop terminates the learner + persists once.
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
	s.sample()
	for {
		select {
		case <-s.stop:
			if err := s.persist(); err != nil {
				slog.Warn("loadmodel persist", "err", err)
			}
			return
		case <-ctx.Done():
			if err := s.persist(); err != nil {
				slog.Warn("loadmodel persist", "err", err)
			}
			return
		case <-t.C:
			s.sample()
		}
	}
}

// SetForecastOptions supplies the configured electrical measurement topology.
func (s *Service) SetForecastOptions(opts telemetry.ForecastOptions) {
	s.mu.Lock()
	defer s.mu.Unlock()
	opts.ExpectedFlows = append([]telemetry.ForecastFlow(nil), opts.ExpectedFlows...)
	s.forecastOptions = opts
	s.generation++
}

// Reconfigure binds every profile to the same electrical and clock boundary.
// The binding lives inside each saved model. A crash after saving only some
// profiles leaves a mismatch, which causes a full cold start at the next bind.
func (s *Service) Reconfigure(siteMeter string, opts telemetry.ForecastOptions, zone, revision string) error {
	if s == nil {
		return nil
	}
	if revision == "" {
		return fmt.Errorf("loadmodel config revision is empty")
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return err
	}
	opts.ExpectedFlows = append([]telemetry.ForecastFlow(nil), opts.ExpectedFlows...)
	s.mu.Lock()
	changed := s.SiteMeter != siteMeter || s.timezone != zone
	for _, p := range Profiles() {
		if s.models[p] == nil || s.models[p].ConfigRevision != revision {
			changed = true
		}
	}
	s.SiteMeter, s.timezone, s.forecastOptions = siteMeter, zone, opts
	s.generation++
	s.nextIntervalMS = 0
	if changed {
		peak := s.activeModelLocked().PeakW
		epoch := s.learningStartedMSLocked()
		for _, p := range Profiles() {
			m := newProfileModel(peak, p)
			m.Timezone, m.ConfigRevision = zone, revision
			m.LearningStartedMS = epoch
			if s.configuredHeating != nil {
				m.HeatingW_per_degC = *s.configuredHeating
			}
			s.models[p] = m
		}
	}
	s.mu.Unlock()
	return s.persist()
}

// SetTimezone uses one site clock for all model calls, independent of caller zones.
// Changing the zone discards the old clock buckets; their meanings changed.
func (s *Service) SetTimezone(zone string) error {
	if _, err := time.LoadLocation(zone); err != nil {
		return err
	}
	s.mu.Lock()
	if s.timezone != zone {
		s.timezone = zone
		s.generation++
		for _, p := range Profiles() {
			old := s.models[p]
			m := newProfileModel(old.PeakW, p)
			m.Timezone = zone
			m.HeatingW_per_degC = old.HeatingW_per_degC
			m.LearningStartedMS = old.LearningStartedMS
			m.ConfigRevision = old.ConfigRevision
			m.MaxPlausibleW = old.MaxPlausibleW
			s.models[p] = m
		}
	}
	s.mu.Unlock()
	if s.Store != nil {
		return s.Store.SaveConfig("loadmodel/timezone", zone)
	}
	return nil
}
func (s *Service) sample() { s.sampleAt(time.Now()) }

// sampleAt trains on every interval closed since the last call. Training
// starts at the first whole interval after start or reconfiguration, so an
// interval observed under an older configuration never becomes a label.
func (s *Service) sampleAt(now time.Time) {
	if s.Store == nil {
		return
	}
	width := TrainingInterval.Milliseconds()
	s.mu.Lock()
	if s.nextIntervalMS == 0 {
		s.nextIntervalMS = (now.UnixMilli() + width - 1) / width * width
	}
	profile, generation, learningStartedMS, from := s.active, s.generation, s.learningStartedMSLocked(), s.nextIntervalMS
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	intervals, closed, err := s.Store.HouseholdIntervals(ctx, from, now.UnixMilli(), width)
	cancel()
	if err != nil {
		slog.Warn("loadmodel: household intervals unavailable", "err", err)
		return
	}
	temps := make([]float64, len(intervals))
	for i, v := range intervals {
		temps[i] = math.NaN()
		if s.Temp != nil {
			if value, ok := s.Temp(time.UnixMilli(v.StartMS + width/2)); ok {
				temps[i] = value
			}
		}
	}
	s.mu.Lock()
	// A profile switch or reconfiguration during the read discards it; the
	// cursor stays, so the next call reads the same closed intervals again.
	if s.active != profile || s.generation != generation || s.nextIntervalMS != from {
		s.mu.Unlock()
		return
	}
	model := s.activeModelLocked()
	trained := 0
	for i, v := range intervals {
		if v.StartMS >= learningStartedMS && model.Update(time.UnixMilli(v.StartMS+width/2), v.LoadW, temps[i]) {
			trained++
		}
	}
	s.nextIntervalMS = max(from, closed)
	samples := model.Samples
	s.mu.Unlock()
	if trained > 0 && s.PersistEvery > 0 && samples%s.PersistEvery < int64(trained) {
		if err := s.persist(); err != nil {
			slog.Warn("loadmodel persist", "err", err)
		}
	}
}

func (s *Service) persistProfile(profile Profile) error {
	if s.Store == nil {
		return nil
	}
	return s.Store.SaveConfig(profileStateKey, string(profile))
}

func (s *Service) persist() error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.persistLocked()
}

func (s *Service) persistLocked() error {
	if s.Store == nil {
		return nil
	}
	s.mu.RLock()
	active := s.active
	zone := s.timezone
	models := make(map[Profile]string, len(s.models))
	for _, profile := range Profiles() {
		if s.models[profile] == nil {
			continue
		}
		js, err := modelstate.Wrap(FeatureHash(), s.models[profile])
		if err != nil {
			s.mu.RUnlock()
			return err
		}
		models[profile] = string(js)
	}
	s.mu.RUnlock()
	if err := s.Store.SaveConfig("loadmodel/timezone", zone); err != nil {
		return err
	}
	if err := s.Store.SaveConfig(profileStateKey, string(active)); err != nil {
		return err
	}
	for _, profile := range Profiles() {
		if js, ok := models[profile]; ok {
			if err := s.Store.SaveConfig(stateKey(profile), js); err != nil {
				return err
			}
		}
	}
	return nil
}

// SetHeatingCoef lets the operator declare heating-load sensitivity
// explicitly. Units: W per °C below 18°C. 0 disables. Always overwrites
// the current value across all profiles. Use SeedHeatingCoef on startup
// so a learned coefficient survives restarts.
func (s *Service) SetHeatingCoef(w float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	prior := w
	s.configuredHeating = &prior
	for _, model := range s.models {
		model.HeatingW_per_degC = w
	}
	s.mu.Unlock()
}

// SeedHeatingCoef applies an operator-config heating-load sensitivity
// only as a cold-start prior. Per profile: if the model already has
// telemetry-driven samples (Samples > 0), its learned coefficient is
// preserved; the seed value is ignored for that profile.
//
// This is the startup-path entry point. Operator config is the prior;
// observation drives the value once learning has begun. Without this
// guard, every restart would clobber the learned coefficient with the
// (often-stale) config value — defeating the adaptive fit.
//
// Operators who want to forcibly reset the coefficient should hit the
// reset endpoint (which clears bucket samples) or call SetHeatingCoef.
func (s *Service) SeedHeatingCoef(w float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	prior := w
	s.configuredHeating = &prior
	for _, model := range s.models {
		if model.Samples > 0 {
			continue
		}
		model.HeatingW_per_degC = w
	}
	s.mu.Unlock()
}

// Reset clears the active profile model (e.g. after a big appliance
// or occupancy-pattern change).
func (s *Service) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	profile := s.active
	old := s.activeModelLocked()
	peak := old.PeakW
	heating := old.HeatingW_per_degC
	s.models[profile] = newProfileModel(peak, profile)
	s.models[profile].HeatingW_per_degC = heating
	s.models[profile].PriorScale = old.PriorScale
	s.models[profile].PriorIncludesHeating = old.PriorIncludesHeating
	s.models[profile].Timezone = s.timezone
	s.models[profile].ConfigRevision = old.ConfigRevision
	s.models[profile].LearningStartedMS = old.LearningStartedMS
	s.models[profile].MaxPlausibleW = old.MaxPlausibleW
	s.generation++
	s.nextIntervalMS = 0
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		slog.Warn("loadmodel persist", "err", err)
	}
}

// RestartLearning clears every profile and starts one shared learned-model
// epoch. Replaying the same or an older cutoff persists the current models but
// does not erase samples learned after the first reset.
func (s *Service) RestartLearning(at time.Time) error {
	if s == nil {
		return nil
	}
	startedMS := at.UnixMilli()
	if at.IsZero() || startedMS <= 0 {
		return fmt.Errorf("loadmodel learning cutoff must be after the Unix epoch")
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if startedMS > s.learningStartedMSLocked() {
		for _, profile := range Profiles() {
			s.models[profile] = freshProfile(s.models[profile], profile, s.timezone, startedMS, s.configuredHeating)
		}
		s.generation++
		s.nextIntervalMS = 0
	}
	s.mu.Unlock()
	return s.persistLocked()
}

// LearningStartedMS returns the cutoff shared by all load profiles.
func (s *Service) LearningStartedMS() int64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.learningStartedMSLocked()
}

func (s *Service) learningStartedMSLocked() int64 {
	var startedMS int64
	for _, profile := range Profiles() {
		if m := s.models[profile]; m != nil && m.LearningStartedMS > startedMS {
			startedMS = m.LearningStartedMS
		}
	}
	return startedMS
}

func freshProfile(old *Model, profile Profile, zone string, startedMS int64, heating *float64) *Model {
	peak := 0.0
	revision := ""
	maxPlausibleW := 0.0
	if old != nil {
		peak = old.PeakW
		revision = old.ConfigRevision
		maxPlausibleW = old.MaxPlausibleW
	}
	m := newProfileModel(peak, profile)
	if old != nil {
		m.PriorScale, m.PriorIncludesHeating = old.PriorScale, old.PriorIncludesHeating
	}
	m.Timezone = zone
	m.ConfigRevision = revision
	m.MaxPlausibleW = maxPlausibleW
	m.LearningStartedMS = startedMS
	if heating != nil {
		m.HeatingW_per_degC = *heating
	}
	return m
}
