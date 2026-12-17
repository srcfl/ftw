package control

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
)

// restartAfterRise restarts Core just after a rise that waited for the
// minute, with the house at the field currents of
// TestEVHardLimitRestartKeepsChargingCarAtFieldCurrents (meter room 2,449.5 W
// above the car). It returns the orders after the restart.
func restartAfterRise(t *testing.T, fromW, toW float64, cleanStop bool) []float64 {
	t.Helper()
	s := newEVMeterSite(t, 0, 500)
	s.carMaxW = 10350
	s.onBoot = func() {
		s.ctrl.SetManualHold("garage", loadpoint.ManualHold{PowerW: toW, PhaseMode: "3p", Persistent: true})
	}
	s.ctrl.SetManualHold("garage", loadpoint.ManualHold{PowerW: fromW, PhaseMode: "3p", Persistent: true})
	s.run(3 * time.Minute)
	if s.offer() != fromW {
		t.Fatalf("setup: offer %.0f W", s.offer())
	}
	// Rise just after the once-a-minute refresh.
	for i := 0; i < 70; i++ {
		var saved struct {
			At time.Time `json:"at"`
		}
		for _, v := range s.config {
			_ = json.Unmarshal([]byte(v), &saved)
		}
		if s.now.Sub(saved.At) == 2*time.Second {
			break
		}
		s.step()
	}
	s.ctrl.SetManualHold("garage", loadpoint.ManualHold{PowerW: toW, PhaseMode: "3p", Persistent: true})
	s.run(8 * time.Second)
	if s.offer() != toW || s.evW != toW {
		t.Fatalf("setup: rise offer %.0f draw %.0f", s.offer(), s.evW)
	}
	s.houseW = 2081
	s.housePhaseA = [3]float64{20.45 - 10350.0/690, 17.05 - 10350.0/690, 15.87 - 10350.0/690}
	s.run(3 * time.Second)
	if cleanStop {
		s.ctrl.SaveOffersOnStop()
	}
	restartAt := s.now.Add(time.Second)
	s.boot()
	s.run(90 * time.Second)
	got := offerWatts(s.offersSince(restartAt))
	t.Logf("clean stop %v, %v->%v: orders after restart %v; max grid %.0f W", cleanStop, fromW, toW, got, s.maxGridW)
	return got
}

// A clean stop (SIGTERM, a restart from the API, an update) right after a
// rise keeps the car where it was, as when every rise was written at once.
func TestCleanStopRightAfterRiseKeepsTheOrder(t *testing.T) {
	for _, from := range []float64{4140, 8970} {
		for _, w := range restartAfterRise(t, from, 10350, true) {
			if w != 10350 {
				t.Fatalf("from %.0f W: a clean stop right after a rise moved the order", from)
			}
		}
	}
}

// A crash within the minute restores the order before the rise. The car may
// be held back to it while the meter's room is short, but never below it.
func TestCrashRightAfterRiseNeverGoesBelowTheSavedOrder(t *testing.T) {
	for _, w := range restartAfterRise(t, 4140, 10350, false) {
		if w < 4140 {
			t.Fatalf("a crash right after a rise cut the car below its saved order: %.0f W", w)
		}
	}
}
