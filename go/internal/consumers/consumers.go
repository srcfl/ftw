// Package consumers is the way in for the known parts of a household's
// load: a sauna, a heat pump, a stove, a charger someone else controls. Each
// part reports what it draws, on one shared path for a driver's reading, the
// local API and Home Assistant, and may give its own prediction.
//
// Core measures each part: its live draw, its mean over each closed quarter,
// and its runs as records. The forecast worker learns from them and forecasts
// the parts; without it, Core plans with each part's own prediction alone.
//
// It only informs the plan. Nothing here commands a device; FTW controls the
// energy system, not comfort (VISION.md, "Comfort and heat").
package consumers

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Kind says what a part is.
type Kind string

const (
	KindHeatPump    Kind = "heat_pump"
	KindSauna       Kind = "sauna"
	KindEVCharger   Kind = "ev_charger"
	KindStove       Kind = "stove"
	KindWaterHeater Kind = "water_heater"
	KindOther       Kind = "other"
)

// Kinds lists the kinds a caller may name.
func Kinds() []Kind {
	return []Kind{KindHeatPump, KindSauna, KindEVCharger, KindStove, KindWaterHeater, KindOther}
}

// ParseKind accepts a known kind; empty means other.
func ParseKind(v string) (Kind, bool) {
	k := Kind(strings.TrimSpace(v))
	if k == "" {
		return KindOther, true
	}
	return k, slices.Contains(Kinds(), k)
}

// Limits on what one input may say. They keep a mistaken or hostile caller
// from steering the plan with an absurd load or a far horizon.
const (
	MaxW          = 50_000.0
	MaxAhead      = 48 * time.Hour
	MaxWindows    = 192
	MaxParts      = 16
	MaxNameLen    = 64
	MaxPhases     = 3
	MaxRunMinutes = 24 * 60
)

// Window is one expected draw: W from StartMs until EndMs.
type Window struct {
	StartMs int64   `json:"start_ms"`
	EndMs   int64   `json:"end_ms"`
	W       float64 `json:"w"`
}

// Input is what a part says, as the local API's body and the Home Assistant
// topic's payload. Every field is optional.
type Input struct {
	// Kind and Phases describe the part. A configured part keeps its
	// configuration.
	Kind   string `json:"kind,omitempty"`
	Phases []int  `json:"phases,omitempty"`
	// PowerW, or PhaseW per phase, is what it draws now. Core learns from
	// it and it tells Core a run has begun or ended. It holds for
	// ObservationHold unless sent again.
	PowerW *float64  `json:"power_w,omitempty"`
	PhaseW []float64 `json:"phase_w,omitempty"`
	// Forecast is the part's own prediction, which wins inside each window.
	// With ForecastUntilMs the part says its windows are all it will draw
	// until then, as a charge plan does: time between them is 0 W. Without
	// it the forecast fills the gaps. An empty list takes the prediction
	// back.
	Forecast        []Window `json:"forecast,omitempty"`
	ForecastUntilMs int64    `json:"forecast_until_ms,omitempty"`
}

// ObservationHold is how long a reported draw stands without a new one.
// Home Assistant sends on change; a part that reports must also repeat its
// draw within this time, or Core stops counting it as live.
const ObservationHold = 15 * time.Minute

// ErrInvalid marks a request the caller must correct.
var ErrInvalid = errors.New("invalid consumer input")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// ValidName accepts 1 to 64 printable characters without a slash.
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

// ValidPhases accepts distinct phases from 1 to 3.
func ValidPhases(phases []int) error {
	if len(phases) > MaxPhases {
		return invalid("phases holds at most %d entries", MaxPhases)
	}
	seen := map[int]bool{}
	for _, p := range phases {
		if p < 1 || p > MaxPhases || seen[p] {
			return invalid("phases must be distinct numbers from 1 to %d", MaxPhases)
		}
		seen[p] = true
	}
	return nil
}

// observation is one validated draw.
type observation struct {
	w      float64
	phaseW []float64 // nil, or one entry per phase
	atMs   int64
	holdMs int64
}

func (o *observation) freshAt(ms int64) bool {
	return o != nil && ms >= o.atMs && ms-o.atMs <= o.holdMs
}

// ownForecast is a part's validated prediction.
type ownForecast struct {
	windows []Window
	fromMs  int64
	untilMs int64 // 0: only the windows
	endMs   int64 // when it says nothing more
}

// same says two forecasts say the same: the same windows, to the same
// time.
func (f *ownForecast) same(o *ownForecast) bool {
	if f == nil || o == nil {
		return f == o
	}
	return f.untilMs == o.untilMs && slices.Equal(f.windows, o.windows)
}

// overlaps says the forecast speaks for part of [a, b): a window there, or
// a whole plan that reaches it.
func (f *ownForecast) overlaps(a, b int64) bool {
	return f != nil && b > f.fromMs && speaks(f.windows, f.untilMs, a, b)
}

func speaks(windows []Window, untilMs, a, b int64) bool {
	if a < untilMs {
		return true
	}
	for _, w := range windows {
		if w.StartMs < b && a < w.EndMs {
			return true
		}
	}
	return false
}

// parsed is a validated Input.
type parsed struct {
	kind     Kind
	hasKind  bool
	phases   []int
	obs      *observation
	forecast *ownForecast
	// withdraw takes the part's forecast back.
	withdraw bool
}

func parseInput(in Input, now time.Time) (parsed, error) {
	var out parsed
	if in.Kind != "" {
		k, ok := ParseKind(in.Kind)
		if !ok {
			return out, invalid("kind must be one of %s", kindList())
		}
		out.kind, out.hasKind = k, true
	}
	if err := ValidPhases(in.Phases); err != nil {
		return out, err
	}
	out.phases = slices.Clone(in.Phases)
	nowMs := now.UnixMilli()
	if in.PowerW != nil || len(in.PhaseW) > 0 {
		o, err := newObservation(in.PowerW, in.PhaseW, nowMs, ObservationHold)
		if err != nil {
			return out, err
		}
		out.obs = o
	}
	if len(in.Forecast) > 0 || in.ForecastUntilMs != 0 {
		f, err := newOwnForecast(in.Forecast, in.ForecastUntilMs, now)
		if err != nil {
			return out, err
		}
		out.forecast = f
	}
	out.withdraw = in.Forecast != nil && out.forecast == nil
	return out, nil
}

// newObservation validates a draw. With phase readings and no total, the
// total is their sum.
func newObservation(powerW *float64, phaseW []float64, atMs int64, hold time.Duration) (*observation, error) {
	if len(phaseW) > MaxPhases {
		return nil, invalid("phase_w holds at most %d entries", MaxPhases)
	}
	o := &observation{atMs: atMs, holdMs: hold.Milliseconds()}
	var sum float64
	for i, w := range phaseW {
		if !validW(w) {
			return nil, invalid("phase_w[%d] must be 0 to %.0f W", i, MaxW)
		}
		sum += w
	}
	if len(phaseW) > 0 {
		o.phaseW = slices.Clone(phaseW)
		o.w = sum
	}
	if powerW != nil {
		if !validW(*powerW) {
			return nil, invalid("power_w must be 0 to %.0f W", MaxW)
		}
		o.w = *powerW
	}
	return o, nil
}

func newOwnForecast(windows []Window, untilMs int64, now time.Time) (*ownForecast, error) {
	if len(windows) > MaxWindows {
		return nil, invalid("forecast holds at most %d windows", MaxWindows)
	}
	nowMs := now.UnixMilli()
	limitMs := now.Add(MaxAhead).UnixMilli()
	f := &ownForecast{fromMs: nowMs, windows: slices.Clone(windows)}
	slices.SortFunc(f.windows, func(a, b Window) int {
		switch {
		case a.StartMs < b.StartMs:
			return -1
		case a.StartMs > b.StartMs:
			return 1
		}
		return 0
	})
	var last int64
	for i, w := range f.windows {
		switch {
		case !validW(w.W):
			return nil, invalid("forecast window %d: w must be 0 to %.0f W", i, MaxW)
		case w.EndMs <= w.StartMs:
			return nil, invalid("forecast window %d ends before it starts", i)
		case w.EndMs > limitMs:
			return nil, invalid("forecast window %d reaches past the next %d h", i, int(MaxAhead.Hours()))
		case i > 0 && w.StartMs < f.windows[i-1].EndMs:
			return nil, invalid("forecast windows overlap")
		}
		last = max(last, w.EndMs)
	}
	if untilMs != 0 {
		if untilMs <= nowMs || untilMs > limitMs {
			return nil, invalid("forecast_until_ms must be in the next %d h", int(MaxAhead.Hours()))
		}
		f.untilMs = untilMs
	}
	f.endMs = max(last, f.untilMs)
	if f.endMs <= nowMs {
		return nil, invalid("the forecast is over")
	}
	return f, nil
}

func kindList() string {
	names := make([]string, 0, len(Kinds()))
	for _, k := range Kinds() {
		names = append(names, string(k))
	}
	return strings.Join(names, ", ")
}
