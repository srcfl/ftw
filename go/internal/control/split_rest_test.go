package control

import (
	"math"
	"testing"
)

// What one battery cannot take, at its floor or its power limit, goes to the
// batteries that can. Before, it was left on the grid.
func TestSplitHandsOnWhatABatteryCannotTake(t *testing.T) {
	bat := func(driver string, capacityWh, soc, maxW float64) batteryInfo {
		return batteryInfo{driver: driver, capacityWh: capacityWh, soc: soc, online: true, maxChargeW: maxW, maxDischargeW: maxW}
	}
	grouped := func(b batteryInfo, group string) batteryInfo { b.group = group; return b }
	for _, tc := range []struct {
		name    string
		bats    []batteryInfo
		targetW float64
		groupPV map[string]float64
		want    []float64
	}{
		{"one at the 5 % floor", []batteryInfo{bat("a", 6000, .05, 3000), bat("b", 10000, .5, 5000)}, -3100, nil, []float64{0, -3100}},
		{"one at its discharge limit", []batteryInfo{bat("a", 10000, .5, 1000), bat("b", 10000, .5, 5000)}, -4000, nil, []float64{-1000, -3000}},
		{"one at its charge limit", []batteryInfo{bat("a", 10000, .5, 1000), bat("b", 10000, .5, 5000)}, 4000, nil, []float64{1000, 3000}},
		{"the rest fills the next one too", []batteryInfo{bat("a", 10000, .5, 1000), bat("b", 10000, .5, 2500), bat("c", 10000, .5, 9000)}, -9000, nil, []float64{-1000, -2500, -5500}},
		{"more than all can take", []batteryInfo{bat("a", 10000, .5, 1000), bat("b", 10000, .5, 2000)}, -9000, nil, []float64{-1000, -2000}},
		{"solar beside the small one", []batteryInfo{grouped(bat("a", 10000, .5, 1000), "one"), grouped(bat("b", 10000, .5, 5000), "two")}, 4000, map[string]float64{"one": 4000}, []float64{1000, 3000}},
		{"all have room", []batteryInfo{bat("a", 5000, .5, 5000), bat("b", 15000, .5, 5000)}, -2000, nil, []float64{-500, -1500}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := distributeProportional(tc.bats, tc.targetW, tc.groupPV)
			if len(got) != len(tc.bats) {
				t.Fatalf("targets = %+v, want one per battery", got)
			}
			for i, tg := range got {
				if tg.Driver != tc.bats[i].driver || math.Abs(tg.TargetW-tc.want[i]) > 1 {
					t.Errorf("target %d = %+v, want %s %.0f W", i, tg, tc.bats[i].driver, tc.want[i])
				}
			}
		})
	}
}
