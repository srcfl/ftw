package control

import (
	"math"
	"reflect"
	"testing"
	"time"
)

// The owner may choose a planner floor under Core's own 5 %, down to 0. Then
// every rule that stops at 5 % stops at the chosen level instead; without the
// choice 5 % holds, also for a low level the config or the inverter gives.

func TestSoCFloorsUnderCoresOwn(t *testing.T) {
	for _, tc := range []struct {
		name         string
		lim          PowerLimits
		owner, inAll float64
	}{
		{"nothing set", PowerLimits{}, 0.05, 0.05},
		{"0 that nobody chose", PowerLimits{SoCMin: 0}, 0.05, 0.05},
		{"3 % that nobody chose", PowerLimits{SoCMin: 0.03}, 0.05, 0.05},
		{"default 10 %", PowerLimits{SoCMin: 0.10}, 0.10, 0.05},
		{"chose 0", PowerLimits{SoCMinSet: true}, 0, 0},
		{"chose 3 %", PowerLimits{SoCMin: 0.03, SoCMinSet: true}, 0.03, 0.03},
		{"chose 20 %", PowerLimits{SoCMin: 0.20, SoCMinSet: true}, 0.20, 0.05},
		{"not a level", PowerLimits{SoCMin: math.NaN(), SoCMinSet: true}, 0.05, 0.05},
		{"under empty", PowerLimits{SoCMin: -0.2, SoCMinSet: true}, 0.05, 0.05},
	} {
		if got := tc.lim.socFloor(); got != tc.owner {
			t.Errorf("%s: socFloor = %v, want %v", tc.name, got, tc.owner)
		}
		if got := tc.lim.hardSoCFloor(); got != tc.inAll {
			t.Errorf("%s: hardSoCFloor = %v, want %v", tc.name, got, tc.inAll)
		}
	}
}

func dispatchAtSoC(mode Mode, energy bool, lim PowerLimits, currentW, soc float64) []DispatchTarget {
	store := seedStore(2000+currentW, []struct {
		name          string
		currentW, soc float64
	}{{"bat", currentW, soc}})
	st := NewState(0, 50, "ferroamp")
	st.Mode = mode
	st.UseEnergyDispatch = energy
	st.SlewRateW = 10000
	st.MinDispatchIntervalS = 0
	st.DriverLimits = map[string]PowerLimits{"bat": lim}
	st.SlotDirective = func(now time.Time) (SlotDirective, bool) {
		return SlotDirective{SlotStart: now, SlotEnd: now.Add(15 * time.Minute), BatteryEnergyWh: -500, Strategy: "arbitrage"}, true
	}
	st.PlanTarget = func(time.Time) (string, float64, string, bool) { return "self_consumption", 0, "self", true }
	out := ComputeDispatch(store, st, caps(map[string]float64{"bat": 15200}), 11040)
	for i := range out {
		out[i].TargetW = math.Round(out[i].TargetW) // the energy path counts real time
	}
	return out
}

// With a chosen 0 a battery at 3 % gets what one at 50 % gets, and an empty
// one gets what one at 5 % gets without the choice.
func TestAChosenZeroFloorUsesTheWholeBattery(t *testing.T) {
	chosen := PowerLimits{SoCMinSet: true}
	discharges := 0
	for _, mode := range []Mode{ModeSelfConsumption, ModePlannerPassiveArbitrage, ModePlannerArbitrage} {
		for _, energy := range []bool{false, true} {
			for _, running := range []float64{0, -2000} {
				got, want := dispatchAtSoC(mode, energy, chosen, running, 0.03), dispatchAtSoC(mode, energy, PowerLimits{}, running, 0.50)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s energy=%v at %.0f W, floor 0, SoC 3 %%: %+v, want %+v as at 50 %%", mode, energy, running, got, want)
				}
				if len(got) == 1 && got[0].TargetW < 0 {
					discharges++
				}
				empty, atFive := dispatchAtSoC(mode, energy, chosen, running, 0), dispatchAtSoC(mode, energy, PowerLimits{}, running, 0.05)
				if !reflect.DeepEqual(empty, atFive) {
					t.Errorf("%s energy=%v at %.0f W, floor 0, empty: %+v, want %+v as at 5 %%", mode, energy, running, empty, atFive)
				}
				for _, tg := range append(empty, dispatchAtSoC(mode, energy, PowerLimits{SoCMin: 0.03}, running, 0.03)...) {
					if tg.TargetW < 0 {
						t.Errorf("%s energy=%v at %.0f W: %+v, want no discharge when empty or at 3 %% nobody chose", mode, energy, running, tg)
					}
				}
			}
		}
	}
	if discharges == 0 {
		t.Fatal("no case discharged: the comparison shows nothing")
	}
}

// Closed loop: the battery covers a 2 kW house from 5.5 % down to its chosen
// floor. It passes 5 %, and stops at the floor within one tick.
func TestAChosenFloorClosedLoop(t *testing.T) {
	for _, floor := range []float64{0, 0.02} {
		st := NewState(0, 50, "ferroamp")
		st.Mode = ModeSelfConsumption
		st.SlewEnabled = true
		st.SlewRateW = 3000
		st.MinDispatchIntervalS = 0
		st.DriverLimits = map[string]PowerLimits{"bat": {SoCMin: floor, SoCMinSet: true}}
		setpoint, soc := -2000.0, 0.055
		const perTick = 2000. * 10 / 3600 / 10000 // 10 kWh, 10 s tick
		for tick := 0; tick < 400; tick++ {
			store := seedStore(2000+setpoint, []struct {
				name          string
				currentW, soc float64
			}{{"bat", setpoint, soc}})
			for _, tg := range ComputeDispatch(store, st, caps(map[string]float64{"bat": 10000}), 11040) {
				setpoint = tg.TargetW
			}
			if soc <= floor && setpoint < 0 {
				t.Fatalf("floor %.2f tick %d: %.0f W at SoC %.4f", floor, tick, setpoint, soc)
			}
			soc = math.Max(0, soc+setpoint*10/3600/10000)
		}
		if soc > floor+1e-9 || soc < floor-1.1*perTick {
			t.Errorf("floor %.2f: ended at SoC %.4f", floor, soc)
		}
	}
}

// Fuse relief keeps the level the owner chose.
func TestFuseReliefReachesAChosenFloor(t *testing.T) {
	run := func(soc float64, lim PowerLimits) float64 {
		store, st, cp := setupPerPhaseSite(3, 230, 13000, 19, 19, 19, soc, 5000)
		base := st.DriverLimits["bat"]
		base.SoCMin, base.SoCMinSet = lim.SoCMin, lim.SoCMinSet
		st.DriverLimits["bat"] = base
		return applyDispatchSafetyPipeline([]DispatchTarget{{Driver: "bat"}}, store, st, cp, 16*230*3, dispatchSafetyOptions{})[0].TargetW
	}
	if got := run(0.03, PowerLimits{SoCMinSet: true}); got >= 0 {
		t.Errorf("floor 0, SoC 3 %%: %.0f W, want a discharge", got)
	}
	if got := run(0, PowerLimits{SoCMinSet: true}); got < 0 {
		t.Errorf("floor 0, empty: ordered %.0f W", got)
	}
	if got := run(0.03, PowerLimits{}); got < 0 {
		t.Errorf("no choice, SoC 3 %%: ordered %.0f W", got)
	}
}

// Beside a chosen 0 the inverter's own minimum is the floor. Without the
// choice Core keeps its 5 % over a lower inverter level.
func TestDeviceMinimumBesideAChosenZero(t *testing.T) {
	for _, tc := range []struct {
		device float64
		chosen bool
		want   float64
	}{
		{0, true, 0}, {0.02, true, 0.02}, {0.12, true, 0.12},
		{0, false, 0.05}, {0.02, false, 0.05}, {0.12, false, 0.12},
	} {
		st, run := importCeilingSiteWithFloor(tc.want+0.004, 0, fp(tc.device))
		lim := st.DriverLimits["bat"]
		lim.SoCMinSet = tc.chosen
		st.DriverLimits["bat"] = lim
		if got := run([]DispatchTarget{{Driver: "bat"}})[0].TargetW; got >= 0 {
			t.Errorf("device %v chosen=%v, just over the floor: %.0f W, want a discharge", tc.device, tc.chosen, got)
		}
		if got, fromDevice := st.SoCFloorInUse("bat"); got != tc.want || !fromDevice {
			t.Errorf("device %v chosen=%v: floor in use %v (device %v), want %v", tc.device, tc.chosen, got, fromDevice, tc.want)
		}
		atFloor, runAt := importCeilingSiteWithFloor(tc.want, 0, fp(tc.device))
		atFloor.DriverLimits["bat"] = lim
		if got := runAt([]DispatchTarget{{Driver: "bat"}})[0].TargetW; got < 0 {
			t.Errorf("device %v chosen=%v, at the floor: ordered %.0f W", tc.device, tc.chosen, got)
		}
	}
}

func TestSharedDischargeCountsEnergyDownToAChosenFloor(t *testing.T) {
	bats := []batteryInfo{
		{driver: "a", capacityWh: 10000, soc: .04, socMinSet: true},
		{driver: "b", capacityWh: 10000, soc: .02, socMinSet: true},
	}
	out := shareByAvailableEnergy(bats, -3000)
	if math.Abs(out[0].TargetW+2000) > 1e-6 || math.Abs(out[1].TargetW+1000) > 1e-6 {
		t.Fatalf("targets=%+v, want 2:1 by the energy left", out)
	}
}
