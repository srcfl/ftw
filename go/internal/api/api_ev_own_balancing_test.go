package api

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
)

// A charger that balances its own load has an order to run and sets its own
// current. Any draw up to the order is what it should do; only a long stop,
// more than the order, or a charger that is not running asks for a look.
func TestOwnLoadBalancingDrawIsNoFault(t *testing.T) {
	for _, tc := range []struct {
		name, extra              string
		startW, drawW            float64
		after                    time.Duration
		status, reason, severity string
	}{
		{"half the order", `,"max_a":16`, 4140, 5500, 30 * time.Minute, "following", "own_load_balancing", "info"},
		{"an ordinary charger at half the order", `,"max_a":16`, 0, 5500, 30 * time.Minute, "not_following", "power_below_target", "warning"},
		{"the whole order", `,"max_a":16`, 4140, 11000, 30 * time.Minute, "following", "power_observed", "info"},
		{"pauses itself", `,"max_a":16`, 4140, 0, 10 * time.Minute, "waiting", "own_load_balancing_wait", "info"},
		{"nothing for long", `,"max_a":16`, 4140, 0, 20 * time.Minute, "not_following", "no_power_response", "warning"},
		{"more than the order", `,"max_a":16`, 4140, 14000, 10 * time.Minute, "not_following", "power_above_target", "warning"},
		{"not running", `,"max_a":0`, 4140, 5500, 10 * time.Minute, "limited", "offered_current_lower", "warning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stepW := 11520.0
				if tc.startW == 0 {
					stepW = 11040
				}
				e := newEVTrace(11000)
				e.mgr.Load([]loadpoint.Config{{ID: "garage", DriverName: "easee", MinChargeW: stepW, MaxChargeW: stepW,
					AllowedStepsW: []float64{0, stepW}, OwnBalancing: tc.startW > 0, FuseStartW: tc.startW}})
				e.extra = `,"max_a":16`
				for range 5 * 60 / 5 {
					e.tick(stepW, "manual_hold")
				}
				e.drawW, e.changedAt, e.extra = tc.drawW, time.Now(), tc.extra
				var f ControlFeedback
				for range int(tc.after / (5 * time.Second)) {
					e.tick(stepW, "manual_hold")
					f = e.verdict(t)
					if tc.severity == "info" && f.Severity != "info" {
						t.Fatalf("%s/%s/%s on the way", f.Status, f.Reason, f.Severity)
					}
				}
				if f.Status != tc.status || f.Reason != tc.reason || f.Severity != tc.severity {
					t.Fatalf("got %s/%s/%s, want %s/%s/%s", f.Status, f.Reason, f.Severity, tc.status, tc.reason, tc.severity)
				}
			})
		})
	}
}
