package consumers

// SlotLoad is what the known consumers do to one planning slot.
type SlotLoad struct {
	// LoadW is the slot's household load with the consumers in it.
	LoadW float64
	// ExtraW is LoadW less the forecast: what the consumers changed.
	ExtraW float64
	// ByName is each consumer's mean draw over the slot.
	ByName map[string]float64
}

// meanW is a window list's mean draw over [startMs, endMs).
func meanW(windows []Window, startMs, endMs int64) float64 {
	if endMs <= startMs {
		return 0
	}
	var wh float64
	for _, w := range windows {
		lo, hi := max(w.StartMs, startMs), min(w.EndMs, endMs)
		if hi > lo {
			wh += w.W * float64(hi-lo)
		}
	}
	return wh / float64(endMs-startMs)
}

// Apply puts the reports' expected draws into one slot whose forecast load is
// forecastW. One consumer counts once: its sources do not add, the larger
// mean wins. A kind the forecast already holds on average (a heat pump)
// raises the forecast to at least its draw, so its average is not counted
// twice. A kind the forecast does not expect (a sauna) adds its draw on top.
func Apply(forecastW float64, startMs, endMs int64, reports []Report) SlotLoad {
	out := SlotLoad{LoadW: forecastW}
	if len(reports) == 0 || endMs <= startMs {
		return out
	}
	type entry struct {
		w        float64
		included bool
	}
	per := map[string]entry{}
	for _, r := range reports {
		w := meanW(r.Windows, startMs, endMs)
		if w <= 0 {
			continue
		}
		e := per[r.Name]
		if w > e.w {
			e.w = w
		}
		e.included = e.included || r.Kind.InForecast()
		per[r.Name] = e
	}
	if len(per) == 0 {
		return out
	}
	var added, floor float64
	out.ByName = make(map[string]float64, len(per))
	for name, e := range per {
		out.ByName[name] = e.w
		if e.included {
			floor += e.w
		} else {
			added += e.w
		}
	}
	base := forecastW
	if floor > base {
		base = floor
	}
	out.LoadW = base + added
	out.ExtraW = out.LoadW - forecastW
	return out
}
