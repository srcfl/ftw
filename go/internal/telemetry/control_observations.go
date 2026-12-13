package telemetry

import (
	"encoding/json"
	"math"
	"time"
)

// Short, bounded raw observations for independent response checks. These are
// never model estimates or the house-load value derived from energy balance.
type ControlObservation struct {
	PowerW float64
	At     time.Time
	// ConfirmedAt is when a source that reports only changes last confirmed
	// that this sample is still current. It keeps the sample fresh; it never
	// makes a repeated sample count as a new measurement.
	ConfirmedAt time.Time
}
type ControlWindow struct {
	MeanW, MinW, MaxW float64
	First, Last       time.Time
	Count             int
}
type ControlBaseline struct {
	Driver string
	Kind   DerType
	Window ControlWindow
	Points []ControlObservation
}

const ControlWindowDuration = 20 * time.Second

// Caller holds mu. At most 64 points per DER. Controlled consumers retain
// every new source sample: dropping an observed stop could create false
// replacement credit. Other DERs keep at most one point per second.
func (s *Store) recordControlObservation(driver string, kind DerType, power float64, data json.RawMessage, now time.Time) {
	if kind == DerVehicle {
		return
	}
	k := key(driver, kind)
	invalidate := func() { delete(s.controlObservations, k) }
	p, known := ControlPowerObservation(power, data, now)
	if !known || now.Sub(p.At) > 10*time.Second {
		invalidate()
		return
	}
	at := p.At
	if s.controlObservations == nil {
		s.controlObservations = map[string][]ControlObservation{}
	}
	points := s.controlObservations[k]
	if len(points) > 0 && !at.After(points[len(points)-1].At) {
		return
	}
	if kind != DerEV && kind != DerBattery && kind != DerV2X && len(points) > 0 && at.Unix() == points[len(points)-1].At.Unix() {
		points[len(points)-1] = p
	} else {
		points = append(points, p)
	}
	if len(points) > 64 {
		copy(points, points[len(points)-64:])
		points = points[:64]
	}
	s.controlObservations[k] = points
}

func observationWindow(points []ControlObservation, from, now time.Time) ControlWindow {
	var w ControlWindow
	for _, p := range points {
		if p.At.Before(from) || p.At.After(now) {
			continue
		}
		if w.Count == 0 {
			w.MinW, w.MaxW, w.First = p.PowerW, p.PowerW, p.At
		}
		w.MeanW += p.PowerW
		w.MinW = math.Min(w.MinW, p.PowerW)
		w.MaxW = math.Max(w.MaxW, p.PowerW)
		w.Last = p.At
		w.Count++
	}
	if w.Count > 0 {
		w.MeanW /= float64(w.Count)
	}
	return w
}
func (w ControlWindow) Usable(now time.Time) bool {
	return w.Count >= 2 && w.Last.Sub(w.First) >= 5*time.Second && !w.Last.After(now) && now.Sub(w.Last) <= 10*time.Second
}
func (s *Store) controlBaseline(now time.Time) map[string]ControlBaseline {
	result := map[string]ControlBaseline{}
	for k, rd := range s.readings {
		if rd.DerType == DerVehicle {
			continue
		}
		from := now.Add(-ControlWindowDuration)
		w := observationWindow(s.controlObservations[k], from, now)
		if w.Usable(now) {
			result[k] = ControlBaseline{rd.Driver, rd.DerType, w, copyControlPoints(s.controlObservations[k], from, now)}
		}
	}
	return result
}
func (s *Store) ControlWindows(from, now time.Time) map[string]ControlBaseline {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := map[string]ControlBaseline{}
	for k, rd := range s.readings {
		if rd.DerType == DerVehicle {
			continue
		}
		result[k] = ControlBaseline{rd.Driver, rd.DerType, observationWindow(s.controlObservations[k], from, now), copyControlPoints(s.controlObservations[k], from, now)}
	}
	return result
}

func copyControlPoints(points []ControlObservation, from, until time.Time) []ControlObservation {
	var out []ControlObservation
	for _, p := range points {
		if !p.At.Before(from) && !p.At.After(until) {
			out = append(out, p)
		}
	}
	return out
}

// ControlPowerObservation preserves measurement time even when a cloud/status
// poll is fresh. OCPP status frames and cached vendor observations are not new
// power samples. Legacy local drivers retain their fresh-read receipt contract.
func ControlPowerObservation(power float64, data json.RawMessage, receivedAt time.Time) (ControlObservation, bool) {
	var d struct {
		ControlPowerW          *float64             `json:"control_power_w"`
		ControlPowerAvailable  *bool                `json:"control_power_available"`
		ControlPowerConfirmed  bool                 `json:"control_power_confirmed"`
		ControlPowerObservedAt string               `json:"control_power_observed_at"`
		PowerObservedAt        string               `json:"power_observed_at"`
		ForecastPower          *ForecastPowerSample `json:"forecast_power"`
	}
	p := ControlObservation{PowerW: power, At: receivedAt}
	if len(data) > 0 && json.Unmarshal(data, &d) != nil {
		return p, false
	}
	if d.ControlPowerAvailable != nil && !*d.ControlPowerAvailable {
		return p, false
	}
	if d.ForecastPower != nil {
		f := d.ForecastPower
		if f.Version != 1 || !f.Known || f.MeasuredAtMS <= 0 || f.ReceivedAtMS < f.MeasuredAtMS || f.ReceivedAtMS > receivedAt.UnixMilli() {
			return p, false
		}
		p.PowerW, p.At = f.Watts, time.UnixMilli(f.MeasuredAtMS)
	}
	if d.ControlPowerW != nil {
		p.PowerW = *d.ControlPowerW
	}
	stamp := d.PowerObservedAt
	if d.ControlPowerObservedAt != "" {
		stamp = d.ControlPowerObservedAt
	}
	if stamp != "" {
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return p, false
		}
		p.At = at
	}
	if d.ControlPowerConfirmed {
		p.ConfirmedAt = receivedAt
	}
	age := ControlPowerMaxAge(data)
	return p, finite(p.PowerW) && !p.At.After(receivedAt) && receivedAt.Sub(p.Seen()) <= age
}

// Seen is the latest time the source vouched for this sample.
func (p ControlObservation) Seen() time.Time {
	if p.ConfirmedAt.After(p.At) {
		return p.ConfirmedAt
	}
	return p.At
}

// datedPower reports whether data says when its power was measured, as
// ControlPowerObservation reads it.
func datedPower(data json.RawMessage) bool {
	var d struct {
		ControlPowerObservedAt string          `json:"control_power_observed_at"`
		PowerObservedAt        string          `json:"power_observed_at"`
		ForecastPower          json.RawMessage `json:"forecast_power"`
	}
	return len(data) > 0 && json.Unmarshal(data, &d) == nil &&
		(d.ControlPowerObservedAt != "" || d.PowerObservedAt != "" || len(d.ForecastPower) > 0 && string(d.ForecastPower) != "null")
}

// ControlPowerMaxAge is how long a power observation stays current: the
// source's power_max_age_s when it declares one, at most three minutes,
// otherwise one minute.
func ControlPowerMaxAge(data json.RawMessage) time.Duration {
	if age := DeclaredPowerMaxAge(data); age > 0 {
		return age
	}
	return time.Minute
}

// DeclaredPowerMaxAge is the power_max_age_s a source declares, at most
// three minutes, otherwise 0.
func DeclaredPowerMaxAge(data json.RawMessage) time.Duration {
	var d struct {
		PowerMaxAgeS float64 `json:"power_max_age_s"`
	}
	if len(data) == 0 || json.Unmarshal(data, &d) != nil {
		return 0
	}
	age := time.Duration(d.PowerMaxAgeS * float64(time.Second))
	if age <= 0 || age > 3*time.Minute {
		return 0
	}
	return age
}

// freezeStepWindows keeps each completed post-step window with its command,
// so the site comparison neither depends on when a client asks nor changes
// when a household load starts later. Caller holds mu.
func (s *Store) freezeStepWindows(now time.Time) {
	for k, c := range s.commands {
		if c.StepAfter != nil || c.Since.IsZero() || now.Sub(c.Since) < ControlWindowDuration {
			continue
		}
		end := c.Since.Add(ControlWindowDuration)
		windows := map[string]ControlBaseline{}
		for rk, rd := range s.readings {
			if rd.DerType == DerVehicle {
				continue
			}
			windows[rk] = ControlBaseline{rd.Driver, rd.DerType, observationWindow(s.controlObservations[rk], c.Since, end), copyControlPoints(s.controlObservations[rk], c.Since, end)}
		}
		c.StepAfter, c.StepAfterAt = windows, end
		s.commands[k] = c
	}
}
