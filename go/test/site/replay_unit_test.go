//go:build unix

package site

import (
	"math"
	"testing"
	"time"
)

func TestPickReplayDaysTakesOneOfEachKindFromFreshHouseholds(t *testing.T) {
	var days []replayDay
	add := func(house, key string, month int, load, pv, cover float64) {
		days = append(days, replayDay{path: house + "/" + key, household: house, key: key,
			month: month, loadKWh: load, pvKWh: pv, loadCover: cover})
	}
	for i := 0; i < 40; i++ { // ordinary days, none of a kind
		add("plain", string(rune('a'+i%26))+"x", 10, 20, 3, 1)
	}
	add("h1", "k1", 12, 30, 1, 1)   // winter
	add("h1", "k2", 12, 30, 0.1, 1) // winter and snow, h1 already taken
	add("h2", "k3", 12, 25, 0.1, 1) // snow: h2 makes 4 kWh on another day
	add("h2", "k4", 12, 25, 4, 1)
	add("h3", "k5", 6, 15, 30, 1)   // summer
	add("h4", "k6", 10, 90, 2, 1)   // high load
	add("h5", "k7", 10, 20, 2, 0.8) // gaps
	got := pickReplayDays(days)
	want := map[string]string{"winter": "h1/k1", "summer": "h3/k5", "snow": "h2/k3", "highload": "h4/k6", "gaps": "h5/k7"}
	for kind, path := range want {
		if got[kind].path != path {
			t.Errorf("%s: got %q, want %q", kind, got[kind].path, path)
		}
	}
	again := pickReplayDays(days)
	for kind := range want {
		if again[kind].path != got[kind].path {
			t.Errorf("%s: a second pick took %q, the first %q", kind, again[kind].path, got[kind].path)
		}
	}
}

func TestMidnightOffsetPutsLocalMidnightThere(t *testing.T) {
	for _, s := range []string{"2026-12-18T00:00:00Z", "2026-12-18T05:45:00Z", "2026-12-18T13:15:00Z", "2026-12-18T23:30:00Z"} {
		at, _ := time.Parse(time.RFC3339, s)
		zone, err := writeZone(t.TempDir()+"/zone", midnightOffsetS(at))
		if err != nil {
			t.Fatal(err)
		}
		local := at.In(zone)
		if local.Hour() != 0 || local.Minute() != 0 {
			t.Errorf("%s: local %s, want midnight", s, local)
		}
	}
}

func TestReplayPricesAndTariff(t *testing.T) {
	if got := fuseFor(13800); got != 20 {
		t.Errorf("13 800 W: fuse %v, want 20", got)
	}
	if got := fuseFor(11040); got != 16 {
		t.Errorf("11 040 W: fuse %v, want 16", got)
	}
	sell := []float64{50, 80, 120}
	buy := make([]float64, len(sell))
	for i, s := range sell {
		buy[i] = (s + 60.5) * 1.25
	}
	if got := replayTariff(buy, sell); math.Abs(got-60.5) > 0.01 {
		t.Errorf("tariff %v, want 60.5", got)
	}
	from := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	zone, _ := writeZone(t.TempDir()+"/zone", midnightOffsetS(from))
	sek := make([]float64, 2*quartersPerDay)
	p := &priceServer{zone: zone, replay: &replayPrices{from: from, sek: sek, next: quartersPerDay, nextAt: time.Now().Add(time.Hour)}}
	if got := len(p.rows(2026, 12, 18)); got != quartersPerDay {
		t.Errorf("the day: %d quarters, want 96", got)
	}
	if got := len(p.rows(2026, 12, 19)); got != 0 {
		t.Errorf("the next day before its prices are out: %d quarters, want 0", got)
	}
	p.replay.nextAt = time.Now().Add(-time.Second)
	if got := len(p.rows(2026, 12, 19)); got != quartersPerDay {
		t.Errorf("the next day after: %d quarters, want 96", got)
	}
}

func TestHeldFillsGaps(t *testing.T) {
	a, b := 100.0, 300.0
	got := held([]*float64{nil, &a, nil, &b, nil})
	want := []float64{100, 100, 100, 300, 300}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestPlannedExport(t *testing.T) {
	if plannedExport(&ftwPlanNow{PlannedBatteryW: -3000, PlannedLoadW: 4000, PlannedPVW: 0}) {
		t.Error("a discharge the house takes is no export")
	}
	if !plannedExport(&ftwPlanNow{PlannedBatteryW: -3000, PlannedLoadW: 2000, PlannedPVW: -500}) {
		t.Error("a discharge beyond the house is an export")
	}
	if plannedExport(nil) {
		t.Error("no plan, no planned export")
	}
}
