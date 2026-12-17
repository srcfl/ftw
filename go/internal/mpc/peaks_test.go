package mpc

import (
	"errors"
	"testing"
	"time"
)

// fakeImport answers each hour from a table of kWh by hour start; an hour
// not in the table has no history. Coverage is the whole hour unless half
// is named.
func fakeImport(kwh map[int64]float64, half map[int64]bool) func([][2]int64) ([]float64, []int64, error) {
	return func(intervals [][2]int64) ([]float64, []int64, error) {
		wh := make([]float64, len(intervals))
		cov := make([]int64, len(intervals))
		for i, v := range intervals {
			if e, ok := kwh[v[0]]; ok {
				wh[i] = e * 1000
				cov[i] = v[1] - v[0]
				if half[v[0]] {
					cov[i] = (v[1] - v[0]) / 3
				}
			}
		}
		return wh, cov, nil
	}
}

func at(loc *time.Location, day, hour int) int64 {
	return time.Date(2026, 11, day, hour, 0, 0, 0, loc).UnixMilli()
}

func TestDayPeaksWithoutTariffCountsEveryHour(t *testing.T) {
	loc := stockholm(t)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	to := from.AddDate(0, 1, 0)
	now := time.Date(2026, 11, 3, 10, 30, 0, 0, loc)
	kwh := map[int64]float64{
		at(loc, 1, 3):  4.0, // Sunday night counts without a tariff.
		at(loc, 1, 18): 2.5,
		at(loc, 2, 17): 6.1,
		at(loc, 2, 18): 5.9,
		at(loc, 3, 9):  3.0,
		at(loc, 3, 10): 9.9, // In progress at now: not over, so no sample.
	}
	days, err := DayPeaks(loc, from, to, now, PeakHours{}, fakeImport(kwh, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 3 {
		t.Fatalf("days = %d, want the 3 begun", len(days))
	}
	want := []struct {
		day  string
		kw   float64
		hour int
	}{{"2026-11-01", 4.0, 3}, {"2026-11-02", 6.1, 17}, {"2026-11-03", 3.0, 9}}
	for i, w := range want {
		d := days[i]
		if d.Day != w.day || !d.Counted || !d.Known || d.KW != w.kw || d.StartMs != at(loc, i+1, w.hour) || d.Weight != 1 {
			t.Fatalf("day %d = %+v, want %s %.1f kW at %02d", i, d, w.day, w.kw, w.hour)
		}
	}
}

func TestDayPeaksWeekdayTariffSkipsWeekendAndNight(t *testing.T) {
	loc := stockholm(t)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	to := from.AddDate(0, 1, 0)
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, loc)
	kwh := map[int64]float64{
		at(loc, 1, 17): 9.0, // Sunday: not counted.
		at(loc, 2, 5):  8.0, // Monday 05–06: before the window.
		at(loc, 2, 7):  3.2,
		at(loc, 3, 19): 4.4, // Tuesday 19–20: the window's last hour.
		at(loc, 3, 20): 7.0, // 20–21: after it.
	}
	days, err := DayPeaks(loc, from, to, now, PeakHours{Tariff: true}, fakeImport(kwh, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 3 {
		t.Fatalf("days = %d, want 3", len(days))
	}
	if days[0].Counted || days[0].Known {
		t.Fatalf("Sunday = %+v, want not counted", days[0])
	}
	if !days[1].Known || days[1].KW != 3.2 {
		t.Fatalf("Monday = %+v, want 3.2 kW at 07", days[1])
	}
	if !days[2].Known || days[2].KW != 4.4 || days[2].StartMs != at(loc, 3, 19) {
		t.Fatalf("Tuesday = %+v, want 4.4 kW at 19", days[2])
	}
}

func TestDayPeaksNightWeightHalvesNightHours(t *testing.T) {
	loc := stockholm(t)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, loc)
	kwh := map[int64]float64{
		at(loc, 1, 2):  8.0, // Night: 4.0 at half weight.
		at(loc, 1, 12): 5.0,
	}
	days, err := DayPeaks(loc, from, from.AddDate(0, 1, 0), now, PeakHours{Tariff: true, NightWeight: 0.5}, fakeImport(kwh, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 1 || days[0].KW != 5.0 || days[0].Weight != 1 {
		t.Fatalf("day = %+v, want the 5.0 kW day hour over the weighted night", days)
	}
	kwh[at(loc, 1, 2)] = 12.0
	days, _ = DayPeaks(loc, from, from.AddDate(0, 1, 0), now, PeakHours{Tariff: true, NightWeight: 0.5}, fakeImport(kwh, nil))
	if days[0].KW != 6.0 || days[0].Weight != 0.5 || days[0].StartMs != at(loc, 1, 2) {
		t.Fatalf("day = %+v, want the night hour at 6.0 kW, weight 0.5", days[0])
	}
}

func TestDayPeaksIgnoresThinlyCoveredHours(t *testing.T) {
	loc := stockholm(t)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, loc)
	kwh := map[int64]float64{at(loc, 1, 8): 2.0, at(loc, 1, 9): 1.0}
	days, err := DayPeaks(loc, from, from.AddDate(0, 1, 0), now, PeakHours{}, fakeImport(kwh, map[int64]bool{at(loc, 1, 8): true}))
	if err != nil {
		t.Fatal(err)
	}
	if days[0].KW != 1.0 {
		t.Fatalf("day = %+v, want the covered 1.0 kW hour, not the third-covered one", days[0])
	}
	days, _ = DayPeaks(loc, from, from.AddDate(0, 1, 0), now, PeakHours{}, fakeImport(nil, nil))
	if !days[0].Counted || days[0].Known {
		t.Fatalf("day without history = %+v, want counted and unknown", days[0])
	}
}

func TestDayPeaksAutumnClockChangeKeepsBothTwoOClockHours(t *testing.T) {
	loc := stockholm(t)
	from := time.Date(2026, 10, 25, 0, 0, 0, 0, loc)
	to := from.AddDate(0, 0, 1)
	// 02:00 comes twice on 25 October 2026; the second is the larger.
	first := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC).In(loc) // 02:00 CEST
	second := first.Add(time.Hour)                                 // 02:00 CET
	if first.Hour() != 2 || second.Hour() != 2 {
		t.Fatalf("expected a repeated 02:00, got %s", second)
	}
	kwh := map[int64]float64{first.UnixMilli(): 3.0, second.UnixMilli(): 3.5}
	days, err := DayPeaks(loc, from, to, to.Add(time.Hour), PeakHours{}, fakeImport(kwh, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 1 || days[0].KW != 3.5 || days[0].StartMs != second.UnixMilli() {
		t.Fatalf("day = %+v, want the second 02:00 at 3.5 kW", days)
	}
}

func TestDayPeaksPassesHistoryErrors(t *testing.T) {
	loc := stockholm(t)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	boom := errors.New("boom")
	_, err := DayPeaks(loc, from, from.AddDate(0, 1, 0), from.Add(5*time.Hour), PeakHours{}, func([][2]int64) ([]float64, []int64, error) {
		return nil, nil, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
}

func TestTopPeaksTakesOneHourPerDayHighestFirst(t *testing.T) {
	days := []DayPeak{
		{Day: "a", Known: true, KW: 5, StartMs: 1},
		{Day: "b", Known: true, KW: 8, StartMs: 2},
		{Day: "c"},
		{Day: "d", Known: true, KW: 6, StartMs: 4},
		{Day: "e", Known: true, KW: 6, StartMs: 3},
	}
	top := TopPeaks(days, 3)
	if len(top) != 3 || top[0].Day != "b" || top[1].Day != "e" || top[2].Day != "d" {
		t.Fatalf("top = %+v, want b, then the earlier of the 6 kW ties, e, then d", top)
	}
	if got := TopPeaks(days, 0); len(got) != 3 {
		t.Fatalf("default top = %d, want 3", len(got))
	}
	if got := TopPeaks(days[:1], 3); len(got) != 1 {
		t.Fatalf("top of one day = %d, want 1", len(got))
	}
}
