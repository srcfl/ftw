package consumers

import (
	"math"
	"time"
)

// Span is one planning slot, [StartMs, EndMs).
type Span struct{ StartMs, EndMs int64 }

// SlotForecast is what the known parts do in one slot.
type SlotForecast struct {
	// PartsW is what the parts are expected to draw.
	PartsW float64
	// HabitW is what the house forecast already holds for the parts: their
	// usual draw at this time. Zero when nothing is known of it.
	HabitW float64
	// PhaseW is the parts' draw on each phase, for parts whose phases are
	// known; UnknownPhaseW is the rest of their draw.
	PhaseW        [3]float64
	UnknownPhaseW float64
	// RestShare is how the rest of the household splits across the phases;
	// zero is unknown, taken as balanced.
	RestShare [3]float64
	// ByName is each part's expected draw.
	ByName map[string]float64
	// Source is "energyplan" or "core".
	Source string
	// SitePhases is how many phases the site's grid connection has.
	SitePhases int
}

// LoadW is the slot's household load from the house forecast houseW: the
// rest of the house, never below zero, plus the parts.
func (f SlotForecast) LoadW(houseW float64) float64 {
	return max(houseW-f.HabitW, 0) + f.PartsW
}

// PhaseLoadW is the household's draw on each phase.
func (f SlotForecast) PhaseLoadW(houseW float64) [3]float64 {
	rest := max(houseW-f.HabitW, 0)
	share := f.RestShare
	if share[0]+share[1]+share[2] <= 0 {
		share = [3]float64{1. / 3, 1. / 3, 1. / 3}
	}
	var out [3]float64
	for p := range 3 {
		out[p] = rest*share[p] + f.PhaseW[p] + f.UnknownPhaseW/3
	}
	return out
}

// ImbalanceW is the import a balanced three-phase load cannot use because
// the household loads the phases unevenly: three times the worst phase's
// excess over the mean, as the live phase rule counts it. A site on fewer
// than three phases has none.
func (f SlotForecast) ImbalanceW(houseW float64) float64 {
	if f.SitePhases != 3 {
		return 0
	}
	v := f.PhaseLoadW(houseW)
	mean := (v[0] + v[1] + v[2]) / 3
	return 3 * (max(v[0], v[1], v[2]) - mean)
}

// AddPart counts a part that draws w, of which the house forecast already
// holds habitW, on the phases it is declared on.
func (f *SlotForecast) AddPart(name string, w, habitW float64, phases []int) {
	f.PartsW += w
	f.HabitW += habitW
	if len(phases) == 0 {
		f.UnknownPhaseW += w
	}
	for _, p := range phases {
		f.PhaseW[p-1] += w / float64(len(phases))
	}
	if f.ByName == nil {
		f.ByName = map[string]float64{}
	}
	f.ByName[name] += w
}

// PlanForecast is Forecast, kept as what each part is expected to draw in
// its status: the plan counts it when the worker's forecast of the parts
// is not to be had.
func (h *Hub) PlanForecast(now time.Time, spans []Span) []SlotForecast {
	out := h.Forecast(now, spans)
	h.SetNext(NextByName(spans, out, now))
	return out
}

// NextByName is what each part is expected to draw over spans, from now,
// for its status.
func NextByName(spans []Span, f []SlotForecast, now time.Time) map[string][]Window {
	out := map[string][]Window{}
	for i, s := range spans {
		if i >= len(f) {
			break
		}
		start := max(s.StartMs, now.UnixMilli())
		if start >= s.EndMs {
			continue
		}
		for name, w := range f[i].ByName {
			out[name] = append(out[name], Window{StartMs: start, EndMs: s.EndMs, W: math.Round(w)})
		}
	}
	return out
}

// Forecast is Core's own forecast of the parts, for when the forecast
// worker has none: each part's own prediction inside its windows, on top of
// the house forecast, and nothing else. It does not learn.
func (h *Hub) Forecast(now time.Time, spans []Span) []SlotForecast {
	out := make([]SlotForecast, len(spans))
	phases := h.SitePhases()
	for i := range out {
		out[i].Source, out[i].SitePhases = "core", phases
	}
	if h == nil || len(spans) == 0 {
		return out
	}
	nowMs := now.UnixMilli()
	_, _, own := h.Now(now)
	for _, o := range own {
		for i, s := range spans {
			start := max(s.StartMs, nowMs)
			if start >= s.EndMs {
				continue
			}
			if w := meanOver(o.Windows, start, s.EndMs); w > 0 {
				out[i].AddPart(o.Name, w, 0, o.Phases)
			}
		}
	}
	return out
}

// meanOver is the windows' mean draw over [a, b), counting time they do not
// cover as nothing.
func meanOver(windows []Window, a, b int64) float64 {
	var wms float64
	for _, w := range windows {
		lo, hi := max(a, w.StartMs), min(b, w.EndMs)
		if hi > lo {
			wms += w.W * float64(hi-lo)
		}
	}
	return wms / float64(b-a)
}
