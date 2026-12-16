// Package heatrules is a household's own rules for when heat is made: pause
// the heat pump in dear hours and preheat before them, time the hot water,
// close and reopen the rooms' loops, keep electric floors at their comfort,
// and live with a fire in a stove.
//
// It grew from the two scripts that ran one house, and is tested against
// them decision for decision. Every room, sensor and number is the owner's;
// a rule that is left out does nothing. It reads what it is given, keeps its
// state in what it is given, and sends nothing.
package heatrules

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Config is the owner's rules.
type Config struct {
	Pump   *Pump   `yaml:"pump,omitempty" json:"pump,omitempty"`
	Floors *Floors `yaml:"floors,omitempty" json:"floors,omitempty"`
	// Write is where the rules are sent once heat.write is on too.
	// Without it they run in shadow.
	Write *Write `yaml:"write,omitempty" json:"write,omitempty"`
}

// Write names the controls of the heat pump and of the rooms with electric
// floors, "<driver>/<control>". One that is left out stays in shadow. The
// loops are never written: their thermostats keep a setpoint when FTW stops.
type Write struct {
	Pause    *PauseControl    `yaml:"pause,omitempty" json:"pause,omitempty"`
	Curve    string           `yaml:"curve,omitempty" json:"curve,omitempty"`
	HotWater *HotWaterControl `yaml:"hot_water,omitempty" json:"hot_water,omitempty"`
	Tank     *Tank            `yaml:"tank,omitempty" json:"tank,omitempty"`
	// Floors is each room's setpoint control, by the room's name in
	// Floors.Rooms.
	Floors map[string]string `yaml:"floors,omitempty" json:"floors,omitempty"`
}

// PauseControl is the control that pauses the heat pump, and the value that
// does.
type PauseControl struct {
	Control string  `yaml:"control" json:"control"`
	Value   float64 `yaml:"value" json:"value"`
}

// HotWaterControl is the hot water mode and its values for less and more.
type HotWaterControl struct {
	Control string  `yaml:"control" json:"control"`
	Economy float64 `yaml:"economy" json:"economy"`
	Comfort float64 `yaml:"comfort" json:"comfort"`
}

// Controls are the controls that are set.
func (w *Write) Controls() []string {
	if w == nil {
		return nil
	}
	var out []string
	if w.Pause != nil {
		out = append(out, w.Pause.Control)
	}
	if w.Curve != "" {
		out = append(out, w.Curve)
	}
	if w.HotWater != nil {
		out = append(out, w.HotWater.Control)
	}
	for _, c := range w.Floors {
		out = append(out, c)
	}
	return out
}

func (w *Write) validate(p *Pump, f *Floors) error {
	if w == nil {
		return nil
	}
	if p == nil && (w.Pause != nil || w.Curve != "" || w.HotWater != nil) {
		return errors.New("pause, curve and hot_water write the pump's rules, and there are none")
	}
	for name := range w.Floors {
		if f == nil || !slices.ContainsFunc(f.Rooms, func(r FloorRoom) bool { return r.Name == name }) {
			return fmt.Errorf("floors: %q is not one of the rules' floors", name)
		}
	}
	if len(w.Controls()) == 0 {
		return errors.New("name at least one control")
	}
	seen := map[string]bool{}
	for _, c := range w.Controls() {
		if driver, control, ok := strings.Cut(c, "/"); !ok || driver == "" || control == "" || strings.Contains(control, "/") {
			return fmt.Errorf("%q must be \"<driver>/<control>\"", c)
		}
		if seen[c] {
			return fmt.Errorf("%s is used twice", c)
		}
		seen[c] = true
	}
	if h := w.HotWater; h != nil && h.Economy == h.Comfort {
		return errors.New("hot_water: economy and comfort must differ")
	}
	// A pause and a lower hot water mode both stop the tank from reheating.
	if (w.Pause != nil || w.HotWater != nil) && p.HotWaterTop == "" {
		return errors.New("pause and hot_water need pump.hot_water_top, to keep the tank warm")
	}
	return w.Tank.validate()
}

// Economy is cooler comfort on dear days.
type Economy struct {
	// Mode is "auto" (or empty), "comfort" or "economy". Auto is economy on a
	// day whose mean price is above OverPrice.
	Mode      string  `yaml:"mode,omitempty" json:"mode,omitempty"`
	OverPrice float64 `yaml:"over_price" json:"over_price"`
	LowerC    float64 `yaml:"lower_c" json:"lower_c"` // all of the rules' floors
	// CurveOffset is the heat curve's through such a day, and Limits its
	// longer pauses. For the pump only.
	CurveOffset float64 `yaml:"curve_offset,omitempty" json:"curve_offset,omitempty"`
	Limits      []Limit `yaml:"limits,omitempty" json:"limits,omitempty"`
	// Tank keeps the curve from being lowered further than the tank can
	// follow. Nil lowers it by all of CurveOffset.
	Tank *TankCurve `yaml:"tank,omitempty" json:"tank,omitempty"`
}

// TankCurve is the setpoint of the tank the house is fed from, with the curve
// not lowered: AtZeroC when it is 0 °C outdoors, PerK less for each degree
// milder, and never under MinC. At MinC a lower curve only mixes colder water
// for the rooms. The pump works against the same tank and is no more
// efficient for it.
type TankCurve struct {
	AtZeroC float64 `yaml:"at_zero_c" json:"at_zero_c"`
	PerK    float64 `yaml:"per_k" json:"per_k"`
	MinC    float64 `yaml:"min_c" json:"min_c"`
}

// offset is how far the curve is lowered, in half degrees.
func (e *Economy) offset(outdoor *float64) float64 {
	if e.Tank == nil || outdoor == nil {
		return e.CurveOffset
	}
	room := e.Tank.AtZeroC - e.Tank.PerK**outdoor - e.Tank.MinC
	if room < 0.5 {
		return 0
	}
	return max(e.CurveOffset, -math.Floor(room*2)/2)
}

func (e *Economy) on(mean float64, known bool) bool {
	if e == nil {
		return false
	}
	switch e.Mode {
	case "comfort":
		return false
	case "economy":
		return true
	}
	return known && mean > e.OverPrice
}

// Limit allows a pause of MaxMinutes while it is MinOutdoorC or warmer. The
// first that fits is used, so they are listed mildest first.
type Limit struct {
	MinOutdoorC float64 `yaml:"min_outdoor_c" json:"min_outdoor_c"`
	MaxMinutes  int     `yaml:"max_minutes" json:"max_minutes"`
}

// Room is a water-heated room. Its readings are "<driver>/<metric>".
type Room struct {
	Name     string `yaml:"name" json:"name"`
	Sensor   string `yaml:"sensor" json:"sensor"`
	Setpoint string `yaml:"setpoint,omitempty" json:"setpoint,omitempty"`
	// Decides is that the room's temperature may stop a pause. Leave it out
	// for a sensor that sits badly.
	Decides bool    `yaml:"decides" json:"decides"`
	HomeC   float64 `yaml:"home_c,omitempty" json:"home_c,omitempty"` // its setpoint when none is read
}

// Pump is the heat pump's rules.
type Pump struct {
	// Outdoor, HotWaterTop and Offset are the pump's readings.
	Outdoor     string `yaml:"outdoor,omitempty" json:"outdoor,omitempty"`
	HotWaterTop string `yaml:"hot_water_top,omitempty" json:"hot_water_top,omitempty"`
	Offset      string `yaml:"offset,omitempty" json:"offset,omitempty"`
	// EveryMinutes is how often the rules are asked.
	EveryMinutes int    `yaml:"every_minutes" json:"every_minutes"`
	Rooms        []Room `yaml:"rooms" json:"rooms"`
	// MinC is the coldest a deciding room may be in a pause, and MinForecastC
	// the coldest the house model may put it twelve hours on.
	MinC         float64 `yaml:"min_c" json:"min_c"`
	MinForecastC float64 `yaml:"min_forecast_c" json:"min_forecast_c"`
	// RoomFallKPerH is how fast a room falls with its loop closed.
	RoomFallKPerH float64 `yaml:"room_fall_k_per_h" json:"room_fall_k_per_h"`

	Economy *Economy `yaml:"economy,omitempty" json:"economy,omitempty"`

	// The pause. MinSaving is per pause, in the price's unit times kWh.
	Limits           []Limit `yaml:"limits" json:"limits"`
	PauseOffset      float64 `yaml:"pause_offset" json:"pause_offset"`
	MinMinutes       int     `yaml:"min_minutes" json:"min_minutes"`
	MaxMinutesPerDay int     `yaml:"max_minutes_per_day" json:"max_minutes_per_day"`
	RestH            float64 `yaml:"rest_h" json:"rest_h"`
	PaybackH         float64 `yaml:"payback_h" json:"payback_h"`
	MinSaving        float64 `yaml:"min_saving" json:"min_saving"`
	MinPriceGap      float64 `yaml:"min_price_gap" json:"min_price_gap"`
	// MaxShiftKW caps the electricity a pause is taken to move, and PauseShare
	// is the share of it that stops, for a model with no three-hour guess.
	MaxShiftKW float64 `yaml:"max_shift_kw" json:"max_shift_kw"`
	PauseShare float64 `yaml:"pause_share" json:"pause_share"`
	// Peak is the pause while the house model is not trusted.
	Peak Peak `yaml:"peak" json:"peak"`

	Preheat  *Preheat  `yaml:"preheat,omitempty" json:"preheat,omitempty"`
	PreLower *PreLower `yaml:"pre_lower,omitempty" json:"pre_lower,omitempty"`
	Milder   *Milder   `yaml:"milder,omitempty" json:"milder,omitempty"`
	HotWater *HotWater `yaml:"hot_water,omitempty" json:"hot_water,omitempty"`
	Loops    *Loops    `yaml:"loops,omitempty" json:"loops,omitempty"`
	Fire     *FireRule `yaml:"fire,omitempty" json:"fire,omitempty"`
}

// Peak is a price at least MinPrice, Factor times and MinDiff above the
// lowest of the next WindowH hours.
type Peak struct {
	MinPrice float64 `yaml:"min_price" json:"min_price"`
	Factor   float64 `yaml:"factor" json:"factor"`
	MinDiff  float64 `yaml:"min_diff" json:"min_diff"`
	WindowH  float64 `yaml:"window_h" json:"window_h"`
}

// Preheat raises the curve in the cheapest MaxH hours of the LookH before a
// pause, if they cost at most PriceFactor of its price, MinDiff less than it
// and MeanFactor of the day's mean. It stops when a room reaches StopC.
type Preheat struct {
	Offset      float64 `yaml:"offset" json:"offset"`
	SoftOffset  float64 `yaml:"soft_offset" json:"soft_offset"` // the first SoftMinutes
	SoftMinutes float64 `yaml:"soft_minutes" json:"soft_minutes"`
	LookH       float64 `yaml:"look_h" json:"look_h"`
	MaxH        float64 `yaml:"max_h" json:"max_h"`
	PriceFactor float64 `yaml:"price_factor" json:"price_factor"`
	MinDiff     float64 `yaml:"min_diff" json:"min_diff"`
	MeanFactor  float64 `yaml:"mean_factor" json:"mean_factor"`
	StopC       float64 `yaml:"stop_c" json:"stop_c"`
}

// PreLower lowers the curve as in a pause up to Minutes before one, when the
// price is already DearFactor of the mean.
type PreLower struct {
	Minutes    float64 `yaml:"minutes" json:"minutes"`
	DearFactor float64 `yaml:"dear_factor" json:"dear_factor"`
}

// Milder lowers the curve when hours FromH up to ToH ahead are RiseK milder.
type Milder struct {
	FromH  int     `yaml:"from_h" json:"from_h"`
	ToH    int     `yaml:"to_h" json:"to_h"`
	RiseK  float64 `yaml:"rise_k" json:"rise_k"`
	Offset float64 `yaml:"offset" json:"offset"`
}

// HotWater times the hot water. Economy is asked for in a pause and when the
// price is DearFactor of the mean, unless the tank is under MinC. Comfort is
// asked for in the cheapest ComfortH hours, at most CheapFactor of the mean,
// when a price PeakFactor times and PeakDiff above is within PeakWithinH.
type HotWater struct {
	MinC        float64 `yaml:"min_c" json:"min_c"`
	MarginC     float64 `yaml:"margin_c" json:"margin_c"` // the model's own error
	DearFactor  float64 `yaml:"dear_factor" json:"dear_factor"`
	ComfortH    float64 `yaml:"comfort_h" json:"comfort_h"`
	CheapFactor float64 `yaml:"cheap_factor" json:"cheap_factor"`
	PeakFactor  float64 `yaml:"peak_factor" json:"peak_factor"`
	PeakDiff    float64 `yaml:"peak_diff" json:"peak_diff"`
	PeakWithinH float64 `yaml:"peak_within_h" json:"peak_within_h"`
}

// Loops closes the rooms' loops in a pause by setting them to SetbackC. A
// room under OpenBelowC keeps its own until it is CloseAtC. Afterwards they
// open StepMinutes apart.
type Loops struct {
	SetbackC    float64 `yaml:"setback_c" json:"setback_c"`
	OpenBelowC  float64 `yaml:"open_below_c" json:"open_below_c"`
	CloseAtC    float64 `yaml:"close_at_c" json:"close_at_c"`
	StepMinutes float64 `yaml:"step_minutes" json:"step_minutes"`
}

// FireRule finds a fire in a stove and may pause the heat pump on its heat.
// Rooms are counted from 0 in Pump.Rooms.
type FireRule struct {
	// Act pauses. Without it the rule only says when it would, and learns.
	Act    bool `yaml:"act,omitempty" json:"act,omitempty"`
	Room   int  `yaml:"room" json:"room"`                       // with the stove
	Beside int  `yaml:"beside" json:"beside"`                   // that does not follow
	Third  *int `yaml:"third,omitempty" json:"third,omitempty"` // that cools with it
	// RiseK in an hour, with BesideShare of it at most beside, is a fire. Its
	// heat lasts MinAfterH to MaxAfterH after the top.
	RiseK       float64 `yaml:"rise_k" json:"rise_k"`
	BesideShare float64 `yaml:"beside_share" json:"beside_share"`
	MinAfterH   float64 `yaml:"min_after_h" json:"min_after_h"`
	MaxAfterH   float64 `yaml:"max_after_h" json:"max_after_h"`
	PriceFactor float64 `yaml:"price_factor" json:"price_factor"`
	// The heat pump is let go MarginK above the level before the fire: the
	// house is slow. It shrinks by MarginStepK per fire to MarginMinK, and
	// grows by MarginLowK per fire that left the room TooLowK under it.
	MarginK          float64 `yaml:"margin_k" json:"margin_k"`
	MarginMinK       float64 `yaml:"margin_min_k" json:"margin_min_k"`
	MarginStepK      float64 `yaml:"margin_step_k" json:"margin_step_k"`
	MarginLowK       float64 `yaml:"margin_low_k" json:"margin_low_k"`
	TooLowK          float64 `yaml:"too_low_k" json:"too_low_k"`
	MaxMinutes       float64 `yaml:"max_minutes" json:"max_minutes"`
	RestMinutes      float64 `yaml:"rest_minutes" json:"rest_minutes"`
	MaxMinutesPerDay float64 `yaml:"max_minutes_per_day" json:"max_minutes_per_day"`
}

// finiteAll refuses a NaN or infinity anywhere in v.
func finiteAll(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Float64:
		return !math.IsNaN(v.Float()) && !math.IsInf(v.Float(), 0)
	case reflect.Pointer:
		return v.IsNil() || finiteAll(v.Elem())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !finiteAll(v.Field(i)) {
				return false
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			if !finiteAll(v.Index(i)) {
				return false
			}
		}
	}
	return true
}

// Validate refuses rules that cannot be read one way.
func (c *Config) Validate() error {
	if c == nil {
		return nil
	}
	if !finiteAll(reflect.ValueOf(*c)) {
		return errors.New("every number must be finite")
	}
	if c.Pump != nil {
		if err := c.Pump.validate(); err != nil {
			return fmt.Errorf("pump: %w", err)
		}
	}
	if c.Floors != nil {
		if err := c.Floors.validate(); err != nil {
			return fmt.Errorf("floors: %w", err)
		}
	}
	if err := c.Write.validate(c.Pump, c.Floors); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

func (e *Economy) validate() error {
	if e == nil {
		return nil
	}
	if e.Mode != "" && e.Mode != "auto" && e.Mode != "comfort" && e.Mode != "economy" {
		return fmt.Errorf("economy: mode %q is not auto, comfort or economy", e.Mode)
	}
	if e.LowerC < 0 || e.LowerC > 3 {
		return errors.New("economy: lower_c must be 0 to 3")
	}
	if t := e.Tank; t != nil && (t.PerK <= 0 || t.MinC < 20 || t.AtZeroC <= t.MinC || t.AtZeroC > 70) {
		return errors.New("economy: tank needs per_k above 0, min_c of 20 or more and at_zero_c above it, up to 70")
	}
	return nil
}

func validLimits(ls []Limit) error {
	for i, l := range ls {
		if l.MaxMinutes < 1 || l.MaxMinutes > 360 {
			return errors.New("limits: max_minutes must be 1 to 360")
		}
		if i > 0 && l.MinOutdoorC >= ls[i-1].MinOutdoorC {
			return errors.New("limits: list them mildest first")
		}
	}
	return nil
}

func (p *Pump) validate() error {
	decides := false
	for _, r := range p.Rooms {
		if r.Name == "" || r.Sensor == "" {
			return errors.New("rooms: each needs a name and a sensor")
		}
		decides = decides || r.Decides
	}
	if !decides {
		return errors.New("rooms: at least one must decide")
	}
	if p.EveryMinutes < 1 || p.EveryMinutes > 15 {
		return errors.New("every_minutes must be 1 to 15")
	}
	if p.MinC < 5 || p.MinC > 30 || p.RoomFallKPerH <= 0 {
		return errors.New("min_c must be 5 to 30 and room_fall_k_per_h above 0")
	}
	if len(p.Limits) == 0 {
		return errors.New("limits: a pause needs at least one")
	}
	if err := validLimits(p.Limits); err != nil {
		return err
	}
	if err := p.Economy.validate(); err != nil {
		return err
	}
	if p.Economy != nil {
		if err := validLimits(p.Economy.Limits); err != nil {
			return fmt.Errorf("economy: %w", err)
		}
	}
	if p.MinMinutes < 15 || p.MaxMinutesPerDay < p.MinMinutes || p.MaxMinutesPerDay > 720 || p.RestH < 0 || p.PaybackH < 1 {
		return errors.New("need min_minutes of 15 or more, max_minutes_per_day up to 720, rest_h of 0 or more and payback_h of 1 or more")
	}
	if p.MinSaving < 0 || p.MinPriceGap < 0 || p.MaxShiftKW <= 0 || p.PauseShare < 0 || p.PauseShare > 1 {
		return errors.New("min_saving and min_price_gap must not be negative, max_shift_kw must be above 0 and pause_share 0 to 1")
	}
	if p.Peak.Factor <= 1 || p.Peak.WindowH <= 0 {
		return errors.New("peak: factor must be above 1 and window_h above 0")
	}
	for _, o := range []float64{p.PauseOffset} {
		if o > 0 {
			return errors.New("pause_offset must not raise the curve")
		}
	}
	if h := p.Preheat; h != nil && (h.Offset < 0 || h.SoftOffset < 0 || h.LookH <= 0 || h.MaxH <= 0 || h.StopC <= p.MinC) {
		return errors.New("preheat: offsets must not lower the curve, look_h and max_h must be above 0 and stop_c above min_c")
	}
	if w := p.HotWater; w != nil && (w.MinC < 40 || w.MinC > 70 || w.ComfortH < 0) {
		return errors.New("hot_water: min_c must be 40 to 70")
	}
	if l := p.Loops; l != nil && (l.CloseAtC < l.OpenBelowC || l.StepMinutes < 0) {
		return errors.New("loops: close_at_c must not be under open_below_c")
	}
	if f := p.Fire; f != nil {
		in := func(i int) bool { return i >= 0 && i < len(p.Rooms) }
		if !in(f.Room) || !in(f.Beside) || f.Room == f.Beside || (f.Third != nil && !in(*f.Third)) {
			return errors.New("fire: room and beside must be two of the rooms")
		}
		if f.RiseK <= 0 || f.MinAfterH < 2 || f.MaxAfterH < f.MinAfterH || f.MaxAfterH > 24 || f.MarginMinK < 0 {
			return errors.New("fire: need rise_k above 0, 2 <= min_after_h <= max_after_h <= 24 and margin_min_k of 0 or more")
		}
	}
	return nil
}

// DayMean is the mean price of the day the comfort is for: today, or from
// eight in the evening tomorrow once it is known. A day is known at 22 hours.
func DayMean(slots []Slot, now float64, loc *time.Location) (float64, bool) {
	t := time.Unix(int64(now), 0).In(loc)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	mean := func(from time.Time) (float64, bool) {
		in := between(slots, float64(from.Unix()), float64(from.AddDate(0, 0, 1).Unix()))
		s := sum(in, secs)
		if s < 22*3600 {
			return 0, false
		}
		return sum(in, cost) / s, true
	}
	if t.Hour() >= 20 {
		if m, ok := mean(day.AddDate(0, 0, 1)); ok {
			return m, true
		}
	}
	return mean(day)
}
