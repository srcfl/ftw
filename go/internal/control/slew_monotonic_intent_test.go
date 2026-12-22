package control

import (
	"math"
	"testing"
	"time"
)

// The cut that stops a battery selling passes the slew limit. Beside a battery
// that only slews, the fleet still lands on the power that ends the export.
func TestNoExportCutKeepsAMixedFleetOnItsTarget(t *testing.T) {
	store := seedStore(-4000, []bat{{"ferroamp", -6551, 0.21}, {"sungrow", 0, 0.21}})
	st := NewState(0, 50, "ferroamp")
	st.Mode, st.SlewRateW = ModePlannerPassiveArbitrage, 500
	st.SlotDirective = func(time.Time) (SlotDirective, bool) { return SlotDirective{}, false }
	targets := ComputeDispatch(store, st, map[string]float64{"ferroamp": 15200, "sungrow": 15200}, 11040)
	got := map[string]float64{}
	for _, target := range targets {
		got[target.Driver] = target.TargetW
	}
	if total := got["ferroamp"] + got["sungrow"]; math.Abs(total+2551) > 60 || got["sungrow"] != -500 {
		t.Fatalf("targets = %v, want sungrow one slew step to -500 W and -2551 W in all", got)
	}
}

func TestProjectSlewToFleetClampIsBoundedAndOrderIndependent(t *testing.T) {
	type values struct {
		liveW, preSlewW, ordinaryW, snappedW, wantW float64
	}
	base := map[string]values{
		"alpha":   {liveW: 4000, preSlewW: 1000, ordinaryW: 3500, snappedW: 1000, wantW: 1937.5},
		"bravo":   {liveW: 3000, preSlewW: 1000, ordinaryW: 2500, snappedW: 1000, wantW: 1562.5},
		"charlie": {liveW: 0, preSlewW: 2000, ordinaryW: 500, snappedW: 500, wantW: 500},
	}
	orders := []struct {
		name    string
		drivers []string
	}{
		{name: "alphabetical", drivers: []string{"alpha", "bravo", "charlie"}},
		{name: "rotated", drivers: []string{"charlie", "alpha", "bravo"}},
		{name: "rotated again", drivers: []string{"bravo", "charlie", "alpha"}},
	}
	for _, sign := range []float64{1, -1} {
		for _, order := range orders {
			name := "charge"
			if sign < 0 {
				name = "discharge"
			}
			t.Run(name+"/"+order.name, func(t *testing.T) {
				targets := make([]DispatchTarget, 0, len(order.drivers))
				points := make([]slewFleetPoint, 0, len(order.drivers))
				for index, driver := range order.drivers {
					v := base[driver]
					targets = append(targets, DispatchTarget{Driver: driver, TargetW: sign * v.snappedW})
					points = append(points, slewFleetPoint{
						index: index,
						liveW: sign * v.liveW, preSlewW: sign * v.preSlewW, ordinaryW: sign * v.ordinaryW,
					})
				}

				got := projectSlewToFleetClamp(targets, points)
				var totalW float64
				for _, target := range got {
					v := base[target.Driver]
					wantW := sign * v.wantW
					if math.Abs(target.TargetW-wantW) > 1e-6 {
						t.Errorf("%s = %.3f W, want %.3f W", target.Driver, target.TargetW, wantW)
					}
					lowerW := math.Min(sign*v.liveW, sign*v.preSlewW)
					upperW := math.Max(sign*v.liveW, sign*v.preSlewW)
					if target.TargetW < lowerW-1e-6 || target.TargetW > upperW+1e-6 {
						t.Errorf("%s = %.3f W outside [%.3f, %.3f]", target.Driver, target.TargetW, lowerW, upperW)
					}
					totalW += target.TargetW
				}
				if wantTotalW := sign * 4000; math.Abs(totalW-wantTotalW) > 1e-6 {
					t.Errorf("fleet target = %.3f W, want boundary %.3f W", totalW, wantTotalW)
				}
			})
		}
	}
}

func TestProjectSlewToFleetClampPreservesSafeOrdinaryVector(t *testing.T) {
	targets := []DispatchTarget{
		{Driver: "alpha", TargetW: 3500},
		{Driver: "bravo", TargetW: 2500},
		{Driver: "charlie", TargetW: 500},
	}
	points := []slewFleetPoint{
		{index: 0, liveW: 4000, preSlewW: 1000, ordinaryW: 3500},
		{index: 1, liveW: 3000, preSlewW: 1000, ordinaryW: 2500},
		{index: 2, liveW: 0, preSlewW: 2000, ordinaryW: 500},
	}

	got := projectSlewToFleetClamp(targets, points)
	for i, want := range []float64{3500, 2500, 500} {
		if got[i].TargetW != want || got[i].Clamped {
			t.Errorf("target[%d] = %+v, want unchanged %.0f W ordinary slew", i, got[i], want)
		}
	}
}

func TestOrdinarySlewStillMovesOneStepFromLiveOutput(t *testing.T) {
	tests := []struct {
		name, driver        string
		liveW, holdW, wantW float64
		soc                 float64
	}{
		{name: "reduce charge", driver: "charge-battery", liveW: 2000, holdW: 1000, wantW: 1500, soc: 0.5},
		{name: "reduce discharge", driver: "discharge-battery", liveW: -2000, holdW: -1000, wantW: -1500, soc: 0.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := seedStore(0, []struct {
				name          string
				currentW, soc float64
			}{{tt.driver, tt.liveW, tt.soc}})
			st := NewState(0, 50, "meter")
			st.Mode = ModeSelfConsumption
			st.SlewEnabled = true
			st.SlewRateW = 500
			st.SetBatteryManualHold(BatteryManualHold{
				PowerW:    tt.holdW,
				ExpiresAt: time.Now().Add(time.Minute),
			})

			targets := ComputeDispatch(store, st, map[string]float64{tt.driver: 15200}, 11040)
			if len(targets) != 1 {
				t.Fatalf("targets = %+v, want one battery target", targets)
			}
			if got := targets[0].TargetW; got != tt.wantW {
				t.Fatalf("target = %.0f W, want one 500 W slew step to %.0f W", got, tt.wantW)
			}
		})
	}
}
