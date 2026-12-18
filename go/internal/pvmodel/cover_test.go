package pvmodel

import (
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

func feedDay(m *Model, day time.Time, cloud, share float64) {
	for min := 0; min < 24*60; min++ {
		at := day.Add(time.Duration(min) * time.Minute)
		cs := clearSkySim(at)
		m.Update(cs, cloud, at, share*6000*cs/1000)
	}
}

func noonOf(m *Model, day time.Time) float64 {
	at := day.Add(11 * time.Hour)
	return m.Predict(clearSkySim(at), 5, at)
}

// Snow on the panels: nothing comes in clear sky. From the first covered day
// the forecast is 0 W, the learned fit stays as it was, and it is back in use
// as soon as the panels produce again.
func TestCoveredPanelsForecastNothingAndKeepTheirFit(t *testing.T) {
	m := NewModel(6000)
	day0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 20; d++ {
		feedDay(m, day0.AddDate(0, 0, d), 5, 0.8)
	}
	warm, beta, coverage := noonOf(m, day0.AddDate(0, 0, 20)), m.Beta, m.CoverageDays
	if math.Abs(warm-4000) > 200 {
		t.Fatalf("warm model forecasts %.0f W at noon, want about 4000", warm)
	}
	for d := 20; d < 23; d++ {
		feedDay(m, day0.AddDate(0, 0, d), 5, 0)
		if !m.Covered() {
			t.Fatalf("snow day %d: not covered", d-19)
		}
		if got := noonOf(m, day0.AddDate(0, 0, d+1)); got != 0 {
			t.Fatalf("after snow day %d the forecast for noon is %.0f W, want 0", d-19, got)
		}
	}
	if m.Beta != beta || m.CoverageDays != coverage {
		t.Fatal("snow changed the learned fit of the plant")
	}
	// The snow slides off at 10:00 on the fourth day.
	day := day0.AddDate(0, 0, 23)
	for min := 6 * 60; min < 10*60+5; min++ {
		at := day.Add(time.Duration(min) * time.Minute)
		share := 0.0
		if min >= 10*60 {
			share = 0.8
		}
		m.Update(clearSkySim(at), 5, at, share*6000*clearSkySim(at)/1000)
	}
	if m.Covered() {
		t.Fatal("still covered after the panels produce again")
	}
	if got := noonOf(m, day0.AddDate(0, 0, 24)); math.Abs(got-warm) > 200 {
		t.Fatalf("after the snow the forecast for noon is %.0f W, want the %.0f W from before", got, warm)
	}
}

// Heavy cloud the forecast missed still gives diffuse light: not snow.
func TestDarkCloudIsNotSnow(t *testing.T) {
	m := NewModel(6000)
	day0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 20; d++ {
		feedDay(m, day0.AddDate(0, 0, d), 5, 0.8)
	}
	feedDay(m, day0.AddDate(0, 0, 20), 5, 0.8*0.12)
	if m.Covered() {
		t.Fatal("a dark day was taken for snow")
	}
}

// A shadow or a short outage is not snow: two hours of nothing are needed.
func TestAShortDropIsNotSnow(t *testing.T) {
	m := NewModel(6000)
	day0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 20; d++ {
		feedDay(m, day0.AddDate(0, 0, d), 5, 0.8)
	}
	day := day0.AddDate(0, 0, 20)
	for min := 6 * 60; min < 18*60; min++ {
		at := day.Add(time.Duration(min) * time.Minute)
		share := 0.8
		if min >= 10*60 && min < 11*60+30 {
			share = 0
		}
		m.Update(clearSkySim(at), 5, at, share*6000*clearSkySim(at)/1000)
	}
	if m.Covered() {
		t.Fatal("90 minutes of nothing was taken for snow")
	}
}

// A silent inverter in daylight, while the site meter reads and the site
// does not export, counts toward covered panels; an exporting site does not.
func TestSilentInverterCountsAsCoveredUnlessTheSiteExports(t *testing.T) {
	for _, test := range []struct {
		name  string
		gridW float64
		want  bool
	}{{"importing", 800, true}, {"exporting", -1500, false}} {
		t.Run(test.name, func(t *testing.T) {
			tel := telemetry.NewStore()
			tel.Update("pv", telemetry.DerPV, -3000, nil, nil)
			tel.RecordDriverSuccess("pv")
			tel.WatchdogScan(-time.Nanosecond) // the inverter goes silent
			tel.Update("grid", telemetry.DerMeter, test.gridW, nil, nil)
			tel.RecordDriverSuccess("grid")
			s := NewService(nil, tel, func(time.Time) float64 { return 700 }, func(time.Time) (float64, bool) { return 0, true }, 6000)
			s.SetSiteMeter("grid")
			now := time.Now()
			// Two hours of silence so far, one sample short.
			s.model.CoverCount, s.model.CoverStartMs, s.model.CoverLastMs = coverSamples-1, now.Add(-3*time.Hour).UnixMilli(), now.Add(-time.Minute).UnixMilli()
			s.sampleAt(now)
			if got := s.Model().Covered(); got != test.want {
				t.Fatalf("covered=%v want %v", got, test.want)
			}
			if s.Model().Samples != 0 {
				t.Fatal("a silent inverter trained the model")
			}
		})
	}
}
