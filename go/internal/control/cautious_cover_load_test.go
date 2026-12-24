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
	const smallW = -4 * mpc.SlotIdleEnergyWh // the most a quarter-hour idles
	for _, tc := range []struct {
		name                 string
		mode                 Mode
		car, coversEV        bool
		plannedW, plannedNet float64 // the plan's battery and grid
		wantW                float64 // where the battery settles
		sells                bool
		goneMin              int // of the quarter-hour when the plan was made
	}{
		{"passive", ModePlannerPassiveArbitrage, false, false, -cautiousW, 0, -houseW, false, 0},
		{"passive, car on the grid", ModePlannerPassiveArbitrage, true, false, -cautiousW, carW, -houseW, false, 0},
		{"passive, car on the battery", ModePlannerPassiveArbitrage, true, true, -cautiousW - carW, 0, -houseW - carW, false, 0},
		{"arbitrage", ModePlannerArbitrage, false, false, -cautiousW, 0, -houseW, false, 0},
		// The most export a slot may plan and still count as covering load.
		{"arbitrage, just inside the tolerance", ModePlannerArbitrage, false, false,
			-cautiousW - 99, -99, -houseW, false, 0},
		{"arbitrage, planned export", ModePlannerArbitrage, false, false,
			-cautiousW - 100, -100, -cautiousW - 100, true, 0},
		// A discharge this small is not run at all. One step more is, and
		// then it covers the whole house, not only the planned part.
		{"passive, 50 Wh", ModePlannerPassiveArbitrage, false, false, smallW, cautiousW + smallW, 0, false, 0},
		{"arbitrage, 50 Wh", ModePlannerArbitrage, false, false, smallW, cautiousW + smallW, 0, false, 0},
		{"passive, more than 50 Wh", ModePlannerPassiveArbitrage, false, false, smallW - 4, cautiousW + smallW - 4, -houseW, false, 0},
		{"arbitrage, more than 50 Wh", ModePlannerArbitrage, false, false, smallW - 4, cautiousW + smallW - 4, -houseW, false, 0},
		// 38 Wh are left of the second, but the slot was planned as 57.5 Wh.
		{"passive, 47.5 Wh and a third gone", ModePlannerPassiveArbitrage, false, false, -190, cautiousW - 190, 0, false, 5},
		{"passive, 57.5 Wh and a third gone", ModePlannerPassiveArbitrage, false, false, -230, cautiousW - 230, -houseW, false, 5},
		// This mode runs no plan: the battery follows the meter in every slot.
		{"self consumption", ModeSelfConsumption, false, false, -cautiousW, 0, -houseW, false, 0},
		{"self consumption, 50 Wh", ModeSelfConsumption, false, false, smallW, cautiousW + smallW, -houseW, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().Truncate(15 * time.Minute)
			now := start.Add(time.Duration(tc.goneMin) * time.Minute)
			svc := &mpc.Service{}
			mode, _ := PlannerMPCMode(tc.mode)
			svc.InstallPlan(mpc.Plan{GeneratedAtMs: time.Now().UnixMilli(), Mode: mode, Actions: []mpc.Action{{
				SlotStartMs: start.UnixMilli(), ExecutionStartMs: now.UnixMilli(), SlotLenMin: 15, LoadW: cautiousW, BatteryW: tc.plannedW, GridW: tc.plannedNet,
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
