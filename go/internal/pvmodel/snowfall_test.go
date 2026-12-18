package pvmodel

import (
	"testing"
	"time"
)

// Snow is forecast overnight on panels that produced yesterday: tomorrow's
// noon is planned at 0 W before any covered sample is measured, and the
// panels producing after the snow ends it.
func TestForecastSnowCoversThePanelsBeforeItIsMeasured(t *testing.T) {
	day0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s := NewService(nil, nil, clearSkySim, func(time.Time) (float64, bool) { return 5, true }, 6000)
	for d := 0; d < 20; d++ {
		feedDay(s.model, day0.AddDate(0, 0, d), 5, 0.8)
	}
	night := day0.AddDate(0, 0, 20).Add(2 * time.Hour)
	snowEnd := night
	snow := 0.0
	s.Snow = func(from, to time.Time) []SnowHour {
		if snowEnd.After(from) && !snowEnd.After(to) {
			return []SnowHour{{End: snowEnd, Cm: snow}}
		}
		return nil
	}
	noon := day0.AddDate(0, 0, 20).Add(11 * time.Hour)
	if got := s.PredictStructural(noon, 5); got < 3500 {
		t.Fatalf("without snow noon is %.0f W, want about 4000", got)
	}
	snow = 0.5
	if got := s.PredictStructural(noon, 5); got < 3500 {
		t.Fatalf("half a cm covers nothing, got %.0f W", got)
	}
	snow = 5
	if got := s.PredictStructural(noon, 5); got != 0 {
		t.Fatalf("after 5 cm of forecast snow noon is %.0f W, want 0", got)
	}
	// Two days on, the snow left the window.
	if got := s.PredictStructural(noon.AddDate(0, 0, 2), 5); got < 3500 {
		t.Fatalf("two days after the snow noon is %.0f W, want about 4000", got)
	}
	// The panels produce after the snow: it has slid off.
	for min := 9 * 60; min < 10*60; min++ {
		at := day0.AddDate(0, 0, 20).Add(time.Duration(min) * time.Minute)
		s.model.Update(clearSkySim(at), 5, at, 0.8*6000*clearSkySim(at)/1000)
	}
	if got := s.PredictStructural(noon, 5); got < 3500 {
		t.Fatalf("panels that produce after the snow still forecast %.0f W", got)
	}
}
