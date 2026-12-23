package consumers

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"
)

// Config is a part the site's configuration names: a driver that measures
// it, such as the sauna's Shelly or a heat pump's own power reading.
type Config struct {
	Name string
	Kind Kind
	// RunMinutes is how long a run lasts before the part's own runs are
	// learned; zero takes the kind's default.
	RunMinutes int
	// OnW is the draw at which the part counts as running; zero takes the
	// kind's default.
	OnW float64
	// Phases are the phases it draws on; empty is unknown.
	Phases []int
	// PowerMetric names the driver metric that holds its power; empty uses
	// the driver's meter reading.
	PowerMetric string
}

// DefaultOnW is the draw at which a part of this kind counts as running
// unless its configuration says otherwise. It stands above what the kind
// draws while it does not run: a car that keeps its battery warm takes a few
// hundred watts, and charges from 1.4 kW (6 A on one phase).
func (k Kind) DefaultOnW() float64 {
	switch k {
	case KindEVCharger, KindSauna:
		return 1000
	case KindWaterHeater:
		return 500
	case KindHeatPump:
		return 200
	}
	return 100
}

const (
	quarterMs = 15 * 60_000
	// quarterSlack is how much of a quarter may lack a reading before its
	// mean no longer stands for the quarter.
	quarterSlackMs = 60_000
	// ProfileStep is a run record's profile resolution.
	ProfileStep = 5 * time.Minute
	// MaxProfileSteps bounds a run's profile: its first six hours.
	MaxProfileSteps = 72
	// OffGrace is how long a part stays below its threshold before its run
	// counts as over; a sauna's thermostat pauses its heater.
	OffGrace = 10 * time.Minute
	minRunMs = 2 * 60_000
	// maxRunMs: a part that never rests, such as a heat pump in the cold,
	// has no run to record.
	maxRunMs = 48 * 60 * 60_000
	// keepQuarters is how long closed quarters wait for the forecast to
	// learn them.
	keepQuarters   = 2 * 96
	maxPendingRuns = 256
	// recentTau smooths a run's recent level over a sauna heater's
	// thermostat cycle while still following a heat pump that steps.
	recentTau = 15 * time.Minute
)

// registryKey keeps the reported parts, so they are known after a restart.
const registryKey = "consumers/reported"

// Persister is the box's config store.
type Persister interface {
	LoadConfig(key string) (string, bool)
	SaveConfig(key, value string) error
}

// acc integrates a sampled draw over time into quarter means. A draw counts
// only while its reading is live.
type acc struct {
	cursorMs  int64
	qStartMs  int64
	wMs       float64
	phaseWMs  [3]float64
	coveredMs int64
	phaseMs   int64
}

// advance integrates from the cursor to toMs, calling closed for each quarter
// it completes with enough coverage.
func (a *acc) advance(toMs int64, value func(ms int64) (w float64, phase []float64, live bool, untilMs int64), cut func(ms int64) int64, closed func(startMs int64, w float64, phase *[3]float64)) {
	t := a.cursorMs
	if t != 0 && toMs <= t {
		return
	}
	if t == 0 || toMs-t > 24*time.Hour.Milliseconds() {
		// First reading, or a long gap: start fresh, never pad.
		*a = acc{cursorMs: toMs}
		return
	}
	for t < toMs {
		qStart := t / quarterMs * quarterMs
		next := min(toMs, qStart+quarterMs)
		w, phase, live, until := value(t)
		if live {
			next = min(next, until)
		}
		if cut != nil {
			next = min(next, cut(t))
		}
		dur := next - t
		if a.qStartMs != qStart {
			a.qStartMs, a.wMs, a.phaseWMs, a.coveredMs, a.phaseMs = qStart, 0, [3]float64{}, 0, 0
		}
		if live {
			a.wMs += w * float64(dur)
			a.coveredMs += dur
			if len(phase) == 3 {
				for p := range 3 {
					a.phaseWMs[p] += phase[p] * float64(dur)
				}
				a.phaseMs += dur
			}
		}
		t = next
		if t == qStart+quarterMs {
			if a.coveredMs >= quarterMs-quarterSlackMs {
				var ph *[3]float64
				if a.phaseMs >= quarterMs-quarterSlackMs {
					v := [3]float64{}
					for p := range 3 {
						v[p] = a.phaseWMs[p] / float64(a.phaseMs)
					}
					ph = &v
				}
				closed(qStart, a.wMs/float64(a.coveredMs), ph)
			}
			a.qStartMs = 0
		}
	}
	a.cursorMs = toMs
}

// liveRun is a run in progress.
type liveRun struct {
	startMs int64
	// whole says Core saw the part off right before it started. After a
	// restart or a lost reading the start is unknown, and what is left of the
	// run would teach that its runs are shorter than they are.
	whole    bool
	lastOnMs int64
	// offMs is when a reading below the threshold followed the last one
	// above it: where the run ended, if it does not resume.
	offMs     int64
	energyWms float64   // W·ms
	stepWms   []float64 // W·ms per ProfileStep
	recentW   float64
}

// Run is a finished run, as measured: its start, end, energy, and its mean
// draw in each ProfileStep from the start.
type Run struct {
	Name     string
	StartMs  int64
	EndMs    int64
	EnergyWh float64
	ProfileW []float64
}

// Quarter is a part's mean over a closed quarter.
type Quarter struct {
	Name   string
	W      float64
	PhaseW *[3]float64
	// Announced says the part's own forecast covered the quarter, so what it
	// drew then was announced, not a surprise.
	Announced bool
}

// part is one known part of the load.
type part struct {
	name       string
	kind       Kind
	phases     []int
	runMinutes int
	onW        float64
	configured bool

	obs *observation
	own *ownForecast
	run *liveRun
	acc acc
	// sawOff says the last known reading was below the threshold.
	sawOff bool
	// announced are the open quarters an earlier own forecast covered, so a
	// quarter stays announced when its forecast ends before it closes.
	announced map[int64]bool
}

// setOwn replaces the part's own forecast at nowMs.
func (p *part) setOwn(f *ownForecast, nowMs int64) {
	if p.own != nil {
		from := p.acc.cursorMs
		if from <= 0 {
			from = nowMs
		}
		last := nowMs - nowMs%quarterMs
		for q := max(from-from%quarterMs, last-8*quarterMs); q <= last; q += quarterMs {
			if p.own.overlaps(q, q+quarterMs) {
				if p.announced == nil {
					p.announced = map[int64]bool{}
				}
				p.announced[q] = true
			}
		}
	}
	p.own = f
}

func (p *part) liveAt(ms int64) bool {
	return p.obs != nil && ms >= p.obs.atMs && ms < p.obs.atMs+p.obs.holdMs
}

// Hub holds every known part and measures what it draws.
type Hub struct {
	persist Persister

	mu         sync.Mutex
	parts      map[string]*part
	sitePhases int
	onChange   func(reason string)

	// The household's draw on each phase, measured like a part.
	site    *observation
	siteAcc acc

	quarters     map[int64][]Quarter
	siteQuarters map[int64][3]float64
	runs         []Run

	learned map[string]LearnedStatus
	rest    *RestPhases
	next    map[string][]Window
	score   []LeadScore

	// registrySeq numbers each record of the reported parts; saveMu and
	// savedSeq keep an earlier record from overwriting a later one.
	registrySeq uint64
	saveMu      sync.Mutex
	savedSeq    uint64
}

// NewHub returns a hub that keeps the reported parts in persist (nil keeps
// nothing), with the parts that reported before.
func NewHub(persist Persister) *Hub {
	h := &Hub{persist: persist, parts: map[string]*part{}, sitePhases: 3,
		quarters: map[int64][]Quarter{}, siteQuarters: map[int64][3]float64{}}
	h.restore()
	return h
}

// SetSitePhases sets how many phases the site's grid connection has.
func (h *Hub) SetSitePhases(phases int) {
	h.mu.Lock()
	h.sitePhases = phases
	h.mu.Unlock()
}

// SetOnChange sets who hears of a change the plan should see: a run that
// starts or ends, a part's own prediction. It runs without the hub's lock.
func (h *Hub) SetOnChange(fn func(reason string)) {
	h.mu.Lock()
	h.onChange = fn
	h.mu.Unlock()
}

func (h *Hub) changed(reasons []string) {
	if len(reasons) == 0 {
		return
	}
	h.mu.Lock()
	fn := h.onChange
	h.mu.Unlock()
	if fn != nil {
		fn(reasons[0])
	}
}

type registered struct {
	Name   string `json:"name"`
	Kind   Kind   `json:"kind"`
	Phases []int  `json:"phases,omitempty"`
}

// restore lists the parts that reported before Core started, so their
// learning carries on. A configured part's configuration wins when it is
// set.
func (h *Hub) restore() {
	if h.persist == nil {
		return
	}
	js, ok := h.persist.LoadConfig(registryKey)
	if !ok || js == "" {
		return
	}
	var list []registered
	if err := json.Unmarshal([]byte(js), &list); err != nil {
		slog.Warn("consumers: restore reported parts", "err", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range list {
		if _, known := h.parts[r.Name]; known || ValidName(r.Name) != nil || ValidPhases(r.Phases) != nil || len(h.parts) >= MaxParts {
			continue
		}
		kind, ok := ParseKind(string(r.Kind))
		if !ok {
			kind = KindOther
		}
		h.parts[r.Name] = &part{name: r.Name, kind: kind, phases: slices.Clone(r.Phases), onW: kind.DefaultOnW()}
	}
}

// registryLocked returns the reported parts' record to keep, numbered so
// that a later record is never overwritten by an earlier one.
func (h *Hub) registryLocked() savedRegistry {
	h.registrySeq++
	return savedRegistry{seq: h.registrySeq, js: h.registryJSONLocked()}
}

type savedRegistry struct {
	seq uint64
	js  string
}

func (h *Hub) registryJSONLocked() string {
	list := []registered{}
	for _, p := range h.parts {
		if !p.configured {
			list = append(list, registered{Name: p.name, Kind: p.kind, Phases: slices.Clone(p.phases)})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	js, _ := json.Marshal(list)
	return string(js)
}

func (h *Hub) keep(registry savedRegistry) {
	if h.persist == nil || registry.js == "" {
		return
	}
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	if registry.seq <= h.savedSeq {
		return
	}
	h.savedSeq = registry.seq
	if err := h.persist.SaveConfig(registryKey, registry.js); err != nil {
		slog.Warn("consumers: keep reported parts", "err", err)
	}
}

// Configure sets the parts the configuration names. A part that is no
// longer configured loses its driver's reading and is forgotten.
func (h *Hub) Configure(cfgs []Config) {
	now := time.Now().UnixMilli()
	h.mu.Lock()
	keep := map[string]bool{}
	for _, c := range cfgs {
		if ValidName(c.Name) != nil {
			continue
		}
		p, ok := h.parts[c.Name]
		if !ok {
			// A configured part goes before one that only reported: the
			// configuration allows at most MaxParts.
			if len(h.parts) >= MaxParts && !h.dropReportedLocked(c.Name) {
				slog.Warn("consumers: too many parts; ignoring", "consumer", c.Name, "max", MaxParts)
				continue
			}
			p = &part{name: c.Name}
			h.parts[c.Name] = p
		}
		keep[c.Name] = true
		p.configured = true
		p.kind = c.Kind
		if p.kind == "" {
			p.kind = KindOther
		}
		p.runMinutes = c.RunMinutes
		p.onW = c.OnW
		if p.onW <= 0 {
			p.onW = p.kind.DefaultOnW()
		}
		p.phases = slices.Clone(c.Phases)
	}
	var reasons []string
	for name, p := range h.parts {
		if p.configured && !keep[name] {
			h.advanceLocked(p, now)
			if p.run != nil {
				reasons = append(reasons, "consumer_unknown")
			}
			delete(h.parts, name)
		}
	}
	registry := h.registryLocked()
	h.mu.Unlock()
	h.keep(registry)
	h.changed(reasons)
}

// dropReportedLocked forgets the last reported part by name to make room
// for the configured part name. It says whether it made room.
func (h *Hub) dropReportedLocked(name string) bool {
	victim := ""
	for n, p := range h.parts {
		if !p.configured && n > victim {
			victim = n
		}
	}
	if victim == "" {
		return false
	}
	slog.Warn("consumers: forgetting a reported part to make room for a configured one",
		"forgotten", victim, "consumer", name, "max", MaxParts)
	delete(h.parts, victim)
	return true
}

// Report takes what a part says over the local API or Home Assistant.
func (h *Hub) Report(name string, in Input, now time.Time) (Status, error) {
	if err := ValidName(name); err != nil {
		return Status{}, err
	}
	pi, err := parseInput(in, now)
	if err != nil {
		return Status{}, err
	}
	nowMs := now.UnixMilli()
	h.mu.Lock()
	p, known := h.parts[name]
	if !known && len(h.parts) >= MaxParts {
		h.mu.Unlock()
		return Status{}, invalid("at most %d consumers; clear one first", MaxParts)
	}
	if known && p.configured && pi.obs != nil {
		h.mu.Unlock()
		return Status{}, invalid("%s is measured by its driver; send only its forecast", name)
	}
	if !known {
		p = &part{name: name, kind: KindOther, onW: KindOther.DefaultOnW()}
		h.parts[name] = p
	}
	var registry savedRegistry
	if !p.configured && (!known || pi.hasKind && pi.kind != p.kind || pi.phases != nil && !slices.Equal(pi.phases, p.phases)) {
		if pi.hasKind && pi.kind != p.kind {
			// Another kind starts over: its threshold may not call what the
			// part draws now a run.
			p.kind, p.onW, p.run = pi.kind, pi.kind.DefaultOnW(), nil
		}
		if pi.phases != nil {
			p.phases = pi.phases
		}
		registry = h.registryLocked()
	}
	var reasons []string
	if pi.obs != nil {
		h.advanceLocked(p, nowMs)
		p.obs = pi.obs
		reasons = append(reasons, h.updateRunLocked(p, nowMs)...)
	}
	if pi.forecast != nil {
		// Only a forecast that says something new replans: a part may
		// repeat its forecast with every reading.
		if !pi.forecast.same(p.own) {
			reasons = append(reasons, "consumer_forecast")
		}
		p.setOwn(pi.forecast, nowMs)
	}
	if pi.withdraw && p.own != nil {
		reasons = append(reasons, "consumer_forecast")
		p.setOwn(nil, nowMs)
	}
	st := h.statusLocked(p, nowMs)
	h.mu.Unlock()
	h.keep(registry)
	h.changed(reasons)
	return st, nil
}

// ReportJSON takes a Report's body, as an MQTT payload. An empty payload
// clears the part. A stored payload, which the broker keeps and replays, is
// of an unknown time: what it says the part draws is not taken as live.
func (h *Hub) ReportJSON(name string, payload []byte, stored bool, now time.Time) error {
	if len(bytes.TrimSpace(payload)) == 0 {
		h.Clear(name, false, now)
		return nil
	}
	in, err := DecodeInput(payload)
	if err != nil {
		return err
	}
	if stored {
		in.PowerW, in.PhaseW = nil, nil
	}
	_, err = h.Report(name, in, now)
	return err
}

// DecodeInput reads an Input, refusing a field it does not know so a
// misspelt one is not silently ignored.
func DecodeInput(payload []byte) (Input, error) {
	var in Input
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Input{}, invalid("not a consumer input: %v", err)
	}
	return in, nil
}

// Observe takes a configured part's reading from its driver. phaseW may be
// nil. The reading holds for hold.
func (h *Hub) Observe(name string, w float64, phaseW []float64, at, now time.Time, hold time.Duration) {
	o, err := newObservation(&w, phaseW, at.UnixMilli(), hold)
	if err != nil {
		w = max(0, min(w, MaxW))
		o = &observation{w: w, atMs: at.UnixMilli(), holdMs: hold.Milliseconds()}
	}
	h.mu.Lock()
	p, ok := h.parts[name]
	var reasons []string
	if ok && p.configured {
		h.advanceLocked(p, now.UnixMilli())
		if p.obs == nil || o.atMs >= p.obs.atMs {
			p.obs = o
		}
		reasons = h.updateRunLocked(p, now.UnixMilli())
	}
	h.mu.Unlock()
	h.changed(reasons)
}

// Lost says a configured part's driver gave no reading now. The last one holds
// until it is too old, so a missed poll does not cut a run in two.
func (h *Hub) Lost(name string, now time.Time) {
	h.mu.Lock()
	var reasons []string
	if p, ok := h.parts[name]; ok && p.configured {
		h.advanceLocked(p, now.UnixMilli())
		if !p.liveAt(now.UnixMilli()) {
			p.obs, p.sawOff = nil, false
		}
		reasons = h.updateRunLocked(p, now.UnixMilli())
	}
	h.mu.Unlock()
	h.changed(reasons)
}

// ObserveSite takes the household's draw on each phase. ok false says it is
// not known now.
func (h *Hub) ObserveSite(phaseW [3]float64, ok bool, at, now time.Time, hold time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.advanceSiteLocked(now.UnixMilli())
	if !ok {
		h.site = nil
		return
	}
	h.site = &observation{phaseW: phaseW[:], atMs: at.UnixMilli(), holdMs: hold.Milliseconds()}
}

// Clear drops what a part said: its reported draw and its own prediction.
// forget also drops the part, so what was learned about it goes at the
// next update. It reports whether there was anything to drop.
func (h *Hub) Clear(name string, forget bool, now time.Time) bool {
	nowMs := now.UnixMilli()
	h.mu.Lock()
	p, ok := h.parts[name]
	var reasons []string
	var registry savedRegistry
	if ok {
		h.advanceLocked(p, nowMs)
		if p.own != nil {
			reasons = append(reasons, "consumer_cleared")
		}
		p.setOwn(nil, nowMs)
		if !p.configured {
			p.obs, p.sawOff = nil, false
			reasons = append(reasons, h.updateRunLocked(p, nowMs)...)
			if forget {
				delete(h.parts, name)
				delete(h.learned, name)
				registry = h.registryLocked()
			}
		}
	}
	h.mu.Unlock()
	h.keep(registry)
	h.changed(reasons)
	return ok
}

// Tick moves every part to now: it ends runs whose part has stopped and
// closes quarters.
func (h *Hub) Tick(now time.Time) {
	nowMs := now.UnixMilli()
	h.mu.Lock()
	var reasons []string
	for _, p := range h.parts {
		h.advanceLocked(p, nowMs)
		reasons = append(reasons, h.updateRunLocked(p, nowMs)...)
		if p.own != nil && nowMs >= p.own.endMs {
			p.setOwn(nil, nowMs)
			reasons = append(reasons, "consumer_forecast_over")
		}
	}
	h.advanceSiteLocked(nowMs)
	h.pruneLocked(nowMs)
	h.mu.Unlock()
	h.changed(reasons)
}

func (h *Hub) pruneLocked(nowMs int64) {
	oldest := nowMs - keepQuarters*quarterMs
	for start := range h.quarters {
		if start < oldest {
			delete(h.quarters, start)
		}
	}
	for start := range h.siteQuarters {
		if start < oldest {
			delete(h.siteQuarters, start)
		}
	}
}

// advanceLocked integrates a part's draw from its cursor to toMs, into its
// quarters and into the run in progress.
func (h *Hub) advanceLocked(p *part, toMs int64) {
	stepMs := ProfileStep.Milliseconds()
	value := func(ms int64) (float64, []float64, bool, int64) {
		if !p.liveAt(ms) {
			return 0, nil, false, 0
		}
		return p.obs.w, p.obs.phaseW, true, p.obs.atMs + p.obs.holdMs
	}
	// A run's profile steps count from its start.
	cut := func(ms int64) int64 {
		if p.run == nil || ms < p.run.startMs {
			return math.MaxInt64
		}
		return p.run.startMs + ((ms-p.run.startMs)/stepMs+1)*stepMs
	}
	from := p.acc.cursorMs
	p.acc.advance(toMs, value, cut, func(start int64, w float64, phase *[3]float64) {
		announced := p.own.overlaps(start, start+quarterMs) || p.announced[start]
		for q := range p.announced {
			if q <= start {
				delete(p.announced, q)
			}
		}
		h.quarters[start] = append(h.quarters[start], Quarter{Name: p.name, W: w, PhaseW: phase, Announced: announced})
	})
	// The run in progress, over the same span, in its profile steps.
	if p.run == nil || from == 0 || toMs <= from {
		return
	}
	for t := max(from, p.run.startMs); t < toMs; {
		next := min(toMs, cut(t))
		live := p.liveAt(t)
		if live {
			next = min(next, p.obs.atMs+p.obs.holdMs)
			dur := float64(next - t)
			w := p.obs.w
			p.run.recentW += (1 - math.Exp(-dur/float64(recentTau.Milliseconds()))) * (w - p.run.recentW)
			p.run.energyWms += w * dur
			// Every step, not only the profile's: the run's energy is the
			// sum of them all.
			if i := int((t - p.run.startMs) / stepMs); int64(i)*stepMs <= maxRunMs {
				for len(p.run.stepWms) <= i {
					p.run.stepWms = append(p.run.stepWms, 0)
				}
				p.run.stepWms[i] += w * dur
			}
		} else if p.obs != nil && p.obs.atMs > t {
			next = min(next, p.obs.atMs)
		}
		t = next
	}
}

func (h *Hub) advanceSiteLocked(toMs int64) {
	h.siteAcc.advance(toMs, func(ms int64) (float64, []float64, bool, int64) {
		s := h.site
		if s == nil || ms < s.atMs || ms >= s.atMs+s.holdMs {
			return 0, nil, false, 0
		}
		return s.phaseW[0] + s.phaseW[1] + s.phaseW[2], s.phaseW, true, s.atMs + s.holdMs
	}, nil, func(start int64, _ float64, phase *[3]float64) {
		if phase != nil {
			h.siteQuarters[start] = *phase
		}
	})
}

// updateRunLocked starts, holds or ends the part's run from its reading at
// nowMs, and says what the plan should hear.
func (h *Hub) updateRunLocked(p *part, nowMs int64) []string {
	live := p.liveAt(nowMs)
	on := live && p.obs.w >= p.onW
	switch {
	case on && p.run == nil:
		p.run = &liveRun{startMs: nowMs, whole: p.sawOff, lastOnMs: nowMs, recentW: p.obs.w}
		p.sawOff = false
		return []string{"consumer_on"}
	case on:
		p.run.lastOnMs, p.run.offMs = nowMs, 0
	case p.run != nil && live && p.run.offMs == 0:
		p.run.offMs = max(p.obs.atMs, p.run.lastOnMs)
		if nowMs-p.run.lastOnMs >= OffGrace.Milliseconds() {
			h.finishRunLocked(p)
			return []string{"consumer_off"}
		}
	case p.run != nil && !live:
		// Never fake live: without a reading the run is unknown, not over,
		// and it is not recorded.
		p.run = nil
		return []string{"consumer_unknown"}
	case p.run != nil && nowMs-p.run.lastOnMs >= OffGrace.Milliseconds():
		h.finishRunLocked(p)
		return []string{"consumer_off"}
	case p.run == nil && live:
		p.sawOff = true
	}
	return nil
}

func (h *Hub) finishRunLocked(p *part) {
	r := p.run
	p.run, p.sawOff = nil, true
	end := r.lastOnMs
	if r.offMs > 0 {
		end = r.offMs
	}
	length := end - r.startMs
	if !r.whole || length < minRunMs || length > maxRunMs {
		return
	}
	stepMs := ProfileStep.Milliseconds()
	steps := int((length + stepMs - 1) / stepMs)
	run := Run{Name: p.name, StartMs: r.startMs, EndMs: end}
	for i := 0; i < steps && i < len(r.stepWms) && i < MaxProfileSteps; i++ {
		width := min(stepMs, length-int64(i)*stepMs)
		run.ProfileW = append(run.ProfileW, math.Round(r.stepWms[i]/float64(width)))
	}
	// Energy up to the run's end; the off readings after it add nothing
	// above the threshold, but are not part of the run.
	for i, wms := range r.stepWms {
		if int64(i)*stepMs < length {
			run.EnergyWh += wms
		}
	}
	run.EnergyWh /= 3_600_000
	h.runs = append(h.runs, run)
	if len(h.runs) > maxPendingRuns {
		h.runs = h.runs[len(h.runs)-maxPendingRuns:]
	}
}

// Spec is a part as the forecast needs to know it.
type Spec struct {
	Name       string
	ID         string
	Kind       Kind
	Phases     []int
	RunMinutes int
}

var wireID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// PartID is a part's name on the forecast wire: the name itself, or a stable
// hash of it when the name has characters the wire does not take.
func PartID(name string) string {
	if wireID.MatchString(name) {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return "part-" + hex.EncodeToString(sum[:8])
}

// LiveState is a part as it is now, for the forecast.
type LiveState struct {
	Spec
	// AtMs is now: the last reading still holds, and a run's length and
	// energy count until then. The reading's own time is in Live.
	AtMs        int64
	W           float64
	PhaseW      []float64
	Running     bool
	RunStartMs  int64
	RunEnergyWh float64
	RecentW     float64
}

// Own is a part's own forecast.
type Own struct {
	Spec
	Windows []Window
	UntilMs int64
}

// Speaks says the forecast speaks for part of [a, b).
func (o Own) Speaks(a, b int64) bool { return speaks(o.Windows, o.UntilMs, a, b) }

// Specs lists every known part, by name.
func (h *Hub) Specs() []Spec {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.specsLocked()
}

func (h *Hub) specsLocked() []Spec {
	out := make([]Spec, 0, len(h.parts))
	for _, p := range h.parts {
		out = append(out, specOf(p))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func specOf(p *part) Spec {
	return Spec{Name: p.name, ID: PartID(p.name), Kind: p.kind, Phases: slices.Clone(p.phases), RunMinutes: p.runMinutes}
}

// Now is every part as it is now and its own forecast, for a prediction.
func (h *Hub) Now(now time.Time) (specs []Spec, live []LiveState, own []Own) {
	if h == nil {
		return nil, nil, nil
	}
	nowMs := now.UnixMilli()
	h.mu.Lock()
	defer h.mu.Unlock()
	specs = h.specsLocked()
	for _, s := range specs {
		p := h.parts[s.Name]
		h.advanceLocked(p, nowMs)
		if p.liveAt(nowMs) {
			l := LiveState{Spec: s, AtMs: nowMs, W: p.obs.w, PhaseW: slices.Clone(p.obs.phaseW)}
			if p.run != nil {
				l.Running, l.RunStartMs = true, min(p.run.startMs, nowMs)
				l.RunEnergyWh, l.RecentW = p.run.energyWms/3_600_000, p.run.recentW
			}
			live = append(live, l)
		}
		if p.own != nil && p.own.endMs > nowMs {
			own = append(own, Own{Spec: s, Windows: slices.Clone(p.own.windows), UntilMs: p.own.untilMs})
		}
	}
	return specs, live, own
}

// QuarterParts is what was measured over the quarter starting at startMs:
// each part measured over all of it, and the household's draw on each phase
// when known. It first brings every reading up to now.
func (h *Hub) QuarterParts(startMs int64, now time.Time) ([]Quarter, *[3]float64) {
	if h == nil {
		return nil, nil
	}
	nowMs := now.UnixMilli()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.parts {
		h.advanceLocked(p, nowMs)
	}
	h.advanceSiteLocked(nowMs)
	var out []Quarter
	for _, q := range h.quarters[startMs] {
		if _, known := h.parts[q.Name]; known {
			out = append(out, q)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	var site *[3]float64
	if v, ok := h.siteQuarters[startMs]; ok {
		site = &v
	}
	return out, site
}

// PendingRuns lists the finished runs the forecast has not learned.
func (h *Hub) PendingRuns() []Run {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Run, 0, len(h.runs))
	for _, r := range h.runs {
		if _, known := h.parts[r.Name]; known {
			out = append(out, r)
		}
	}
	return out
}

// LearnedRuns drops runs the forecast has learned.
func (h *Hub) LearnedRuns(runs []Run) {
	if h == nil || len(runs) == 0 {
		return
	}
	done := map[[2]any]bool{}
	for _, r := range runs {
		done[[2]any{r.Name, r.StartMs}] = true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs = slices.DeleteFunc(h.runs, func(r Run) bool { return done[[2]any{r.Name, r.StartMs}] })
}

// LearnedStatus is what the forecast has learned about a part.
type LearnedStatus struct {
	Runs            int      `json:"runs"`
	TypicalMinutes  *float64 `json:"typical_minutes,omitempty"`
	TypicalW        *float64 `json:"typical_w,omitempty"`
	HabitQuarters   float64  `json:"habit_quarters"`
	HeatingWPerDegC float64  `json:"heating_w_per_degc"`
	// HabitMAEW and FlatMAEW score the part's habit, and its flat mean as a
	// baseline, on quarters before it learned them.
	HabitMAEW *float64 `json:"habit_mae_w,omitempty"`
	FlatMAEW  *float64 `json:"flat_mae_w,omitempty"`
}

// RestPhases is how the rest of the household splits across the phases.
type RestPhases struct {
	Share    [3]float64 `json:"share"`
	Quarters float64    `json:"quarters"`
}

// SetLearned keeps what the forecast says it has learned, by part name.
func (h *Hub) SetLearned(byName map[string]LearnedStatus, rest *RestPhases) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.learned, h.rest = byName, rest
	h.mu.Unlock()
}

// SetNext keeps what each part is expected to draw, for the status.
func (h *Hub) SetNext(byName map[string][]Window) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.next = byName
	h.mu.Unlock()
}

// Live is a part's reading now.
type Live struct {
	PowerW  float64   `json:"power_w"`
	PhaseW  []float64 `json:"phase_w,omitempty"`
	AtMs    int64     `json:"at_ms"`
	Running bool      `json:"running"`
	SinceMs int64     `json:"since_ms,omitempty"`
}

// OwnForecast is a part's own prediction.
type OwnForecast struct {
	Windows []Window `json:"windows"`
	// UntilMs is set when the windows are all the part draws until then.
	UntilMs int64 `json:"until_ms,omitempty"`
}

// Status is one part as the API shows it.
type Status struct {
	Name        string         `json:"name"`
	Kind        Kind           `json:"kind"`
	Phases      []int          `json:"phases,omitempty"`
	Configured  bool           `json:"configured"`
	Live        *Live          `json:"live,omitempty"`
	OwnForecast *OwnForecast   `json:"own_forecast,omitempty"`
	Learned     *LearnedStatus `json:"learned,omitempty"`
	// Next is what the part is expected to draw in the latest plan, per
	// slot, for the next 24 hours.
	Next []Window `json:"next,omitempty"`
}

func (h *Hub) statusLocked(p *part, nowMs int64) Status {
	st := Status{Name: p.name, Kind: p.kind, Phases: slices.Clone(p.phases), Configured: p.configured}
	if p.liveAt(nowMs) {
		st.Live = &Live{PowerW: p.obs.w, PhaseW: slices.Clone(p.obs.phaseW), AtMs: p.obs.atMs}
		if p.run != nil {
			st.Live.Running, st.Live.SinceMs = true, p.run.startMs
		}
	}
	if p.own != nil {
		st.OwnForecast = &OwnForecast{Windows: slices.Clone(p.own.windows), UntilMs: p.own.untilMs}
	}
	if l, ok := h.learned[p.name]; ok {
		st.Learned = &l
	}
	for _, w := range h.next[p.name] {
		if w.EndMs > nowMs && w.StartMs < nowMs+24*time.Hour.Milliseconds() {
			st.Next = append(st.Next, w)
		}
	}
	return st
}

// Statuses lists every known part.
func (h *Hub) Statuses(now time.Time) []Status {
	if h == nil {
		return nil
	}
	nowMs := now.UnixMilli()
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Status, 0, len(h.parts))
	for _, p := range h.parts {
		out = append(out, h.statusLocked(p, nowMs))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Rest is how the rest of the household splits across the phases, as far as
// the forecast has learned it.
func (h *Hub) Rest() *RestPhases {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rest == nil {
		return nil
	}
	r := *h.rest
	return &r
}

// SitePhases is how many phases the site's grid connection has.
func (h *Hub) SitePhases() int {
	if h == nil {
		return 3
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sitePhases
}

// LeadScore is how the household forecast with the worker's parts in it
// compares with the house forecast alone, at one lead, over the last week:
// the mean absolute error of each on the same slots.
type LeadScore struct {
	// Lead names the lead time: "0-1h", "1-3h", "3-6h", "6-12h", "12-24h"
	// or "24h+".
	Lead      string  `json:"lead"`
	Hours     int     `json:"hours"`
	Days      int     `json:"days"`
	PartsMAEW float64 `json:"parts_mae_w"`
	HouseMAEW float64 `json:"house_mae_w"`
	// Source is what the planner uses at this lead: "energyplan", or "core"
	// where the parts measured clearly worse than none.
	Source string `json:"source"`
}

// SetScore keeps the latest score.
func (h *Hub) SetScore(score []LeadScore) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.score = slices.Clone(score)
	h.mu.Unlock()
}

// Score is the latest score; nil before the parts were ever scored.
func (h *Hub) Score() []LeadScore {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.score)
}
