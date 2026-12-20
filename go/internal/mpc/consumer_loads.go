package mpc

import "github.com/srcfl/ftw/go/internal/consumers"

// applyConsumerLoads puts the consumers' expected draws into the slots' house
// load and returns what it added, by slot start. With a live meter the
// in-flight slot is left alone: its load is measured and already holds a
// consumer that runs.
func applyConsumerLoads(slots []Slot, reports []consumers.Report, liveLoadOK bool) map[int64]float64 {
	if len(reports) == 0 {
		return nil
	}
	added := map[int64]float64{}
	for i := range slots {
		if i == 0 && liveLoadOK {
			continue
		}
		end := slots[i].StartMs + int64(slots[i].LenMin)*60_000
		got := consumers.Apply(slots[i].LoadW, slots[i].StartMs, end, reports)
		if got.ExtraW > 0 {
			slots[i].LoadW = got.LoadW
			added[slots[i].StartMs] = got.ExtraW
		}
	}
	return added
}

// withoutConsumerLoads returns a copy of the slots with the consumers' added
// load taken back out, the model's own forecast.
func withoutConsumerLoads(slots []Slot, added map[int64]float64) []Slot {
	if len(added) == 0 {
		return slots
	}
	out := append([]Slot(nil), slots...)
	for i := range out {
		if w, ok := added[out[i].StartMs]; ok {
			out[i].LoadW = max(0, out[i].LoadW-w)
		}
	}
	return out
}
