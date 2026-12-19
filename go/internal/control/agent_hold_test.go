package control

import (
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// What an assistant's hold may do that an owner's may not, and the other way
// round (docs/agents.md, Holds).

type bat = struct {
	name          string
	currentW, soc float64
}

// A hold that stays in the house discharges to the house's draw and no
// further, whatever power it asks for.
func TestAHouseOnlyHoldSellsNothing(t *testing.T) {
	for name, c := range map[string]struct {
		gridW, batteryW, holdW float64
		want                   float64
	}{
		"the house draws more than the hold": {3000, 0, -2000, -2000},
		"the house draws less":               {1500, 0, -3000, -1450},
		"the battery already covers it":      {50, -1450, -3000, -1450},
		"the load went away under it":        {-1400, -1500, -3000, -50},
		"solar already goes out":             {-2000, 0, -3000, 0},
		"charging is not its business":       {-2000, 0, 2500, 2500},
		"a pause is a pause":                 {3000, -1000, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			store := seedStore(c.gridW, []bat{{"ferroamp", c.batteryW, 0.5}})
			st := NewState(0, 50, "ferroamp")
			st.Mode = ModeSelfConsumption
			st.SlewRateW = 100_000
			st.SetBatteryManualHold(BatteryManualHold{PowerW: c.holdW, HouseOnly: true, SetBy: "agent:a", ExpiresAt: time.Now().Add(time.Minute)})
			targets := ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 15_200}), 100_000)
			if len(targets) != 1 || math.Abs(targets[0].TargetW-c.want) > 1 {
				t.Errorf("targets %+v, want %.0f W", targets, c.want)
			}
		})
	}
}

// The meter's smoothing trails a load that stops; the newest sample counts.
func TestAHouseOnlyHoldFollowsTheNewestSampleDown(t *testing.T) {
	store := seedStore(0, []bat{{"ferroamp", -3000, 0.5}})
	// The load of 3 kW stopped: the last sample sells it all.
	store.Update("ferroamp", telemetry.DerMeter, -3000, nil, nil)
	st := NewState(0, 50, "ferroamp")
	st.Mode = ModeSelfConsumption
	st.SlewRateW = 500
	st.SetBatteryManualHold(BatteryManualHold{PowerW: -3000, HouseOnly: true, ExpiresAt: time.Now().Add(time.Minute)})
	targets := ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 15_200}), 100_000)
	if len(targets) != 1 || targets[0].TargetW < -1 {
		t.Errorf("targets %+v, want 0 W at once, past the ramp", targets)
	}
}

// A hold ends where it began: the owner's grid target is still theirs.
func TestAHoldKeepsTheOwnersGridTarget(t *testing.T) {
	store := seedStore(500, []bat{{"ferroamp", 0, 0.5}})
	st := NewState(300, 50, "ferroamp")
	st.Mode = ModeSelfConsumption
	st.SlewRateW = 100_000
	now := time.Now()
	st.SetBatteryManualHold(BatteryManualHold{PowerW: 1000, ExpiresAt: now.Add(time.Minute)})
	targets := ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 15_200}), 100_000)
	if len(targets) != 1 || math.Abs(targets[0].TargetW-1000) > 1 {
		t.Fatalf("during the hold: %+v", targets)
	}
	if st.GridTargetW != 300 || st.PI.Setpoint != 300 {
		t.Errorf("grid target %.0f, setpoint %.0f after a hold, want 300", st.GridTargetW, st.PI.Setpoint)
	}
}

func TestAnAgentsHoldNeverReplacesAnothers(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Minute)
	st := NewState(0, 50, "meter")
	if !st.SetBatteryManualHoldIfOwn(BatteryManualHold{PowerW: 1, SetBy: "agent:a", ExpiresAt: later}, now) ||
		!st.SetBatteryManualHoldIfOwn(BatteryManualHold{PowerW: 2, SetBy: "agent:a", ExpiresAt: later}, now) {
		t.Fatal("its own hold")
	}
	if st.SetBatteryManualHoldIfOwn(BatteryManualHold{PowerW: 3, SetBy: "agent:b", ExpiresAt: later}, now) ||
		st.ClearBatteryManualHoldIfOwn("agent:b", now) {
		t.Error("another agent's hold")
	}
	// The owner's always goes in, and then the agent's does not.
	st.SetBatteryManualHold(BatteryManualHold{PowerW: 4, ExpiresAt: later})
	if st.SetBatteryManualHoldIfOwn(BatteryManualHold{PowerW: 5, SetBy: "agent:a", ExpiresAt: later}, now) ||
		st.ClearBatteryManualHoldIfOwn("agent:a", now) || st.ManualHold.PowerW != 4 {
		t.Errorf("over the owner's: %+v", st.ManualHold)
	}
	// One that has run out is nobody's.
	if !st.SetBatteryManualHoldIfOwn(BatteryManualHold{PowerW: -6, SetBy: "agent:a", ExpiresAt: later.Add(time.Hour)}, later) {
		t.Error("after the owner's ran out")
	}
	if !st.ClearBatteryManualHoldIfOwn("agent:a", later) {
		t.Error("clearing its own")
	}

	if !st.SetPVManualHoldIfOwn(PVManualHold{LimitW: 1, SetBy: "agent:a", ExpiresAt: later}, now) ||
		st.SetPVManualHoldIfOwn(PVManualHold{LimitW: 2, SetBy: "agent:b", ExpiresAt: later}, now) ||
		st.ClearPVManualHoldIfOwn("agent:b", now) || !st.ClearPVManualHoldIfOwn("agent:a", now) {
		t.Error("the solar hold keeps other rules")
	}
}

// A hold that only lowers never gives back what the plan or the guard took.
func TestALoweringHoldNeverRaisesTheSolar(t *testing.T) {
	two := map[string]bool{"sungrow": true, "solaredge": true}
	for name, c := range map[string]struct {
		plan  *SlotDirective
		hold  PVManualHold
		wantS float64
		wantE float64
	}{
		"no plan, shared":         {nil, PVManualHold{LimitW: 1000}, 750, 250},
		"more than it makes":      {nil, PVManualHold{LimitW: 8000}, 6000, 2000},
		"off leaves the floor":    {nil, PVManualHold{LimitW: 0}, 2, 2},
		"one inverter":            {nil, PVManualHold{Driver: "sungrow", LimitW: 500}, 500, 0},
		"under the plan's":        {&SlotDirective{PVLimitW: 2000}, PVManualHold{LimitW: 1000}, 750, 250},
		"over the plan's":         {&SlotDirective{PVLimitW: 2000}, PVManualHold{LimitW: 3500}, 1500, 500},
		"one, over the plan's":    {&SlotDirective{PVLimitW: 2000}, PVManualHold{Driver: "sungrow", LimitW: 2900}, 1500, 500},
		"one the box cannot hold": {nil, PVManualHold{Driver: "other", LimitW: 500}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			st := NewState(0, 100, "meter")
			st.SupportsPVCurtail = two
			if c.plan != nil {
				st.SlotDirective = stubSlotDirective(*c.plan)
			}
			store := telemetry.NewStore()
			emitPV(t, store, "sungrow", -3000)
			emitPV(t, store, "solaredge", -1000)
			c.hold.LowerOnly, c.hold.SetBy, c.hold.ExpiresAt = true, "agent:a", time.Now().Add(time.Minute)
			st.SetPVManualHold(c.hold)
			got := findCurtail(ComputePVCurtail(st, store))
			if math.Abs(got["sungrow"]-c.wantS) > 1 || math.Abs(got["solaredge"]-c.wantE) > 1 {
				t.Errorf("caps %v, want %.0f and %.0f", got, c.wantS, c.wantE)
			}
		})
	}
}

// An inverter held at its floor makes nothing to share by; the hold stays on.
func TestALoweringHoldStaysWhenNothingIsMade(t *testing.T) {
	st := NewState(0, 100, "meter")
	st.SupportsPVCurtail = map[string]bool{"sungrow": true}
	store := telemetry.NewStore()
	emitPV(t, store, "sungrow", -3000)
	st.SetPVManualHold(PVManualHold{LimitW: 0, LowerOnly: true, ExpiresAt: time.Now().Add(time.Minute)})
	if got := findCurtail(ComputePVCurtail(st, store)); got["sungrow"] != reactivePVCurtailFloorW {
		t.Fatalf("caps %v", got)
	}
	emitPV(t, store, "sungrow", 0)
	if got := ComputePVCurtail(st, store); len(got) != 0 {
		t.Errorf("released under the hold: %+v", got)
	}
	st.ClearPVManualHold()
	if got := ComputePVCurtail(st, store); len(got) != 1 || got[0].LimitW != 0 {
		t.Errorf("after the hold: %+v, want a release", got)
	}
}

// A faulted or silent inverter takes no limit, and its last reading takes no
// share of it from the one that can be limited.
func TestALoweringHoldSharesOnlyOverInvertersThatTakeIt(t *testing.T) {
	for name, quiet := range map[string]func(*telemetry.Store){
		"faulted": func(s *telemetry.Store) { s.SetDriverDeviceFault("solaredge", true, "fault") },
		"offline": func(s *telemetry.Store) { s.DriverHealthMut("solaredge").Status = telemetry.StatusOffline },
	} {
		t.Run(name, func(t *testing.T) {
			st := NewState(0, 100, "meter")
			st.SupportsPVCurtail = map[string]bool{"sungrow": true, "solaredge": true}
			store := telemetry.NewStore()
			emitPV(t, store, "sungrow", -3000)
			emitPV(t, store, "solaredge", -3000)
			quiet(store)
			st.SetPVManualHold(PVManualHold{LimitW: 2000, LowerOnly: true, ExpiresAt: time.Now().Add(time.Minute)})
			got := findCurtail(ComputePVCurtail(st, store))
			if _, sent := got["solaredge"]; sent || math.Abs(got["sungrow"]-2000) > 1 {
				t.Errorf("caps %v, want 2000 W on sungrow alone", got)
			}
		})
	}
}

// A hold taken in a mode that steers the battery itself leaves nothing for
// peak shaving to clear up days later: the battery goes on with the surplus.
func TestAHoldInAnotherModeIsNotLeftover(t *testing.T) {
	const houseW = -3000.0
	st := NewState(0, 50, "ferroamp")
	st.Mode, st.PeakLimitW, st.SlewRateW, st.MinDispatchIntervalS = ModeSelfConsumption, 5000, 100_000, 0
	batteryW := 0.0
	tick := func() {
		store := seedStore(houseW+batteryW, []bat{{"ferroamp", batteryW, 0.5}})
		for _, target := range ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 15_200}), 100_000) {
			batteryW = target.TargetW
		}
	}
	st.SetBatteryManualHold(BatteryManualHold{PowerW: 2500, SetBy: "agent:a", ExpiresAt: time.Now().Add(time.Minute)})
	tick()
	st.ClearBatteryManualHold()
	for range 30 {
		tick()
	}
	st.Mode = ModePeakShaving
	for range 30 {
		tick()
		if math.Abs(batteryW+houseW) > 100 {
			t.Fatalf("the battery went to %.0f W, want to keep the %.0f W of surplus", batteryW, -houseW)
		}
	}
}

// While the import is under the limit peak shaving rests the battery. A hold
// that ended leaves it at rest, not at the hold's power.
func TestAHoldThatEndedLeavesTheBatteryAtRestInPeakShaving(t *testing.T) {
	for name, c := range map[string]struct {
		holdW, houseW, want float64
	}{
		"it charged":                         {2500, 500, 0},
		"it discharged":                      {-2500, 3000, 0},
		"the peak still needs some of it":    {-2500, 6000, -1000},
		"the surplus still covers all of it": {2500, -4000, 4000},
	} {
		t.Run(name, func(t *testing.T) {
			st := NewState(0, 50, "ferroamp")
			st.Mode, st.PeakLimitW, st.SlewRateW = ModePeakShaving, 5000, 100_000
			st.MinDispatchIntervalS = 0
			batteryW := 0.0
			tick := func() {
				store := seedStore(c.houseW+batteryW, []bat{{"ferroamp", batteryW, 0.5}})
				for _, target := range ComputeDispatch(store, st, caps(map[string]float64{"ferroamp": 15_200}), 100_000) {
					batteryW = target.TargetW
				}
			}
			st.SetBatteryManualHold(BatteryManualHold{PowerW: c.holdW, SetBy: "agent:a", ExpiresAt: time.Now().Add(time.Minute)})
			tick()
			if math.Abs(batteryW-c.holdW) > 1 {
				t.Fatalf("the hold gave %.0f W", batteryW)
			}
			st.ClearBatteryManualHold()
			for range 60 {
				tick()
			}
			if math.Abs(batteryW-c.want) > 100 {
				t.Errorf("the battery stayed at %.0f W, want about %.0f", batteryW, c.want)
			}
		})
	}
}
