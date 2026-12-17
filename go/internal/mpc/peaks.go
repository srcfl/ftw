package mpc

import (
	"cmp"
	"slices"
	"time"
)

// PeakHours says which local clock hours count toward a month's peak power
// and at what weight. With no demand tariff every hour counts at full
// weight, so History can show each day's highest hour as a plain fact.
type PeakHours struct {
	// Tariff is set when the box has a demand tariff.
	Tariff bool
	// NightWeight > 0 is the Ellevio rule: every hour, 22:00–06:00 at
	// this weight. Zero, with a tariff, counts weekday 06–20 only.
	NightWeight float64
}

// Name is the rule's name on the wire.
func (r PeakHours) Name() string {
	switch {
	case !r.Tariff:
		return "all"
	case r.NightWeight > 0:
		return "all_night_weighted"
	default:
		return "weekday_06_20"
	}
}

func (r PeakHours) clockHours(loc *time.Location, from, to time.Time) []clockHour {
	switch {
	case !r.Tariff:
		// Every hour at full weight: weight 0 means unweighted here too.
		return ellevioClockHours(loc, from, to, 1)
	case r.NightWeight > 0:
		return ellevioClockHours(loc, from, to, r.NightWeight)
	default:
		return weekdayPeakClockHours(loc, from, to)
	}
}

// hourPeakKW is an hour's import as kW at the hour's weight. The hour is
// no sample when the history covers less than demandCoverageFloor of it.
func hourPeakKW(wh float64, coveredMs, durationMs int64, weight float64) (float64, bool) {
	if durationMs <= 0 || float64(coveredMs) < demandCoverageFloor*float64(durationMs) {
		return 0, false
	}
	kw := wh * 3600 / float64(durationMs)
	if weight > 0 {
		kw *= weight
	}
	return kw, finite(kw)
}

// DayPeak is one local day's highest counted hour.
type DayPeak struct {
	Day string
	// Counted is set when the rule counts at least one hour of the day.
	Counted bool
	// Known is set when at least one counted, completed hour has history.
	Known   bool
	KW      float64
	StartMs int64
	EndMs   int64
	// Weight is the hour's weight: 1, or the night weight.
	Weight float64
}

// DayPeaks lists each local day in [from, to) that has begun by now, with
// its highest counted hour that ended by now. importWh answers each
// hour's import in Wh and the time its history covers.
func DayPeaks(loc *time.Location, from, to, now time.Time, rule PeakHours, importWh func([][2]int64) ([]float64, []int64, error)) ([]DayPeak, error) {
	if loc == nil {
		loc = time.UTC
	}
	from, to, now = from.In(loc), to.In(loc), now.In(loc)
	until := to
	if now.Before(until) {
		until = now
	}
	var out []DayPeak
	index := make(map[string]int)
	for day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc); day.Before(until); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		index[key] = len(out)
		out = append(out, DayPeak{Day: key})
	}
	if len(out) == 0 {
		return nil, nil
	}
	hours := rule.clockHours(loc, from, to)
	var look [][2]int64
	var lookHour []clockHour
	for _, hour := range hours {
		i, ok := index[hour.start.Format("2006-01-02")]
		if !ok {
			continue
		}
		out[i].Counted = true
		if hour.end.After(now) {
			continue
		}
		look = append(look, [2]int64{hour.start.UnixMilli(), hour.end.UnixMilli()})
		lookHour = append(lookHour, hour)
	}
	if len(look) == 0 || importWh == nil {
		return out, nil
	}
	wh, covered, err := importWh(look)
	if err != nil {
		return nil, err
	}
	if len(wh) != len(look) || len(covered) != len(look) {
		return out, nil
	}
	for k, hour := range lookHour {
		kw, ok := hourPeakKW(wh[k], covered[k], look[k][1]-look[k][0], hour.weight)
		if !ok {
			continue
		}
		i := index[hour.start.Format("2006-01-02")]
		if out[i].Known && kw <= out[i].KW {
			continue
		}
		weight := hour.weight
		if weight <= 0 {
			weight = 1
		}
		out[i].Known, out[i].KW, out[i].Weight = true, kw, weight
		out[i].StartMs, out[i].EndMs = look[k][0], look[k][1]
	}
	return out, nil
}

// TopPeaks is the n highest known day peaks, highest first; a tie goes to
// the earlier hour. Each day gives one peak, as the tariff counts them.
func TopPeaks(days []DayPeak, n int) []DayPeak {
	if n <= 0 {
		n = defaultDemandTopN
	}
	var known []DayPeak
	for _, d := range days {
		if d.Known {
			known = append(known, d)
		}
	}
	slices.SortStableFunc(known, func(a, b DayPeak) int {
		if c := cmp.Compare(b.KW, a.KW); c != 0 {
			return c
		}
		return cmp.Compare(a.StartMs, b.StartMs)
	})
	if len(known) > n {
		known = known[:n]
	}
	return known
}

// DemandTopN is the number of hours a tariff averages: n, or the default 3.
func DemandTopN(n int) int {
	if n <= 0 {
		return defaultDemandTopN
	}
	return n
}
