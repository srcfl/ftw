package main

import (
	"context"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/pvmodel"
)

// Snow forecast on the panels takes PV out of the plan the planner solves,
// whatever the provider's PV says. Without snow the plan keeps it.
func TestPlanHasNoPVOnPanelsUnderSnow(t *testing.T) {
	origin := time.Date(2026, 1, 5, 11, 59, 0, 0, time.UTC)
	target := origin.Add(time.Minute)
	for _, snowCm := range []float64{0, 5} {
		f := trackerFixture(origin)
		f.pv.Snow = func(from, to time.Time) []pvmodel.SnowHour {
			night := origin.Add(-8 * time.Hour)
			if snowCm == 0 || !night.After(from) || night.After(to) {
				return nil
			}
			return []pvmodel.SnowHour{{End: night, Cm: snowCm}}
		}
		in := f.Snapshot(origin, trackerWeather(target, origin))
		out := in.Resolve(context.Background(), trackerSlots(target, 4))
		for i, s := range out {
			if covered := s.PVW == 0; covered != (snowCm > 0) {
				t.Fatalf("%.0f cm of snow: slot %d plans %.0f W of PV", snowCm, i, -s.PVW)
			}
		}
	}
}
