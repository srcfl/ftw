package api

import (
	"maps"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func energyTodayFields(d state.DayEnergy) map[string]any {
	if d.Intervals == 0 {
		return nil
	}
	out := map[string]any{"history_quality": d.Missing.Quality()}
	measured := make(map[string]any)
	for key, field := range map[string]struct {
		flag state.HistoryMissing
		wh   float64
	}{
		"import_wh":         {state.MissingGrid, d.ImportWh},
		"export_wh":         {state.MissingGrid, d.ExportWh},
		"pv_wh":             {state.MissingPV, d.PVWh},
		"bat_charged_wh":    {state.MissingBattery, d.BatChargedWh},
		"bat_discharged_wh": {state.MissingBattery, d.BatDischargedWh},
		"load_wh":           {state.MissingLoad, d.LoadWh},
	} {
		// Existing clients still receive null for an incomplete total.
		out[key] = d.Missing.Value(field.flag, field.wh)
		measured[key] = d.MeasuredValue(field.flag, field.wh)
	}
	if d.Missing&state.EstimatedLoad != 0 {
		// The load total includes inferred intervals. It cannot also appear
		// in the measured-only fallback used by clients after a data gap.
		measured["load_wh"] = nil
	}
	out["measured"] = measured
	return out
}

// knownToday keeps the last of today's totals that history.db gave. While
// the card fails a read they stand in, marked with as_of_ms: the energy
// counted up to then, not now.
type knownToday struct {
	mu     sync.Mutex
	day    string
	atMs   int64
	fields map[string]any
}

// totals is today's energy from a read at now: fields when it worked, else
// the last ones of the same day with as_of_ms, else nil.
func (k *knownToday) totals(now time.Time, fields map[string]any, readErr error) map[string]any {
	k.mu.Lock()
	defer k.mu.Unlock()
	day := now.Format(time.DateOnly)
	if readErr == nil {
		if fields != nil {
			k.day, k.atMs, k.fields = day, now.UnixMilli(), fields
		}
		return fields
	}
	if k.fields == nil || k.day != day {
		return nil
	}
	out := maps.Clone(k.fields)
	out["as_of_ms"] = k.atMs
	return out
}
