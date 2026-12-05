package api

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"time"

	"github.com/srcfl/ftw/go/internal/localzone"
	"github.com/srcfl/ftw/go/internal/mpc"
)

// peaksMonth is one calendar month's answer, kept once the month is over.
type peaksMonth struct {
	days []mpc.DayPeak
}

// GET /api/energy/peaks?month=YYYY-MM
//
// Each local day of the box's calendar month that has begun, with its
// highest counted clock hour of grid import in kW. With a demand tariff the
// tariff's hours count, at its weights, and the answer carries the month's
// top hours on different days and their mean, the tariff's basis. Without
// one every hour counts at full weight and there is no basis. month
// defaults to this month.
//
//	{
//	  "month": "2026-11", "tz": "Europe/Stockholm",
//	  "hours": "all" | "weekday_06_20" | "all_night_weighted",
//	  "night_weight": 0.5,
//	  "days": [{"day": "2026-11-03", "counted": true,
//	            "peak_kw": 8.1, "start_ms": ..., "end_ms": ..., "weight": 1}],
//	  "tariff": {"top_n": 3, "price_per_kw": ..., "vat_percent": 25},
//	  "top": [{"day": ..., "peak_kw": ..., "start_ms": ..., "end_ms": ..., "weight": ...}],
//	  "basis_kw": 7.6,
//	  "complete": false
//	}
//
// A day with no counted hour, or none the history covers, has no peak_kw.
// An hour counts once it is over and the history covers half of it.
func (s *Server) handleEnergyPeaks(w http.ResponseWriter, r *http.Request) {
	loc, err := time.LoadLocation(localzone.Name())
	if err != nil {
		http.Error(w, "configured timezone is unavailable", http.StatusInternalServerError)
		return
	}
	now := time.Now().In(loc)
	month := r.URL.Query().Get("month")
	if month == "" {
		month = now.Format("2006-01")
	}
	start, end, err := calendarMonthBounds(month, now)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var rule mpc.PeakHours
	topN := 0
	var pricePerKW, vatPercent float64
	if s.deps.CfgMu != nil && s.deps.Cfg != nil {
		s.deps.CfgMu.RLock()
		if p := s.deps.Cfg.Price; p != nil && p.DemandPricePerKW > 0 {
			rule = mpc.PeakHours{Tariff: true, NightWeight: p.DemandNightWeight}
			topN = mpc.DemandTopN(p.DemandTopN)
			pricePerKW, vatPercent = p.DemandPricePerKW, p.VATPercent
		}
		s.deps.CfgMu.RUnlock()
	}

	// A month over, with its last hour's history in, never changes.
	complete := !now.Before(end.Add(peaksSettle))
	key := fmt.Sprintf("%s:%s:%g", month, rule.Name(), rule.NightWeight)
	var days []mpc.DayPeak
	s.peaksCacheMu.Lock()
	cached, ok := s.peaksCache[key]
	s.peaksCacheMu.Unlock()
	if ok {
		days = cached.days
	} else {
		if s.deps.State != nil {
			ctx := r.Context()
			// A day over by peaksSettle never changes: the month runs from
			// the first day not kept, so a month under way reads today alone.
			kept, from := s.keptDayPeaks(loc, start, end, now, key)
			days, err = mpc.DayPeaks(loc, from, end, now, rule, func(intervals [][2]int64) ([]float64, []int64, error) {
				return s.deps.State.ImportWhIntervals(ctx, intervals)
			})
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("handleEnergyPeaks: import history failed", "err", err, "month", month)
				}
				http.Error(w, "history load failed", http.StatusInternalServerError)
				return
			}
			s.keepDayPeaks(loc, now, key, days)
			days = append(kept, days...)
		}
		if complete && s.deps.State != nil {
			s.peaksCacheMu.Lock()
			if s.peaksCache == nil {
				s.peaksCache = make(map[string]peaksMonth)
			}
			s.peaksCache[key] = peaksMonth{days: days}
			s.peaksCacheMu.Unlock()
		}
	}

	rows := make([]map[string]any, 0, len(days))
	for _, d := range days {
		rows = append(rows, peakRow(d))
	}
	out := map[string]any{
		"month":    month,
		"tz":       loc.String(),
		"hours":    rule.Name(),
		"days":     rows,
		"complete": complete,
	}
	if rule.NightWeight > 0 {
		out["night_weight"] = rule.NightWeight
	}
	if rule.Tariff {
		out["tariff"] = map[string]any{"top_n": topN, "price_per_kw": pricePerKW, "vat_percent": vatPercent}
		top := mpc.TopPeaks(days, topN)
		tops := make([]map[string]any, 0, len(top))
		var sum float64
		for _, d := range top {
			tops = append(tops, peakRow(d))
			sum += d.KW
		}
		out["top"] = tops
		if len(top) > 0 {
			out["basis_kw"] = roundKW(sum / float64(len(top)))
		}
	}
	writeJSON(w, 200, out)
}

// peaksSettle lets the last hour's history land before a month is kept.
const peaksSettle = 15 * time.Minute

// keptDayPeaks is the month's days already kept, from its first, and where
// the first day not kept begins.
func (s *Server) keptDayPeaks(loc *time.Location, start, end, now time.Time, key string) ([]mpc.DayPeak, time.Time) {
	s.peaksCacheMu.Lock()
	defer s.peaksCacheMu.Unlock()
	var kept []mpc.DayPeak
	from := start
	for from.Before(end) {
		p, ok := s.peaksDays[dayPeakKey(from.Format("2006-01-02"), key)]
		if !ok || now.Before(from.In(loc).AddDate(0, 0, 1).Add(peaksSettle)) {
			break
		}
		kept = append(kept, p)
		from = from.In(loc).AddDate(0, 0, 1)
	}
	return kept, from
}

// keepDayPeaks keeps each day over by peaksSettle.
func (s *Server) keepDayPeaks(loc *time.Location, now time.Time, key string, days []mpc.DayPeak) {
	s.peaksCacheMu.Lock()
	defer s.peaksCacheMu.Unlock()
	for _, p := range days {
		day, err := time.ParseInLocation("2006-01-02", p.Day, loc)
		if err != nil || now.Before(day.AddDate(0, 0, 1).Add(peaksSettle)) {
			continue
		}
		if s.peaksDays == nil {
			s.peaksDays = make(map[string]mpc.DayPeak)
		}
		s.peaksDays[dayPeakKey(p.Day, key)] = p
	}
}

// dayPeakKey names a day under the month's key, which carries the rule.
func dayPeakKey(day, monthKey string) string { return day + "|" + monthKey }

func peakRow(d mpc.DayPeak) map[string]any {
	row := map[string]any{"day": d.Day, "counted": d.Counted}
	if d.Known {
		row["peak_kw"] = roundKW(d.KW)
		row["start_ms"] = d.StartMs
		row["end_ms"] = d.EndMs
		row["weight"] = d.Weight
	}
	return row
}

// roundKW keeps watts: the meter measures no finer.
func roundKW(kw float64) float64 { return math.Round(kw*1000) / 1000 }
