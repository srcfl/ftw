package main

import (
	"slices"
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A driver reports calibration on every poll. Only the start and the end are
// news: each is said once, and a removed driver is not a finished calibration.
func TestBatteryCalibrationsSayStartAndEndOnce(t *testing.T) {
	var c batteryCalibrations
	health := func(calibrating ...string) map[string]telemetry.DriverHealth {
		out := map[string]telemetry.DriverHealth{"pixii": {Name: "pixii"}, "sungrow": {Name: "sungrow"}, "meter": {Name: "meter"}}
		for _, name := range calibrating {
			h := out[name]
			h.Calibrating = true
			out[name] = h
		}
		return out
	}
	step := func(h map[string]telemetry.DriverHealth, wantStarted, wantEnded []string) {
		t.Helper()
		started, ended := c.observe(h)
		if !slices.Equal(started, wantStarted) || !slices.Equal(ended, wantEnded) {
			t.Fatalf("started %v ended %v, want %v and %v", started, ended, wantStarted, wantEnded)
		}
		if logBatteryCalibrations(started, ended) != (len(wantStarted)+len(wantEnded) > 0) {
			t.Fatal("change reported wrongly")
		}
	}
	step(health(), nil, nil)
	step(health("pixii"), []string{"pixii"}, nil)
	step(health("pixii"), nil, nil)
	step(health("pixii", "sungrow"), []string{"sungrow"}, nil)
	step(health("sungrow"), nil, []string{"pixii"})
	step(health(), nil, []string{"sungrow"})
	step(health(), nil, nil)

	step(health("pixii"), []string{"pixii"}, nil)
	gone := health()
	delete(gone, "pixii")
	step(gone, nil, nil)
	step(health(), nil, nil)
}
