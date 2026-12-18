package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// Stored snowfall is given for the hours that end in the window, and rows
// fetched before a weather reset are left out.
func TestForecastSnowfallSumsStoredHours(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	base := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	cm := func(v float64) *float64 { return &v }
	if err := st.SaveForecasts([]state.ForecastPoint{
		{SlotTsMs: base.UnixMilli(), SnowCm: cm(2), Source: "t", FetchedAtMs: 10},
		{SlotTsMs: base.Add(time.Hour).UnixMilli(), SnowCm: cm(3), Source: "t", FetchedAtMs: 20},
		{SlotTsMs: base.Add(2 * time.Hour).UnixMilli(), SnowCm: cm(0), Source: "t", FetchedAtMs: 20},
		{SlotTsMs: base.Add(5 * time.Hour).UnixMilli(), SnowCm: cm(9), Source: "t", FetchedAtMs: 20},
	}); err != nil {
		t.Fatal(err)
	}
	got := forecastSnowfall(st, base, base.Add(4*time.Hour), 0)
	if len(got) != 2 || got[0].Cm+got[1].Cm != 5 || !got[1].End.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("got %+v, want 2 and 3 cm ending 01:00 and 02:00", got)
	}
	if got := forecastSnowfall(st, base, base.Add(4*time.Hour), 15); len(got) != 1 || got[0].Cm != 3 {
		t.Fatalf("after a weather reset got %+v, want 3 cm", got)
	}
}
