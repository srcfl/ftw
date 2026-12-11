package thermaltwin

import (
	"context"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/modelstate"
)

// HeatPowerMetric is the canonical electrical input of a heat pump, the same
// metric the Heating view discovers pumps by (docs/nibe-local.md).
//
// It is the pump's whole electrical power, so it includes hot-water charging
// and defrost, which put no heat in the room. That biases b low (the
// capacity reads high) by the share of power spent on them. A space-heat
// power metric declared by the driver would remove the bias; none exists
// yet.
const HeatPowerMetric = "hp_power_w"

const (
	tick = time.Minute
	// A reading older than this is not the zone now.
	maxReadingAge = 5 * time.Minute
	// A window needs most of its minutes; a sensor that reported for ten of
	// thirty is not a measurement of the window.
	minWindowSamples = 25
	// Temperatures at each end of a window are means of this many readings,
	// which is what keeps 0.1 K sensor steps from dominating.
	edgeSamples  = 3
	stateKeyRoot = "thermaltwin/"
	// Outside stateKeyRoot, so an FTW without the candidate does not read it
	// as a twin and sweep it.
	laggedKeyRoot = "thermaltwin-lagged/"
)

// Zone is one declared temperature sensor the twin learns.
type Zone struct {
	// Key identifies the zone across restarts: driver name and metric.
	Key          string `json:"key"`
	SensorDriver string `json:"sensor_driver"`
	SensorMetric string `json:"sensor_metric"`
	// HeatInput is the owner's "<driver>/<metric>" for the heat that warms
	// this zone, such as a heat pump's estimated space heat for a room
	// sensor on another device. Empty means the sensor's own driver's, or
	// the single other driver's, HeatPowerMetric.
	HeatInput string `json:"heat_input,omitempty"`
	// Boundary is the "<driver>/<metric>" temperature the zone loses heat
	// to, the one the planner uses. Empty means outdoors.
	Boundary string `json:"boundary,omitempty"`
	// Emitter selects the candidate twin's physical model family
	// ("electric_floor", "hydronic", or "room_air"). Empty infers it from
	// Boundary.
	Emitter Emitter `json:"emitter,omitempty"`
	// FlowRefC is the reference temperature (°C) when HeatInput is a hydronic
	// flow temperature (e.g. CTC/hp_flow_temp_c). Zero defaults to 20 °C for
	// "*_flow_temp_c" metrics.
	FlowRefC float64 `json:"flow_ref_c,omitempty"`
}

// MetricReader is the part of the telemetry store the service reads.
type MetricReader interface {
	LatestMetric(driver, name string) (float64, time.Time, bool)
}

// ConfigStore is the part of the state store the service persists to.
type ConfigStore interface {
	LoadConfig(key string) (string, bool)
	SaveConfig(key, value string) error
	LoadConfigByPrefix(prefix string) (map[string]string, error)
	DeleteConfig(key string) error
}

// Service samples every declared zone once a minute and feeds closed windows
// to its twin. It reads and stores; it commands nothing.
type Service struct {
	Store ConfigStore
	Tele  MetricReader
	// Temp is outdoor temperature at a time, the same source the load model
	// learns its heating coefficient from.
	Temp func(time.Time) (float64, bool)
	// PowerDrivers lists configured drivers that may report HeatPowerMetric.
	PowerDrivers func() []string

	mu    sync.Mutex
	zones map[string]*zoneState
	// swept is set once stored twins of zones that went away while the
	// process was down have been deleted.
	swept bool

	stop chan struct{}
	done chan struct{}
}

type reading struct {
	at time.Time
	v  float64
}

type zoneState struct {
	zone  Zone
	twin  *Twin
	lag   *Lagged
	start time.Time
	tIn   []reading
	power []float64
	bound []float64
	src   string
	gap   bool
	// lastEnd is the end of the last observed window, for contiguity.
	lastEnd time.Time
	// Sensor health tracking across ticks (detects frozen/flatlined probes
	// and Wiser thermal-limit cycling while reporting zero demand).
	hasLastRounded  bool
	lastRounded     int
	unchangedMin    int
	maxUnchangedMin int
	phantomLimMin   int
}

// NewService returns a stopped service.
func NewService(store ConfigStore, tele MetricReader) *Service {
	return &Service{Store: store, Tele: tele, zones: map[string]*zoneState{}}
}

// Start runs the sampling loop until Stop or ctx ends.
func (s *Service) Start(ctx context.Context) {
	s.stop = make(chan struct{})
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		t := time.NewTicker(tick)
		defer t.Stop()
		s.Tick(time.Now())
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.stop:
				return
			case now := <-t.C:
				s.Tick(now)
			}
		}
	}()
}

// Stop ends the loop and waits for it.
func (s *Service) Stop() {
	if s.stop == nil {
		return
	}
	close(s.stop)
	<-s.done
	s.stop = nil
}

// Tick takes one minute's readings. Exported for tests and for a caller
// that drives time itself.
func (s *Service) Tick(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	windowStart := now.Truncate(Window)
	// Read as the minute passes: the source refuses a forecast fetched after
	// the time asked for, so asking at the window's end about its middle
	// lost every window in which a fetch came in between.
	outdoorC, outdoorOK := 0.0, false
	if s.Temp != nil {
		outdoorC, outdoorOK = s.Temp(now)
	}
	for _, zs := range s.zones {
		if !zs.start.Equal(windowStart) {
			if !zs.start.IsZero() {
				s.closeWindowLocked(zs)
			}
			zs.start, zs.tIn, zs.power, zs.bound, zs.src, zs.gap = windowStart, nil, nil, nil, "", false
			zs.maxUnchangedMin, zs.phantomLimMin = 0, 0
		}
		if zs.zone.Boundary == "" && outdoorOK {
			zs.bound = append(zs.bound, outdoorC)
		}
		s.sampleLocked(zs, now)
	}
}

// SetZones declares the sensors to learn, replacing the previous list. The
// caller computes it when the configuration or the driver catalog changes,
// so the service never reads either.
//
// A zone that left the list is forgotten, its stored twin with it: learned
// state must not outlive the declaration it was learned for. complete is
// false when the list may be missing zones, as when a driver's catalog
// entry could not be read. Then zones are added and nothing is forgotten,
// since weeks of learning should not be lost to an unreadable file.
func (s *Service) SetZones(zones []Zone, complete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := map[string]Zone{}
	for _, z := range zones {
		if z.Key != "" {
			want[z.Key] = z
		}
	}
	for key, z := range want {
		if zs, ok := s.zones[key]; ok && zs.zone.Boundary == z.Boundary &&
			resolveEmitter(zs.zone.Boundary, zs.zone.Emitter) == resolveEmitter(z.Boundary, z.Emitter) {
			zs.zone = z
			continue
		}
		s.zones[key] = &zoneState{zone: z, twin: s.restore(z), lag: s.restoreLagged(z)}
	}
	if !complete {
		return
	}
	for key := range s.zones {
		if _, ok := want[key]; !ok {
			delete(s.zones, key)
			s.forget(key)
		}
	}
	if s.swept || s.Store == nil {
		return
	}
	for _, root := range []string{stateKeyRoot, laggedKeyRoot} {
		stored, err := s.Store.LoadConfigByPrefix(root)
		if err != nil {
			slog.Warn("thermal twin: stored twins unreadable", "err", err)
			return
		}
		for storeKey := range stored {
			if key := strings.TrimPrefix(storeKey, root); !hasZone(want, key) {
				s.forget(key)
			}
		}
	}
	s.swept = true
}

func hasZone(zones map[string]Zone, key string) bool {
	_, ok := zones[key]
	return ok
}

func (s *Service) forget(key string) {
	if s.Store == nil {
		return
	}
	for _, root := range []string{stateKeyRoot, laggedKeyRoot} {
		if err := s.Store.DeleteConfig(root + key); err != nil {
			slog.Warn("thermal twin: stored twin not deleted", "zone", key, "err", err)
			return
		}
	}
	slog.Info("thermal twin forgotten: zone no longer declared", "zone", key)
}

func (s *Service) sampleLocked(zs *zoneState, now time.Time) {
	v, at, ok := s.read(zs.zone.SensorDriver, zs.zone.SensorMetric, now)
	if !ok {
		zs.gap = true
		return
	}
	if zs.zone.Boundary != "" {
		driver, metric, _ := strings.Cut(zs.zone.Boundary, "/")
		b, _, ok := s.read(driver, metric, now)
		if !ok {
			zs.gap = true
			return
		}
		zs.bound = append(zs.bound, b)
	}
	src := s.powerSourceLocked(zs.zone, now)
	if len(zs.tIn) > 0 && src != zs.src {
		// Heat input appeared, vanished or moved mid-window; the window's
		// mean would mix two meanings.
		zs.gap = true
	}
	zs.src = src
	if src != "" {
		driver, metric := powerRef(src)
		p, _, ok := s.read(driver, metric, now)
		if !ok {
			zs.gap = true
			return
		}
		var kw float64
		if zs.zone.FlowRefC > 0 || strings.HasSuffix(metric, "_flow_temp_c") {
			ref := zs.zone.FlowRefC
			if ref <= 0 {
				ref = 20.0
			}
			kw = math.Max(0, p-ref) / 10.0
		} else {
			kw = p / 1000
		}
		zs.power = append(zs.power, kw)
		if zs.zone.Boundary != "" && kw < 0.01 {
			if lim, _, ok := s.read(driver, "output_limited", now); ok && lim >= 0.5 {
				zs.phantomLimMin++
			}
		}
	}
	rounded := int(math.Round(v * 10))
	if zs.hasLastRounded && rounded == zs.lastRounded {
		zs.unchangedMin++
	} else {
		zs.hasLastRounded = true
		zs.lastRounded = rounded
		zs.unchangedMin = 1
	}
	if zs.unchangedMin > zs.maxUnchangedMin {
		zs.maxUnchangedMin = zs.unchangedMin
	}
	zs.tIn = append(zs.tIn, reading{at: at, v: v})
}

// powerSourceLocked prefers the sensor's own driver, then the single other
// driver reporting heat power. Two candidates is no answer: the twin cannot
// tell which one heats this zone.
func (s *Service) powerSourceLocked(z Zone, now time.Time) string {
	if z.HeatInput != "" {
		// The owner named it: that one or none, never a guess.
		driver, metric := powerRef(z.HeatInput)
		if _, _, ok := s.read(driver, metric, now); !ok {
			return ""
		}
		// A driver's own heat power has one name, the bare driver, so a
		// twin found from it keeps learning when the owner names it too.
		if metric == HeatPowerMetric {
			return driver
		}
		return z.HeatInput
	}
	if _, _, ok := s.read(z.SensorDriver, HeatPowerMetric, now); ok {
		return z.SensorDriver
	}
	if s.PowerDrivers == nil {
		return ""
	}
	var found []string
	for _, d := range s.PowerDrivers() {
		if _, _, ok := s.read(d, HeatPowerMetric, now); ok {
			found = append(found, d)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return ""
}

// powerRef splits a heat input source: "<driver>/<metric>" as the owner
// named it, or a bare driver name for its HeatPowerMetric.
func powerRef(src string) (driver, metric string) {
	if i := strings.Index(src, "/"); i >= 0 {
		return src[:i], src[i+1:]
	}
	return src, HeatPowerMetric
}

func (s *Service) read(driver, metric string, now time.Time) (float64, time.Time, bool) {
	if s.Tele == nil || driver == "" {
		return 0, time.Time{}, false
	}
	v, at, ok := s.Tele.LatestMetric(driver, metric)
	if !ok || now.Sub(at) > maxReadingAge || at.After(now.Add(time.Minute)) {
		return 0, time.Time{}, false
	}
	return v, at, true
}

func (s *Service) closeWindowLocked(zs *zoneState) {
	end := zs.start.Add(Window)
	if zs.gap || len(zs.tIn) < minWindowSamples || (zs.src != "" && len(zs.power) != len(zs.tIn)) {
		return
	}
	tOut, ok := zs.boundaryC()
	if !ok {
		return
	}
	startC, startAt := edgeMean(zs.tIn[:edgeSamples])
	endC, endAt := edgeMean(zs.tIn[len(zs.tIn)-edgeSamples:])
	var powerKW float64
	for _, p := range zs.power {
		powerKW += p
	}
	if len(zs.power) > 0 {
		powerKW /= float64(len(zs.power))
	}

	if zs.src != "" && zs.twin.PowerSource != zs.src {
		if zs.twin.Samples > 0 {
			slog.Info("thermal twin restarts: heat input source changed",
				"zone", zs.zone.Key, "from", zs.twin.PowerSource, "to", zs.src)
			zs.twin = NewFor(zs.zone.Boundary)
		}
		zs.twin.PowerSource = zs.src
	}
	if zs.src != "" && zs.lag.PowerSource != zs.src {
		if zs.lag.Samples > 0 {
			zs.lag = NewLaggedFor(zs.zone.Boundary, zs.zone.Emitter)
		}
		zs.lag.PowerSource = zs.src
	}
	suspect := false
	if zs.zone.Boundary != "" {
		if zs.phantomLimMin >= 2 || zs.maxUnchangedMin >= 180 ||
			(zs.maxUnchangedMin >= 120 && math.Abs(startC-tOut) >= 2.5) {
			suspect = true
		}
	}
	sample := Sample{
		TInStartC:  startC,
		TInEndC:    endC,
		TOutC:      tOut,
		PowerKW:    powerKW,
		DurationH:  endAt.Sub(startAt).Hours(),
		Contiguous: zs.lastEnd.Equal(zs.start),
		Suspect:    suspect,
	}
	before := zs.twin.Theta
	if suspect {
		zs.lastEnd = end
		zs.lag.Observe(sample, before, 0, false)
	} else if zs.twin.Observe(sample) {
		zs.lastEnd = end
		zs.lag.Observe(sample, before, zs.twin.lastErrK, zs.twin.lastJudged)
	} else {
		zs.lag.Break()
	}
	s.persist(zs)
}

// boundaryC is the mean temperature the zone lost heat to over the window.
func (zs *zoneState) boundaryC() (float64, bool) {
	if len(zs.bound) < minWindowSamples {
		return 0, false
	}
	var sum float64
	for _, b := range zs.bound {
		sum += b
	}
	return sum / float64(len(zs.bound)), true
}

func edgeMean(rs []reading) (float64, time.Time) {
	var sum float64
	var at int64
	for _, r := range rs {
		sum += r.v
		at += r.at.UnixNano()
	}
	n := int64(len(rs))
	return sum / float64(n), time.Unix(0, at/n)
}

func (s *Service) restore(z Zone) *Twin {
	key, t := z.Key, NewFor(z.Boundary)
	if s.Store == nil {
		return t
	}
	js, ok := s.Store.LoadConfig(stateKeyRoot + key)
	if !ok {
		return t
	}
	var stored Twin
	res := modelstate.Unwrap(js, FeatureHash(), "", &stored)
	if !res.OK() {
		slog.Info("thermal twin cold start", "zone", key, "reason", res.Reason)
		return t
	}
	if stored.Boundary != z.Boundary {
		slog.Info("thermal twin restarts: boundary changed",
			"zone", key, "from", stored.Boundary, "to", z.Boundary)
		return t
	}
	return &stored
}

// restoreLagged never stops the twin: a candidate that cannot be read starts
// over on its own.
func (s *Service) restoreLagged(z Zone) *Lagged {
	l := NewLaggedFor(z.Boundary, z.Emitter)
	if s.Store == nil {
		return l
	}
	js, ok := s.Store.LoadConfig(laggedKeyRoot + z.Key)
	if !ok {
		return l
	}
	var stored Lagged
	wantEmitter := resolveEmitter(z.Boundary, z.Emitter)
	if !modelstate.Unwrap(js, LaggedFeatureHash(), "", &stored).OK() || stored.Boundary != z.Boundary ||
		resolveEmitter(stored.Boundary, stored.Emitter) != wantEmitter ||
		len(stored.History) > lagWindows {
		return l
	}
	return &stored
}

func (s *Service) persist(zs *zoneState) {
	if s.Store == nil {
		return
	}
	js, err := modelstate.Wrap(FeatureHash(), zs.twin)
	if err == nil {
		err = s.Store.SaveConfig(stateKeyRoot+zs.zone.Key, js)
	}
	if err != nil {
		slog.Warn("thermal twin persist", "zone", zs.zone.Key, "err", err)
	}
	js, err = modelstate.Wrap(LaggedFeatureHash(), zs.lag)
	if err == nil {
		err = s.Store.SaveConfig(laggedKeyRoot+zs.zone.Key, js)
	}
	if err != nil {
		slog.Warn("thermal twin candidate persist", "zone", zs.zone.Key, "err", err)
	}
}

// ZoneStatus is one zone's twin, as the API shows it.
type ZoneStatus struct {
	Zone
	PowerSource string  `json:"power_source,omitempty"`
	Status      Status  `json:"status"`
	Params      Params  `json:"params"`
	Samples     int64   `json:"samples"`
	Rejected    int64   `json:"rejected"`
	Evaluations int64   `json:"evaluations"`
	MAE3hK      float64 `json:"mae_3h_k"`
	// What trust is judged on beside MAE3hK: the twin's error and the
	// error of assuming no change, both over a week, and the share of
	// judged stretches in which heat input varied.
	SkillMAE3hK       float64 `json:"skill_mae_3h_k"`
	PersistenceMAE3hK float64 `json:"persistence_mae_3h_k"`
	HeatVariedShare   float64 `json:"heat_varied_share"`
	// Candidate is a form measured beside the twin. Nothing plans from it.
	Candidate CandidateStatus `json:"candidate"`
}

// CandidateStatus is the lagged candidate beside the twin.
type CandidateStatus struct {
	Emitter  Emitter     `json:"emitter,omitempty"`
	Status   Status      `json:"status"`
	Params   Params      `json:"params"`
	Samples  int64       `json:"samples"`
	Skipped  int64       `json:"skipped,omitempty"`
	All      LaggedScore `json:"all"`
	AfterOff LaggedScore `json:"after_off"`
	// Long is over twelve hours, for a zone that loses heat to outdoors.
	Long LaggedScore `json:"long"`
	// Forecast is the candidate as it stands; nil until it has shown, over
	// enough stretches, that it predicts better than the twin.
	Forecast *LaggedForecast `json:"-"`
}

// Snapshot returns every zone's twin, sorted by key.
func (s *Service) Snapshot() []ZoneStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ZoneStatus, 0, len(s.zones))
	for _, zs := range s.zones {
		out = append(out, ZoneStatus{
			Zone:        zs.zone,
			PowerSource: zs.twin.PowerSource,
			Status:      zs.twin.Status(),
			Params:      zs.twin.Params(),
			Samples:     zs.twin.Samples,
			Rejected:    zs.twin.Rejected,
			Evaluations: zs.twin.Evaluations,
			MAE3hK:      zs.twin.MAE3hK,

			SkillMAE3hK:       zs.twin.SkillMAE3hK,
			PersistenceMAE3hK: zs.twin.PersistenceMAE3hK,
			HeatVariedShare:   zs.twin.HeatVariedShare,

			Candidate: CandidateStatus{
				Emitter:  zs.lag.Emitter,
				Status:   zs.lag.Status(),
				Params:   zs.lag.Params(),
				Samples:  zs.lag.Samples,
				Skipped:  zs.lag.Skipped,
				All:      zs.lag.All,
				AfterOff: zs.lag.AfterOff,
				Long:     zs.lag.Long,
				Forecast: zs.lag.Forecast(zs.lastEnd),
			},
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
