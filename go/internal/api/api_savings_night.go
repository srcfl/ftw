package api

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/srcfl/ftw/go/internal/localzone"
	"github.com/srcfl/ftw/go/internal/savings"
	"github.com/srcfl/ftw/go/internal/state"
)

// The night runs from 22:00 to 07:00 on the household clock.
const (
	nightStartHour = 22
	nightEndHour   = 7
	nightMinutes   = (24 - nightStartHour + nightEndHour) * 60
	// nightPoints asks for five-minute rows over the nine hours.
	nightPoints = 108
	// A run shorter than nightMinRun is noise, not something the night did.
	nightMinRun = 10 * time.Minute
	// Two runs of one kind with a measured pause of a quarter or less
	// between them are one run: the battery rests between planned
	// quarters, and the reader sees one charge.
	nightMergeGap = 15 * time.Minute
	// The least power that counts as running, per kind of energy.
	nightBatteryW = 200.0
	nightSolarW   = 100.0
	nightCarW     = 1000.0
	// Headline thresholds in Wh.
	nightCarWh     = 1000.0
	nightSolarWh   = 500.0
	nightBatteryWh = 100.0
	nightSoldWh    = 500.0
	// nightMinCoverage is the share of the window that must be measured
	// and priced before the night is told.
	nightMinCoverage = 0.5
	nightRunsMissed  = state.MissingGrid | state.MissingPV | state.MissingBattery | state.MissingLoad | state.MissingEV | state.MissingV2X
)

// nightWindow is the night Home's card tells of: from 22:00 to 07:00 the
// night under way, which ends now; from 07:00 to 22:00 the night that
// ended at 07:00 today.
func nightWindow(now time.Time) (start, end time.Time, open bool) {
	y, m, d := now.Date()
	loc := now.Location()
	tonight := time.Date(y, m, d, nightStartHour, 0, 0, 0, loc)
	if !now.Before(tonight) {
		return tonight, now, true
	}
	start = time.Date(y, m, d-1, nightStartHour, 0, 0, 0, loc)
	morning := time.Date(y, m, d, nightEndHour, 0, 0, 0, loc)
	if now.Before(morning) {
		return start, now, true
	}
	return start, morning, false
}

// nightMinute is the wall-clock minute after 22:00, from 0 to 540, so a
// night that changes clocks still reads 22 to 07.
func nightMinute(ms int64, loc *time.Location) int {
	t := time.UnixMilli(ms).In(loc)
	m := (t.Hour()*60 + t.Minute() - nightStartHour*60 + 24*60) % (24 * 60)
	return min(m, nightMinutes)
}

// nightTotals is the night's money and energy, counted as
// /api/savings/daily counts a day.
type nightTotals struct {
	ImportWh, ExportWh, LoadWh, EVWh float64
	ActualCostOre, SavedOre          float64
	AvgImportOreKwh, AvgExportOreKwh float64
	CoveredMs, PricedMs              int64
}

// handleSavingsNight returns last night, 22:00 to 07:00 on the household
// clock, or the night under way before 07:00.
//
// GET /api/savings/night
//
// Response:
//
//	{
//	  "available": true, "open": false,
//	  "from_ms": ..., "to_ms": ..., "tz": "Europe/Stockholm", "currency": "SEK",
//	  "kind": "koper" | "laddning" | "sol" | "saljer",
//	  "import_wh": ..., "export_wh": ..., "load_wh": ..., "ev_wh": ..., "pv_wh": ...,
//	  "battery_charge_wh": ..., "battery_discharge_wh": ...,
//	  "actual_cost_ore": ..., "saved_ore": ...,
//	  "avg_import_ore_kwh": ..., "avg_export_ore_kwh": ...,
//	  "expected_ms": ..., "history_covered_ms": ..., "priced_covered_ms": ...,
//	  "history_coverage_pct": ..., "priced_coverage_pct": ...,
//	  "lanes": [{"kind": "car", "runs": [{"from": 30, "to": 225, "kind": "car", "strength": 1}]}],
//	  "events": [{"minute": 30, "kind": "car", "action": "start", "power_w": 7400}],
//	  "value_scope": "site_total", "baseline": "..."
//	}
//
// Money and the saving follow /api/savings/daily over the night's window.
// Minutes count from 22:00. A run is a stretch of at least ten minutes in
// which the car charges ("car"), the battery charges ("battery") or
// discharges ("gives"), or the sun produces ("solar"). A measured pause of
// a quarter or less does not end a run. A run's start
// carries its mean power; its stop carries its energy, and comes only when
// the run was seen to end inside the night. "available" is false until
// half the window is measured and priced.
func (s *Server) handleSavingsNight(w http.ResponseWriter, r *http.Request) {
	tz := localzone.Name()
	if s.deps.State == nil {
		writeJSON(w, 200, map[string]any{"available": false, "tz": tz})
		return
	}
	zone, ep, currency := s.savingsPricing()
	loc, err := time.LoadLocation(tz)
	if err != nil {
		http.Error(w, "configured timezone is unavailable", http.StatusInternalServerError)
		return
	}
	start, end, open := nightWindow(time.Now().In(loc))
	from, to := start.UnixMilli(), end.UnixMilli()
	out := map[string]any{"available": false, "open": open, "from_ms": from, "to_ms": to, "tz": tz, "currency": currency}
	if zone == "" || to <= from {
		writeJSON(w, 200, out)
		return
	}

	t, err := s.nightTotals(r.Context(), from, to, zone, ep)
	if err != nil {
		slog.Error("handleSavingsNight: totals", "err", err)
		http.Error(w, "night load failed", http.StatusInternalServerError)
		return
	}
	if t.PricedMs <= 0 || boundedCoveragePct(t.PricedMs, to-from) < nightMinCoverage {
		writeJSON(w, 200, out)
		return
	}
	energy, err := s.deps.State.DailyEnergy(from, to)
	if err != nil {
		slog.Error("handleSavingsNight: energy", "err", err)
		http.Error(w, "night load failed", http.StatusInternalServerError)
		return
	}
	points, err := s.deps.State.LoadHistoryContext(r.Context(), from, to, nightPoints)
	if err != nil {
		slog.Error("handleSavingsNight: history", "err", err)
		http.Error(w, "night load failed", http.StatusInternalServerError)
		return
	}
	lanes, events := nightTimeline(points, from, to, loc)

	out["available"] = true
	out["kind"] = nightKind(t, energy.PVWh, energy.BatChargedWh)
	out["import_wh"] = t.ImportWh
	out["export_wh"] = t.ExportWh
	out["load_wh"] = t.LoadWh
	out["ev_wh"] = t.EVWh
	out["pv_wh"] = energy.PVWh
	out["battery_charge_wh"] = energy.BatChargedWh
	out["battery_discharge_wh"] = energy.BatDischargedWh
	out["actual_cost_ore"] = t.ActualCostOre
	out["saved_ore"] = t.SavedOre
	out["avg_import_ore_kwh"] = t.AvgImportOreKwh
	out["avg_export_ore_kwh"] = t.AvgExportOreKwh
	out["expected_ms"] = to - from
	out["history_covered_ms"] = t.CoveredMs
	out["priced_covered_ms"] = t.PricedMs
	out["history_coverage_pct"] = boundedCoveragePct(t.CoveredMs, to-from)
	out["priced_coverage_pct"] = boundedCoveragePct(t.PricedMs, to-from)
	out["lanes"] = lanes
	out["events"] = events
	out["value_scope"] = savingsValueScope
	out["baseline"] = savingsBaseline
	writeJSON(w, 200, out)
}

// nightTotals reads the energy ledger where it has the night and the older
// cost breakdown where it does not, as /api/savings/daily does.
func (s *Server) nightTotals(ctx context.Context, from, to int64, zone string, ep state.ExportPricing) (nightTotals, error) {
	buckets, err := s.deps.State.LedgerFlowBuckets(ctx, from, to)
	if err != nil {
		return nightTotals{}, err
	}
	if len(buckets) > 0 {
		raw, err := s.deps.State.CostSlots(ctx, zone, from, to)
		if err != nil {
			return nightTotals{}, err
		}
		slots := priceSlotsOf(raw)
		bat, socDrivers := ledgerBattery(s.deps.Cfg)
		if bat.CapacityWh > 0 {
			pts := s.batterySOCSamples(ctx, socDrivers, from, to)
			if wh, ok := socWhAt(pts, from, bat.CapacityWh); ok && wh > bat.StartWh {
				bat.StartWh = wh
			}
		}
		d := savings.EvaluateLedger(flowBucketsOf(buckets), slots, []savings.DayWindow{{StartMs: from, EndMs: to}}, bat, ep)[0]
		avgImport, avgExport, _ := slotMeans(slots, from, to)
		return nightTotals{
			ImportWh: d.ImportWh, ExportWh: d.ExportWh, LoadWh: d.LoadWh, EVWh: d.EVWh,
			ActualCostOre: d.ImportCostOre - d.ExportRevenueOre, SavedOre: d.NoPVSavedOre(),
			AvgImportOreKwh: avgImport, AvgExportOreKwh: avgExport,
			CoveredMs: d.CoveredMs, PricedMs: d.PricedMs,
		}, nil
	}
	b, err := s.deps.State.DailyCostBreakdownContext(ctx, from, to, zone, ep)
	if err != nil {
		return nightTotals{}, err
	}
	return nightTotals{
		ImportWh: b.ImportWh, ExportWh: b.ExportWh, LoadWh: b.LoadWh, EVWh: b.EVWh,
		ActualCostOre: b.ActualCostOre(), SavedOre: b.SavedOre(),
		AvgImportOreKwh: b.AvgImportOreKwh, AvgExportOreKwh: b.AvgExportOreKwh,
		CoveredMs: b.HistoryCoveredMs, PricedMs: b.PricedCoveredMs,
	}, nil
}

// nightKind names what the night did most: sold ("saljer") when it earned
// money, charged the car ("laddning") when the battery did not charge,
// made solar ("sol"), or else bought cheap power ("koper").
func nightKind(t nightTotals, pvWh, batChargeWh float64) string {
	switch {
	case t.ActualCostOre < 0 && t.ExportWh >= nightSoldWh:
		return "saljer"
	case t.EVWh >= nightCarWh && batChargeWh < nightBatteryWh:
		return "laddning"
	case pvWh >= nightSolarWh:
		return "sol"
	default:
		return "koper"
	}
}

// nightRunKinds are the kinds of run, in lane order. The battery's lane
// holds its charging and its discharging.
var nightRunKinds = []struct{ kind, lane string }{
	{"car", "car"}, {"battery", "battery"}, {"gives", "battery"}, {"solar", "solar"},
}

// nightPower is a point's power for one kind of run, positive while it
// runs, and whether the point measured it.
func nightPower(p state.HistoryPoint, kind string) (float64, bool) {
	switch kind {
	case "car":
		// The car is what the grid brings that Home, the battery and the
		// sun do not account for (site convention, docs/site-convention.md).
		if p.Missing&nightRunsMissed != 0 {
			return 0, false
		}
		return p.GridW - p.BatW - p.PVW - p.LoadW, true
	case "battery":
		return p.BatW, p.Missing&state.MissingBattery == 0
	case "gives":
		return -p.BatW, p.Missing&state.MissingBattery == 0
	case "solar":
		return -p.PVW, p.Missing&state.MissingPV == 0
	}
	return 0, false
}

func nightThreshold(kind string) float64 {
	switch kind {
	case "car":
		return nightCarW
	case "solar":
		return nightSolarW
	}
	return nightBatteryW
}

// nightTimeline turns the night's rows into lanes of runs and the events
// where runs start and stop. A row stands for the time since the row
// before it, at most two rows' width; a longer hole ends a run without a
// stop.
func nightTimeline(points []state.HistoryPoint, from, to int64, loc *time.Location) ([]map[string]any, []map[string]any) {
	width := (to - from + nightPoints - 1) / nightPoints
	type run struct {
		kind              string
		startMs, endMs    int64
		onMs              int64
		energyWh, powerMs float64
		stopped           bool
	}
	var runs []run
	for _, k := range nightRunKinds {
		var pieces []run
		var cur *run
		var prevTs int64 = from
		closeRun := func(stopped bool) {
			if cur != nil {
				cur.stopped = stopped
				pieces = append(pieces, *cur)
			}
			cur = nil
		}
		for _, p := range points {
			if p.TsMs <= from || p.TsMs > to {
				continue
			}
			span := p.TsMs - prevTs
			if span > 2*width {
				// A hole: what ran before it is not known to have stopped.
				closeRun(false)
				span = width
			}
			prevTs = p.TsMs
			power, measured := nightPower(p, k.kind)
			if !measured {
				closeRun(false)
				continue
			}
			if power < nightThreshold(k.kind) {
				closeRun(true)
				continue
			}
			if cur == nil {
				start := p.TsMs - span
				if n := len(pieces); n > 0 && pieces[n-1].stopped &&
					time.Duration(start-pieces[n-1].endMs)*time.Millisecond <= nightMergeGap {
					// A short, measured pause: the same run goes on.
					last := pieces[n-1]
					pieces = pieces[:n-1]
					cur = &last
				} else {
					cur = &run{kind: k.kind, startMs: start}
				}
			}
			cur.endMs = p.TsMs
			cur.onMs += span
			cur.energyWh += power * float64(span) / 3_600_000
			cur.powerMs += power * float64(span)
		}
		closeRun(false)
		for _, pc := range pieces {
			if time.Duration(pc.endMs-pc.startMs)*time.Millisecond >= nightMinRun {
				runs = append(runs, pc)
			}
		}
	}

	lanes := make([]map[string]any, 0, 3)
	byLane := map[string][]map[string]any{}
	events := make([]map[string]any, 0, 2*len(runs))
	type event struct {
		minute int
		stop   bool
		body   map[string]any
	}
	var evs []event
	for _, rn := range runs {
		lane := ""
		for _, k := range nightRunKinds {
			if k.kind == rn.kind {
				lane = k.lane
			}
		}
		fromMin, toMin := nightMinute(rn.startMs, loc), nightMinute(rn.endMs, loc)
		byLane[lane] = append(byLane[lane], map[string]any{"from": fromMin, "to": toMin, "kind": rn.kind, "strength": 1})
		mean := rn.powerMs / float64(rn.onMs)
		evs = append(evs, event{fromMin, false, map[string]any{"minute": fromMin, "kind": rn.kind, "action": "start", "power_w": math.Round(mean)}})
		if rn.stopped {
			evs = append(evs, event{toMin, true, map[string]any{"minute": toMin, "kind": rn.kind, "action": "stop", "energy_wh": math.Round(rn.energyWh)}})
		}
	}
	for _, name := range []string{"car", "battery", "solar"} {
		rs := byLane[name]
		if len(rs) == 0 {
			continue
		}
		sort.SliceStable(rs, func(i, j int) bool { return rs[i]["from"].(int) < rs[j]["from"].(int) })
		lanes = append(lanes, map[string]any{"kind": name, "runs": rs})
	}
	// In time order; at the same minute a stop comes before a start.
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].minute != evs[j].minute {
			return evs[i].minute < evs[j].minute
		}
		return evs[i].stop && !evs[j].stop
	})
	for _, e := range evs {
		events = append(events, e.body)
	}
	return lanes, events
}
