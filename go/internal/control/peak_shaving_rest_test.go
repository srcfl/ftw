package control

import (
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Between 0 W and the peak limit the battery rests. It used to keep its last
// power there: after a peak it emptied itself, and once the sun was gone it
// charged from the grid up to the limit.
func TestPeakShavingRestsBetweenThePeaks(t *testing.T) {
	const limitW, settleTicks, stepTicks = 4000.0, 30, 90
	type step struct {
		name         string
		houseW, carW float64 // houseW is the house less its PV
		wantBatteryW float64
	}
	for _, c := range []struct {
		name          string
		coversEV      bool
		startBatteryW float64
		steps         []step
	}{
		// The inverter covered the house by itself until Core took over.
		{"a peak, then sun", false, -2100, []step{
			{"under the limit", 2100, 0, 0},
			{"the peak", 6900, 0, -2900},
			{"after the peak", 2100, 0, 0},
			{"a rise that stays under the limit", 3500, 0, 0},
			{"the sun", -3900, 0, 3900},
			{"after the sun", 2100, 0, 0},
		}},
		{"a car the battery covers", true, 0, []step{
			{"the car charges", 2100, 7000, -5100},
			{"the car slows", 2100, 1400, 0},
		}},
		{"a car the battery leaves to the grid", false, -2900, []step{
			{"the car charges", 2100, 7000, 0},
			{"the car takes the sun", -3900, 7000, 0},
			{"the car leaves some sun", -9000, 7000, 2000},
			{"the house alone is over the limit", 6900, 7000, -2900},
			{"after the peak", 2100, 7000, 0},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := NewState(0, 50, "ferroamp")
			st.Mode, st.PeakLimitW, st.BatteryCoversEV = ModePeakShaving, limitW, c.coversEV
			st.SlewRateW, st.MinDispatchIntervalS = 500, 0
			clk := time.Now()
			st.clock = func() time.Time { return clk }
			batteryW := c.startBatteryW
			store := seedStore(c.steps[0].houseW+c.steps[0].carW+batteryW, []bat{{"ferroamp", batteryW, 0.5}})
			for _, s := range c.steps {
				st.ManualEVChargingW, st.EVChargingW = s.carW, s.carW
				for i := range stepTicks {
					clk = clk.Add(5 * time.Second)
					store.Update("ferroamp", telemetry.DerBattery, batteryW, ptrF64(0.5), nil)
					store.Update("ferroamp", telemetry.DerMeter, s.houseW+s.carW+batteryW, nil, nil)
					store.DriverHealthMut("ferroamp").RecordSuccess()
					receivedAt(store, clk)
					if i >= settleTicks && math.Abs(batteryW-s.wantBatteryW) > 100 {
						t.Fatalf("%s: battery at %.0f W on tick %d, want %.0f", s.name, batteryW, i, s.wantBatteryW)
					}
					for _, target := range ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 15_200}), 100_000) {
						batteryW = target.TargetW
					}
				}
			}
		})
	}
}
