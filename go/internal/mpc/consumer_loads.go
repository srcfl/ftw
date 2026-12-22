package mpc

import "github.com/srcfl/ftw/go/internal/consumers"

// slotSpans are the slots' intervals, as the consumers forecast them.
func slotSpans(slots []Slot) []consumers.Span {
	out := make([]consumers.Span, len(slots))
	for i, s := range slots {
		out[i] = consumers.Span{StartMs: s.StartMs, EndMs: s.StartMs + int64(s.LenMin)*60_000}
	}
	return out
}

// applyConsumerForecast puts the known parts of the load into the point
// forecast and the cautious one (package consumers). Each slot's load becomes
// the rest of the house plus the parts, so a sauna that runs adds its run and
// an idle part changes nothing. The household's expected phase imbalance takes
// the import a balanced three-phase battery or charger cannot use, as the live
// phase rule does for the in-flight slot; a slot keeps at least its own net
// load, so doing nothing stays feasible. Both forecasts get the same import
// limit, the cautious one's: Core refuses a cautious plan whose site limits
// differ from the point plan's. With a live meter the in-flight slot keeps its
// measured load, which already holds what runs, and its phases stay with the
// live rule.
//
// It returns how far each point load moved and what the parts draw in it, by
// slot start.
func applyConsumerForecast(point, cautious []Slot, forecast map[int64]consumers.SlotForecast, liveLoadOK bool, fuseMaxW float64) (moved, parts map[int64]float64) {
	if len(forecast) == 0 {
		return nil, nil
	}
	moved, parts = map[int64]float64{}, map[int64]float64{}
	for i := range point {
		start := point[i].StartMs
		f, ok := forecast[start]
		if !ok {
			continue
		}
		if f.PartsW > 0 {
			parts[start] = f.PartsW
		}
		if i == 0 && liveLoadOK {
			continue
		}
		house := point[i].LoadW
		var imbalance, net float64
		for _, slots := range [][]Slot{point, cautious} {
			slot := &slots[i]
			imbalance = max(imbalance, f.ImbalanceW(slot.LoadW))
			slot.LoadW = f.LoadW(slot.LoadW)
			net = max(net, slot.LoadW+slot.PVW)
		}
		if d := point[i].LoadW - house; d != 0 {
			moved[start] = d
		}
		// Under a watt is rounding in a balanced split, not an imbalance.
		limit := max(fuseMaxW-imbalance, net)
		if imbalance < 1 || fuseMaxW <= 0 || limit <= 0 {
			continue
		}
		for _, slots := range [][]Slot{point, cautious} {
			if l := &slots[i].Limits; l.MaxImportW <= 0 || limit < l.MaxImportW {
				l.MaxImportW = limit
			}
		}
	}
	return moved, parts
}

// consumerForecastByStart keys a forecast by its slots' starts.
func consumerForecastByStart(slots []Slot, f []consumers.SlotForecast) map[int64]consumers.SlotForecast {
	if len(f) != len(slots) {
		return nil
	}
	out := make(map[int64]consumers.SlotForecast, len(slots))
	for i, s := range slots {
		out[s.StartMs] = f[i]
	}
	return out
}

// withoutConsumerLoads returns a copy of the slots with what the parts
// moved taken back out: the house model's own forecast.
func withoutConsumerLoads(slots []Slot, moved map[int64]float64) []Slot {
	if len(moved) == 0 {
		return slots
	}
	out := append([]Slot(nil), slots...)
	for i := range out {
		if w, ok := moved[out[i].StartMs]; ok {
			out[i].LoadW = max(0, out[i].LoadW-w)
		}
	}
	return out
}
