package control

import (
	"math"
	"testing"
	"time"
)

// A quarter where the plan buys the battery's charge keeps its power when
// the house draws more than the forecast, up to the fuse and the owner's
// import limit. Before, each kW the house took came off the battery: a user's
// battery charged 1-1.5 kW of a planned 3.7 kW in the cheapest quarters, with
// the grid held at 4.4 kW on a 35 A fuse.
func TestPlannedGridChargeKeepsPowerWhenTheHouseDrawsMore(t *testing.T) {
	const fuse35A = 24150.0
	for _, tc := range []struct {
		name                string
		chargeW, forecastW  float64 // the plan's battery charge and house load
		pvW                 float64 // the plan's PV, gone in the live reading
		houseW              float64 // what the house draws now
		fuseW, ceilingW     float64
		peakTariff          bool
		wantLowW, wantHighW float64
	}{
		{"house on forecast", 9400, 1100, 0, 1100, fuse35A, 0, false, 9400, 9400},
		{"house 1 kW over", 9400, 1100, 0, 2100, fuse35A, 0, false, 9400, 9400},
		{"house 3.5 kW over, smaller charge", 3700, 1100, 0, 4600, fuse35A, 0, false, 3650, 3750},
		{"house over, 16 A fuse holds", 9400, 1100, 0, 4600, 11040, 0, false, 5800, 6440},
		{"house over, the owner's import limit holds", 9400, 1100, 0, 4600, fuse35A, 8000, false, 2900, 3400},
		{"house over, import counts toward a peak tariff", 9400, 1100, 0, 4600, fuse35A, 0, true, 5850, 5950},
		{"house on forecast under a peak tariff", 9400, 1100, 0, 1100, fuse35A, 0, true, 9400, 9400},
		{"the charge was to come from PV", 4000, 1000, 5000, 1000, fuse35A, 0, false, -1050, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			st := newStateWithEnergyDispatch(SlotDirective{SlotStart: now, SlotEnd: now.Add(15 * time.Minute),
				BatteryEnergyWh: tc.chargeW / 4, Strategy: "arbitrage", PlannedGridW: tc.chargeW + tc.forecastW - tc.pvW,
				HasPlannedGridW: true, PeakTariff: tc.peakTariff}, "ferroamp")
			st.DriverLimits = map[string]PowerLimits{"ferroamp": {MaxChargeW: 9400, MaxDischargeW: 9400}}
			st.PeakImportCeilingW = tc.ceilingW
			// The battery already charges as planned.
			store := seedStore(tc.houseW+tc.chargeW, []struct {
				name          string
				currentW, soc float64
			}{{"ferroamp", tc.chargeW, 0.3}})
			targets := ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 15200}), tc.fuseW)
			if len(targets) != 1 {
				t.Fatalf("targets = %+v, want one", targets)
			}
			got := math.Round(targets[0].TargetW)
			if got < tc.wantLowW || got > tc.wantHighW {
				t.Errorf("order %.0f W with the house at %.0f W, want %.0f to %.0f W", got, tc.houseW, tc.wantLowW, tc.wantHighW)
			}
			if grid := tc.houseW + got; grid > tc.fuseW {
				t.Errorf("grid %.0f W over the %.0f W fuse", grid, tc.fuseW)
			}
		})
	}
}
