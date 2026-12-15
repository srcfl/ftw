package heatrun

import (
	"fmt"
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/heatplan"
	"github.com/srcfl/ftw/go/internal/heattwin"
)

// hotWaterFloorC is docs/adr/0012's floor, for an owner who set none.
const hotWaterFloorC = 50

// PausePlan is when the heat pump would stand still. It is shadow: Core
// writes nothing from it.
type PausePlan struct {
	// Active is whether it would stand still now.
	Active bool `json:"active"`
	// Reason is why there is no pause now, or why none can be planned.
	Reason string `json:"reason,omitempty"`
	// ShiftKW is the electricity a pause moves, by the house model.
	ShiftKW float64       `json:"shift_kw"`
	Windows []PauseWindow `json:"windows"`
}

// PauseWindow is one pause, running or to come.
type PauseWindow struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Saving float64   `json:"saving"`
}

// pauseFacts is what the house model says of a pause from now, or why it may
// not be used. What must hold is judged with the model's own mean error
// against it.
func pauseFacts(p *config.HeatPause, zones []heattwin.Zone) (shiftKW float64, why string) {
	byID, bySensor := map[string]heattwin.Zone{}, map[string]heattwin.Zone{}
	for _, z := range zones {
		byID[z.ID] = z
		if z.Kind == heattwin.KindLoop {
			bySensor[z.Sensor] = z
		}
	}
	if len(zones) == 0 {
		return 0, "no current house model"
	}
	power, ok := byID["power3"]
	if !ok {
		return 0, "the house model does not guess the heat pump's power"
	}
	if power.Challenger.Status != "trusted" || power.Challenger.Ahead == nil || power.Challenger.Off == nil {
		return 0, "the house model's power guess is not trusted"
	}
	shiftKW = *power.Challenger.Ahead - *power.Challenger.Off
	if !(shiftKW > 0) {
		return 0, "a pause would move no electricity now"
	}
	if hw, ok := byID["hw3"]; ok {
		floor := float64(hotWaterFloorC)
		if p.HotWaterMinC != nil {
			floor = *p.HotWaterMinC
		}
		if hw.Challenger.Status != "trusted" || hw.Challenger.Off == nil {
			return shiftKW, "the house model's hot water guess is not trusted"
		}
		if end := *hw.Challenger.Off - hw.Challenger.MAE; end < floor {
			return shiftKW, fmt.Sprintf("the hot water could fall to %.1f °C", end)
		}
	}
	for _, r := range p.Rooms {
		z, ok := bySensor[r.Sensor]
		if !ok || z.Challenger.Off == nil {
			return shiftKW, fmt.Sprintf("the house model has no guess for %s", r.Sensor)
		}
		if z.Challenger.Status != "trusted" {
			return shiftKW, fmt.Sprintf("the house model's guess for %s is not trusted", r.Sensor)
		}
		if end := math.Min(z.Now, *z.Challenger.Off-z.Challenger.MAE); end < r.MinC {
			return shiftKW, fmt.Sprintf("%s could fall to %.1f °C", r.Sensor, end)
		}
	}
	return shiftKW, ""
}

// pauseLocked plans the pauses and keeps the one running as it was begun: a
// window that moved with each new plan would never end.
func (s *Service) pauseLocked(p *config.HeatPause, zones []heattwin.Zone, price []float64, start time.Time) *PausePlan {
	out := &PausePlan{Windows: []PauseWindow{}}
	shift, why := pauseFacts(p, zones)
	out.ShiftKW = shift
	var kept []PauseWindow
	for _, w := range s.pauses {
		if start.Sub(w.End) > 48*time.Hour {
			continue
		}
		if why != "" && w.End.After(start) {
			w.End = start // what it stood on no longer holds
		}
		if w.End.After(w.Start) {
			kept = append(kept, w)
		}
	}
	s.pauses = kept
	if why != "" {
		out.Reason = why
		return out
	}
	var outdoor []float64
	ok := false
	if s.in.Outdoor != nil && len(price) > 0 {
		outdoor, ok = s.in.Outdoor(start, len(price))
	}
	if !ok || len(outdoor) < len(price) {
		out.Reason = "no outdoor forecast or prices for the horizon"
		return out
	}
	done := make([]heatplan.Span, 0, len(kept))
	for _, w := range kept {
		done = append(done, heatplan.Span{From: int(math.Floor(float64(w.Start.Sub(start)) / float64(slot))), To: int(math.Ceil(float64(w.End.Sub(start)) / float64(slot)))})
		if w.End.After(start) {
			out.Active = true
			out.Windows = append(out.Windows, w)
		}
	}
	for _, q := range p.PauseRules.Plan(SlotH, shift, price, outdoor, done) {
		w := PauseWindow{Start: start.Add(time.Duration(q.From) * slot), End: start.Add(time.Duration(q.To) * slot), Saving: q.Saving}
		if q.From == 0 {
			out.Active = true
			s.pauses = append(s.pauses, w)
		}
		out.Windows = append(out.Windows, w)
	}
	if !out.Active {
		out.Reason = "no pause saves enough now"
	}
	return out
}
