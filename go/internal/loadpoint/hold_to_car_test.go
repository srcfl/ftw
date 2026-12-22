package loadpoint

import (
	"context"
	"testing"
	"time"
)

// Charge now at full power orders the current the car's own charger takes,
// on the phases the order names, and never stops a charge for it.
func TestChargeNowHoldsToTheCar(t *testing.T) {
	stepless := Config{MinChargeW: 4140, MaxChargeW: 22080, PhaseMode: "3p"}
	stepped := Config{MinChargeW: 1600, MaxChargeW: 22200, PhaseMode: "3p", AllowedStepsW: []float64{0, 1600, 4800, 7600, 10400, 11100, 11800, 22200}}
	onOff := Config{MinChargeW: 22080, MaxChargeW: 22080, PhaseMode: "3p", AllowedStepsW: []float64{0, 22080}}
	onePhase := Config{MinChargeW: 1380, MaxChargeW: 7360, PhaseMode: "1p"}
	for _, tc := range []struct {
		name  string
		cfg   Config
		car   CarBinding
		fuseA float64
		holdW float64
		wantW float64
		why   string
	}{
		{"nobody has set the car", stepless, CarBinding{}, 35, 22080, 22080, "manual_hold"},
		{"7.4 kW on two phases", stepless, CarBinding{MaxW: 7360, Phases: 2}, 35, 22080, 11040, "manual_hold"},
		{"7.4 kW on one phase takes 32 A", stepless, CarBinding{MaxW: 7360, Phases: 1}, 35, 22080, 22080, "manual_hold"},
		{"3.7 kW on one phase", stepless, CarBinding{MaxW: 3680, Phases: 1}, 35, 22080, 11040, "manual_hold"},
		{"11 kW on three phases", stepless, CarBinding{MaxW: 11040, Phases: 3}, 35, 22080, 11040, "manual_hold"},
		{"11,000 W is 16 A too", stepless, CarBinding{MaxW: 11000, Phases: 3}, 35, 22080, 11040, "manual_hold"},
		{"a power without phases may be on one", stepless, CarBinding{MaxW: 7360}, 35, 22080, 22080, "manual_hold"},
		{"a lower request stands", stepless, CarBinding{MaxW: 7360, Phases: 2}, 35, 6900, 6900, "manual_hold"},
		{"the step for 16 A", stepped, CarBinding{MaxW: 7360, Phases: 2}, 35, 22200, 11100, "manual_hold"},
		{"a start/stop charger still runs", onOff, CarBinding{MaxW: 7360, Phases: 2}, 35, 22080, 22080, "manual_hold"},
		{"a two-phase car on a one-phase charger", onePhase, CarBinding{MaxW: 7360, Phases: 2}, 35, 7360, 3680, "manual_hold"},
		{"a fuse below the car keeps its reason", stepless, CarBinding{MaxW: 11040, Phases: 3}, 10, 22080, 6900, "charger_limit"},
		{"the car below the fuse", stepless, CarBinding{MaxW: 7360, Phases: 2}, 25, 22080, 11040, "manual_hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.ID, tc.cfg.DriverName = "garage", "ctek"
			sender := &fakeSender{}
			samples := map[string]EVSample{"ctek": {Connected: true, RequestActive: true}}
			c := newTestController(t, []Config{tc.cfg}, nil, samples, sender)
			c.SetSiteFuse(SiteFuse{MaxAmps: tc.fuseA, Voltage: 230, PhaseCnt: 3})
			c.manager.SetCarBinding("garage", tc.car)
			c.SetManualHold("garage", ManualHold{PowerW: tc.holdW, Persistent: true})
			c.Tick(context.Background(), time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC))
			if w, why := commandedReason(t, c, "garage"); w != tc.wantW || why != tc.why {
				t.Fatalf("ordered %.0f W (%s), want %.0f W (%s)", w, why, tc.wantW, tc.why)
			}
		})
	}
}
