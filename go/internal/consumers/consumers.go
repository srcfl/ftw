// Package consumers is the one way a consumer tells the planner what it is
// doing: that it runs, what it draws and what it expects to draw. A driver
// that measures one consumer (a Shelly on a sauna, a heat pump's own power
// reading) and an announcement over the local API (Home Assistant, other
// automation, an assistant) fill the same Store. The planner reads it to
// plan energy around those loads.
//
// It only informs the plan. Nothing here commands a consumer; FTW controls
// the energy system, not comfort (VISION.md, "Comfort and heat").
package consumers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Kind says what a consumer is, which decides how its draw meets the load
// forecast.
type Kind string

const (
	// KindHeatPump is space heating and hot water. The load model already
	// expects its average draw through the heating coefficient, so a known
	// draw raises the forecast to at least that draw instead of adding it.
	KindHeatPump Kind = "heat_pump"
	// KindSauna is a sauna heater, a large load the model cannot foresee.
	KindSauna Kind = "sauna"
	// KindOther is any other load the model does not expect; its draw adds.
	KindOther Kind = "other"
)

// ParseKind accepts a known kind; empty means other.
func ParseKind(v string) (Kind, bool) {
	switch k := Kind(strings.TrimSpace(v)); k {
	case "":
		return KindOther, true
	case KindHeatPump, KindSauna, KindOther:
		return k, true
	}
	return "", false
}

// InForecast reports whether the load forecast already holds this kind's
// average draw.
func (k Kind) InForecast() bool { return k == KindHeatPump }

// Source says where a report came from.
type Source string

const (
	// SourceMeasured is Core's own reading of a configured driver.
	SourceMeasured Source = "measured"
	// SourceAnnounced came over the local API.
	SourceAnnounced Source = "announced"
)

// Limits on what one report may say. They keep a mistaken or hostile
// caller from steering the plan with an absurd load or a far horizon.
const (
	MaxW            = 50_000.0
	MaxAhead        = 24 * time.Hour
	MaxWindows      = 48
	MaxAnnounced    = 16
	MaxNameLen      = 64
	defaultMinAhead = 5 * time.Minute
)

// Window is one expected draw: W from StartMs until EndMs.
type Window struct {
	StartMs int64   `json:"start_ms"`
	EndMs   int64   `json:"end_ms"`
	W       float64 `json:"w"`
}

// Report is what one source says about one consumer now.
type Report struct {
	Name    string   `json:"name"`
	Kind    Kind     `json:"kind"`
	Source  Source   `json:"source"`
	Running bool     `json:"running"`
	PowerW  *float64 `json:"power_w,omitempty"`
	Windows []Window `json:"windows,omitempty"`
	// SinceMs is when the running session began, for a measured report.
	SinceMs   int64 `json:"since_ms,omitempty"`
	AtMs      int64 `json:"at_ms"`
	ExpiresMs int64 `json:"expires_ms"`
}

// Announcement is the local API's request body.
type Announcement struct {
	Kind    string   `json:"kind,omitempty"`
	Running bool     `json:"running"`
	PowerW  *float64 `json:"power_w,omitempty"`
	// UntilMs ends the running draw. Required with running and a power_w
	// above zero; ignored otherwise.
	UntilMs int64    `json:"until_ms,omitempty"`
	Windows []Window `json:"windows,omitempty"`
	// ExpiresMs drops the report. Defaults to the last window's end, or
	// one hour for a report with no window; at most 24 h ahead.
	ExpiresMs int64 `json:"expires_ms,omitempty"`
}

// ErrInvalid marks a request the caller must correct.
var ErrInvalid = errors.New("invalid consumer report")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// ValidName accepts 1 to 64 printable characters.
func ValidName(name string) error {
	if name == "" || len(name) > MaxNameLen {
		return invalid("name must be 1 to %d characters", MaxNameLen)
	}
	for _, r := range name {
		if !unicode.IsPrint(r) || r == '/' {
			return invalid("name holds a character it cannot use")
		}
	}
	return nil
}

func validW(w float64) bool { return !math.IsNaN(w) && !math.IsInf(w, 0) && w >= 0 && w <= MaxW }

// Store holds the latest report from each source for each consumer.
type Store struct {
	mu        sync.Mutex
	announced map[string]Report
	measured  map[string]Report
	kinds     map[string]Kind // configured consumers' kinds
	onChange  func(reason string)
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{announced: map[string]Report{}, measured: map[string]Report{}, kinds: map[string]Kind{}}
}

// SetOnChange sets who hears of a change the plan should see, such as the
// planner's replan request. It runs without the store's lock.
func (s *Store) SetOnChange(fn func(reason string)) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Store) changed(reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	fn := s.onChange
	s.mu.Unlock()
	if fn != nil {
		fn(reason)
	}
}

// AnnounceJSON takes an announcement as the local API's JSON body, for a
// path such as an MQTT topic. An empty payload clears the consumer.
func (s *Store) AnnounceJSON(name string, payload []byte, now time.Time) error {
	if len(bytes.TrimSpace(payload)) == 0 {
		s.Clear(name)
		return nil
	}
	var a Announcement
	if err := json.Unmarshal(payload, &a); err != nil {
		return invalid("payload is not an announcement: %v", err)
	}
	_, err := s.Announce(name, a, now)
	return err
}

// SetKinds records the configured consumers, whose kind an announcement for
// the same name keeps.
func (s *Store) SetKinds(kinds map[string]Kind) {
	s.mu.Lock()
	s.kinds = make(map[string]Kind, len(kinds))
	for n, k := range kinds {
		s.kinds[n] = k
	}
	for n := range s.measured {
		if _, ok := kinds[n]; !ok {
			delete(s.measured, n)
		}
	}
	s.mu.Unlock()
}

// Announce validates and stores an announcement, replacing the last one for
// that name.
func (s *Store) Announce(name string, a Announcement, now time.Time) (Report, error) {
	if err := ValidName(name); err != nil {
		return Report{}, err
	}
	kind, ok := ParseKind(a.Kind)
	if !ok {
		return Report{}, invalid("kind must be heat_pump, sauna or other")
	}
	nowMs := now.UnixMilli()
	limitMs := now.Add(MaxAhead).UnixMilli()
	r := Report{Name: name, Kind: kind, Source: SourceAnnounced, Running: a.Running, AtMs: nowMs}
	if a.PowerW != nil {
		if !validW(*a.PowerW) {
			return Report{}, invalid("power_w must be 0 to %.0f W", MaxW)
		}
		w := *a.PowerW
		r.PowerW = &w
	}
	if a.Running && r.PowerW != nil && *r.PowerW > 0 {
		if a.UntilMs <= nowMs || a.UntilMs > limitMs {
			return Report{}, invalid("until_ms must be in the next 24 h when running with power_w")
		}
		r.Windows = append(r.Windows, Window{StartMs: nowMs, EndMs: a.UntilMs, W: *r.PowerW})
	}
	// until_ms is left out of a consumer that draws nothing now, so one
	// automation can send the same body whether it runs or not.
	if len(a.Windows)+len(r.Windows) > MaxWindows {
		return Report{}, invalid("at most %d windows", MaxWindows)
	}
	for i, w := range a.Windows {
		switch {
		case !validW(w.W):
			return Report{}, invalid("window %d: w must be 0 to %.0f W", i, MaxW)
		case w.EndMs <= w.StartMs:
			return Report{}, invalid("window %d ends before it starts", i)
		case w.EndMs <= nowMs:
			return Report{}, invalid("window %d is over", i)
		case w.StartMs > limitMs || w.EndMs > limitMs:
			return Report{}, invalid("window %d reaches past the next 24 h", i)
		}
		r.Windows = append(r.Windows, w)
	}
	sort.Slice(r.Windows, func(i, j int) bool { return r.Windows[i].StartMs < r.Windows[j].StartMs })
	switch {
	case a.ExpiresMs != 0:
		if a.ExpiresMs <= nowMs || a.ExpiresMs > limitMs {
			return Report{}, invalid("expires_ms must be in the next 24 h")
		}
		r.ExpiresMs = a.ExpiresMs
	case len(r.Windows) > 0:
		for _, w := range r.Windows {
			r.ExpiresMs = max(r.ExpiresMs, w.EndMs)
		}
	default:
		r.ExpiresMs = now.Add(time.Hour).UnixMilli()
	}
	s.mu.Lock()
	if k, ok := s.kinds[name]; ok {
		r.Kind = k
	}
	s.dropExpiredLocked(nowMs)
	if _, exists := s.announced[name]; !exists && len(s.announced) >= MaxAnnounced {
		s.mu.Unlock()
		return Report{}, invalid("at most %d announced consumers; clear one first", MaxAnnounced)
	}
	s.announced[name] = r
	s.mu.Unlock()
	s.changed("consumer_announced")
	return r, nil
}

// Clear drops a consumer's announcement. It reports whether one was held.
func (s *Store) Clear(name string) bool {
	s.mu.Lock()
	_, ok := s.announced[name]
	delete(s.announced, name)
	s.mu.Unlock()
	if ok {
		s.changed("consumer_cleared")
	}
	return ok
}

func (s *Store) setMeasured(r Report) {
	s.mu.Lock()
	s.measured[r.Name] = r
	s.mu.Unlock()
}

func (s *Store) clearMeasured(name string) {
	s.mu.Lock()
	delete(s.measured, name)
	s.mu.Unlock()
}

func (s *Store) dropExpiredLocked(nowMs int64) {
	for n, r := range s.announced {
		if r.ExpiresMs <= nowMs {
			delete(s.announced, n)
		}
	}
	for n, r := range s.measured {
		if r.ExpiresMs <= nowMs {
			delete(s.measured, n)
		}
	}
}

// Reports returns every live report, by name then source.
func (s *Store) Reports(now time.Time) []Report {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.dropExpiredLocked(now.UnixMilli())
	out := make([]Report, 0, len(s.announced)+len(s.measured))
	for _, r := range s.measured {
		out = append(out, cloneReport(r))
	}
	for _, r := range s.announced {
		out = append(out, cloneReport(r))
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Source < out[j].Source
	})
	return out
}

func cloneReport(r Report) Report {
	r.Windows = append([]Window(nil), r.Windows...)
	if r.PowerW != nil {
		w := *r.PowerW
		r.PowerW = &w
	}
	return r
}
