package api

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/loadpoint"
)

// A start/stop charger's recommended step is its full current at 240 V. At
// 230 V the same watts read as more amps than the charger has, so one that
// charged as it should was shown as limited, with a warning.
func TestFullStepOfAStartStopChargerIsNotALimit(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		amps, phases             int
		stepW, drawW             float64
		extra                    string
		requestedA               float64
		status, reason, severity string
	}{
		{"16 A on three phases", 16, 3, 11520, 10900, `,"max_a":16`, 16, "following", "power_observed", "info"},
		{"32 A on one phase", 32, 1, 7680, 7300, `,"max_a":32,"device_limit_a":32,"device_limit_age_s":1`, 32, "following", "power_observed", "info"},
		{"a step without the 240 V room", 16, 3, 11040, 10900, `,"max_a":16`, 16, "following", "power_observed", "info"},
		{"the charger offers less", 16, 3, 11520, 6900, `,"max_a":10`, 16, "limited", "offered_current_lower", "warning"},
		{"the charger is set lower", 32, 1, 7680, 3600, `,"max_a":16,"device_limit_a":16,"device_limit_age_s":1`, 32, "limited", "device_limit", "warning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mode := map[int]string{1: "1p", 3: "3p"}[tc.phases]
				e := newEVTrace(tc.drawW)
				e.extra = tc.extra
				e.srv.deps.CfgMu = &sync.RWMutex{}
				e.srv.deps.Cfg = &config.Config{
					Fuse: config.Fuse{MaxAmps: 35, Phases: 3, Voltage: 230},
					Drivers: []config.Driver{{Name: "easee", Lua: "drivers/home_assistant_charger.lua",
						Config: map[string]any{"on_off": true, "max_a": tc.amps, "phases": tc.phases}}},
					Loadpoints: []config.Loadpoint{{ID: "garage", DriverName: "easee", PhaseMode: mode,
						MinChargeW: tc.stepW, MaxChargeW: tc.stepW, AllowedStepsW: []float64{0, tc.stepW}}},
				}
				e.mgr.Load([]loadpoint.Config{{ID: "garage", DriverName: "easee", PhaseMode: mode,
					MinChargeW: tc.stepW, MaxChargeW: tc.stepW, AllowedStepsW: []float64{0, tc.stepW}}})
				for range 10 * 60 / 5 {
					e.changedAt = time.Now()
					e.tick(tc.stepW, "manual_hold")
				}
				f := e.verdict(t)
				if f.Status != tc.status || f.Reason != tc.reason || f.Severity != tc.severity {
					t.Errorf("got %s/%s/%s, want %s/%s/%s", f.Status, f.Reason, f.Severity, tc.status, tc.reason, tc.severity)
				}
				if f.RequestedA == nil {
					t.Error("no requested current")
				} else if *f.RequestedA != tc.requestedA {
					t.Errorf("requested %g A, want %g", *f.RequestedA, tc.requestedA)
				}
			})
		})
	}
}
