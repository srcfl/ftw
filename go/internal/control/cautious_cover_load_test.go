package control

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The planner keeps its forecast caution on the strength of this: a slot
// planned to cover the cautious load sells no battery energy when the house
// draws only the point load (mpc's pointLoadReplay). A slot planned as export
// does not follow the house, and the replay counts on that too.
func TestCautiousCoverLoadSlotSellsNothing(t *testing.T) {
	const houseW, cautiousW, carW = 1000.0, 1600.0, 2000.0
	for _, tc := range []struct {
		name                 string
		mode                 Mode
		car, coversEV        bool
		plannedW, plannedNet float64 // the plan's battery and grid
		wantW                float64 // where the battery settles
		sells                bool
	}{
		{"passive", ModePlannerPassiveArbitrage, false, false, -cautiousW, 0, -houseW, false},
		{"passive, car on the grid", ModePlannerPassiveArbitrage, true, false, -cautiousW, carW, -houseW, false},
		{"passive, car on the battery", ModePlannerPassiveArbitrage, true, true, -cautiousW - carW, 0, -houseW - carW, false},
		{"arbitrage", ModePlannerArbitrage, false, false, -cautiousW, 0, -houseW, false},
		// The most export a slot may plan and still count as covering load.
		{"arbitrage, just inside the tolerance", ModePlannerArbitrage, false, false,
			-cautiousW - mpc.CoverLoadExportToleranceW + 1, -mpc.CoverLoadExportToleranceW + 1, -houseW, false},
		{"arbitrage, planned export", ModePlannerArbitrage, false, false,
			-cautiousW - mpc.CoverLoadExportToleranceW, -mpc.CoverLoadExportToleranceW, -cautiousW - mpc.CoverLoadExportToleranceW, true},
		// This mode runs no plan: the battery follows the meter in every slot.
		{"self consumption", ModeSelfConsumption, false, false, -cautiousW, 0, -houseW, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().Truncate(15 * time.Minute)
			now := start
			svc := &mpc.Service{}
			mode, _ := PlannerMPCMode(tc.mode)
			svc.InstallPlan(mpc.Plan{GeneratedAtMs: time.Now().UnixMilli(), Mode: mode, Actions: []mpc.Action{{
				SlotStartMs: start.UnixMilli(), SlotLenMin: 15, LoadW: cautiousW, BatteryW: tc.plannedW, GridW: tc.plannedNet,
			}}}, mpc.Params{Mode: mode, CapacityWh: 20000}, "")

			// The battery already runs the plan when the house turns out lower.
			battery, soc := tc.plannedW, .6
			store := telemetry.NewStore()
			for _, driver := range []string{"ferroamp", "easee"} {
				store.DriverHealthMut(driver).RecordSuccess()
			}
			st := NewState(0, 42, "ferroamp")
			st.Mode, st.BatteryCoversEV = tc.mode, tc.coversEV
			st.SlewRateW, st.MinDispatchIntervalS = 500, 0
			st.clock = func() time.Time { return now }
			st.SlotDirective = func(at time.Time) (SlotDirective, bool) {
				d, ok := svc.SlotDirectiveAt(at)
				return SlotDirectiveFromMPC(d), ok
			}
			var soldWh float64
			const ticks, tickS = 100, 5
			for i := range ticks {
				net := houseW + battery
				if tc.car {
					net += carW
					store.Update("easee", telemetry.DerEV, carW, nil, nil)
				}
				store.Update("ferroamp", telemetry.DerMeter, net, nil, nil)
				store.Update("ferroamp", telemetry.DerBattery, battery, &soc, nil)
				now = now.Add(tickS * time.Second)
				receivedAt(store, now)
				// The step itself is what no controller sees before the meter.
				if i > 10 {
					soldWh += max(0, -net) * tickS / 3600
				}
				for _, target := range ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 20000}), 11000) {
					battery = target.TargetW
				}
			}
			if off := battery - tc.wantW; off < -50 || off > 2*42 {
				t.Errorf("battery settled at %.0f W, want about %.0f W", battery, tc.wantW)
			}
			if (soldWh > .5) != tc.sells {
				t.Errorf("sold %.1f Wh in %d ticks, want a sale = %v", soldWh, ticks, tc.sells)
			}
		})
	}
}
