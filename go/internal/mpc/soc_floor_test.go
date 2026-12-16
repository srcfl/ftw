package mpc

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
)

// eveningDrain is eight dear evening hours of 2 kW house load on a 9.6 kWh
// battery at 80 %, with a peak at the fifth hour. Self-consumption alone
// would cover the house from the battery down to its 5 % minimum.
func eveningDrain(floor float64) ([]Slot, Params) {
	start := time.Now().Truncate(time.Hour).Add(time.Hour).UnixMilli()
	slots := make([]Slot, 8)
	for i := range slots {
		slots[i] = Slot{StartMs: start + int64(i)*3600000, LenMin: 60, PriceOre: 300, SpotOre: 200, LoadW: 2000,
			Limits: PowerLimits{MaxImportW: 17000, MaxExportW: 17000}, SoCFloor: floor}
	}
	slots[4].PriceOre, slots[4].SpotOre = 600, 500
	p := Params{Mode: ModeSelfConsumption, CapacityWh: 9600, SoCMin: 0.05, SoCMax: 0.95, InitialSoC: 0.8,
		MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
		SoCLevels: 49, ActionLevels: 21,
		Storages: []StorageAssetSpec{{ID: "b", CapacityWh: 9600, InitialEnergyWh: 7680, MinEnergyWh: 480,
			MaxEnergyWh: 9120, MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95}}}
	return slots, p
}

// withInitialSoC moves the fleet's start, keeping the storage in step.
func withInitialSoC(p Params, soc float64) Params {
	p.InitialSoC = soc
	p.Storages = append([]StorageAssetSpec(nil), p.Storages...)
	p.Storages[0].InitialEnergyWh = soc * p.Storages[0].CapacityWh
	return p
}

// holdsFloors fails when a slot ends under its floor and under its start.
func holdsFloors(t *testing.T, slots []Slot, p Params, plan Plan) {
	t.Helper()
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatal(err)
	}
	from := p.InitialSoC
	for i, a := range plan.Actions {
		if floorWorsens(from, a.SoC, slots[i].SoCFloor, 1e-9) {
			t.Fatalf("slot %d goes from %.4f to %.4f under its floor %.4f", i, from, a.SoC, slots[i].SoCFloor)
		}
		from = a.SoC
	}
}

func TestCoreDPStopsDischargeAtTheSlotFloor(t *testing.T) {
	free, p := eveningDrain(0)
	plan := Optimize(free, p)
	if end := plan.Actions[len(plan.Actions)-1].SoC; end > 0.1 {
		t.Fatalf("without a floor the battery ends at %.3f; want it to cover the house", end)
	}
	slots, _ := eveningDrain(0.5)
	plan = Optimize(slots, p)
	holdsFloors(t, slots, p, plan)
	// The action grid's 500 W step is 5.5 % of the pack in an hour: the
	// last discharge that fits lands within one step above the floor.
	if end := plan.Actions[len(plan.Actions)-1].SoC; end < 0.5 || end > 0.555 {
		t.Fatalf("the battery ends at %.3f; want it to stop at its 0.5 floor", end)
	}
}

// A battery under its floor, as after an outage or when the owner has just
// raised it, plans from its real energy: it may charge or hold, and never
// discharges, even through the dearest hour.
func TestCoreDPUnderTheFloorNeverDischarges(t *testing.T) {
	slots, p := eveningDrain(0.5)
	p = withInitialSoC(p, 0.2)
	plan := Optimize(slots, p)
	holdsFloors(t, slots, p, plan)
	for i, a := range plan.Actions {
		if a.BatteryW < -1e-6 {
			t.Fatalf("slot %d discharges %.0f W under the floor", i, a.BatteryW)
		}
	}
}

// A floor that starts later holds from its own slot only: the battery may
// spend energy before it, and a battery under the floor when it begins
// holds there.
func TestCoreDPHoldsALaterFloorFromItsSlot(t *testing.T) {
	slots, p := eveningDrain(0)
	for i := 4; i < len(slots); i++ {
		slots[i].SoCFloor = 0.6
	}
	plan := Optimize(slots, p)
	holdsFloors(t, slots, p, plan)
	if plan.Actions[0].BatteryW >= 0 {
		t.Fatalf("the first hour has no floor and still holds the battery: %+v", plan.Actions[0])
	}
}

// A floor at or under the operating minimum adds nothing: the plan is the
// same as without one.
func TestFloorAtTheOperatingMinimumChangesNothing(t *testing.T) {
	free, p := eveningDrain(0)
	floored, _ := eveningDrain(p.SoCMin)
	a, b := Optimize(free, p), Optimize(floored, p)
	for i := range a.Actions {
		if a.Actions[i].BatteryW != b.Actions[i].BatteryW || a.Actions[i].SoC != b.Actions[i].SoC {
			t.Fatalf("slot %d: %+v, want %+v", i, b.Actions[i], a.Actions[i])
		}
	}
}

func TestValidatePlanRejectsDischargeUnderTheFloor(t *testing.T) {
	free, p := eveningDrain(0)
	plan := Optimize(free, p)
	floored, _ := eveningDrain(0.5)
	err := ValidatePlan(floored, p, &plan)
	if err == nil || !strings.Contains(err.Error(), "under its floor") {
		t.Fatalf("a plan that drains past the floor: %v", err)
	}
	if err := ValidatePlan(free, p, &plan); err != nil {
		t.Fatalf("the same plan without a floor: %v", err)
	}
}

func TestPlanningSlotsRejectAnUnusableFloor(t *testing.T) {
	for _, floor := range []float64{math.NaN(), math.Inf(1), -0.1, 1.1} {
		slots, _ := eveningDrain(floor)
		if err := validatePlanningSlots(slots); err == nil {
			t.Fatalf("floor %v accepted", floor)
		}
	}
	slots, _ := eveningDrain(1)
	if err := validatePlanningSlots(slots); err != nil {
		t.Fatal(err)
	}
}

type floorFeatureTransport struct{ feature, ceiling bool }

func (c floorFeatureTransport) RoundTrip(context.Context, []byte) ([]byte, error) {
	features := []string{"champion", "published_prices"}
	if c.feature {
		features = append(features, "storage_min_energy_schedule")
	}
	if c.ceiling {
		features = append(features, "storage_max_energy_schedule")
	}
	return json.Marshal(map[string]any{"name": "ftw-solver", "version": "test", "protocol_version": 1, "features": features})
}
func (floorFeatureTransport) Close() error { return nil }

func floorRequest(t *testing.T, feature bool, slots []Slot, p Params) (externalRequest, []byte) {
	t.Helper()
	return featureRequest(t, floorFeatureTransport{feature: feature}, slots, p)
}

func featureRequest(t *testing.T, transport floorFeatureTransport, slots []Slot, p Params) (externalRequest, []byte) {
	t.Helper()
	external := &ExternalOptimizer{cfg: ExternalOptimizerConfig{Timeout: time.Second}, transport: transport}
	o := &EnergyplanOptimizer{ExternalOptimizer: external}
	r := external.buildRequest(slots, p)
	if err := o.prepareEnergyplanRequest(context.Background(), &r, slots, p); err != nil {
		t.Fatal(err)
	}
	r.RequestID = "fixed"
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return r, out
}

func TestEnergyplanRequestCarriesFloorsOnlyWhenSetAndTaken(t *testing.T) {
	free, p := eveningDrain(0)
	_, baseline := floorRequest(t, false, free, p)
	if _, got := floorRequest(t, true, free, p); !bytes.Equal(got, baseline) {
		t.Fatalf("request changed without a floor:\n%s\n%s", got, baseline)
	}
	if bytes.Contains(baseline, []byte("min_energy_wh_by_slot")) {
		t.Fatalf("request without a floor carries one: %s", baseline)
	}
	floored, _ := eveningDrain(0.5)
	if _, got := floorRequest(t, false, floored, p); bytes.Contains(got, []byte("min_energy_wh_by_slot")) {
		t.Fatalf("a worker without the feature got floors: %s", got)
	}
	r, _ := floorRequest(t, true, floored, p)
	got := r.Storages[0].MinEnergyWhBySlot
	if len(got) != len(floored) {
		t.Fatalf("floors %v for %d slots", got, len(floored))
	}
	for i, wh := range got {
		if math.Abs(wh-4800) > 1e-6 {
			t.Fatalf("slot %d floor %.3f Wh, want 4800", i, wh)
		}
	}
}

// A slot's ceiling reaches a worker that announces
// storage_max_energy_schedule as each storage's highest energy, and no other
// worker. A request without a ceiling does not change.
func TestEnergyplanRequestCarriesCeilingsOnlyWhenSetAndTaken(t *testing.T) {
	free, p := eveningDrain(0)
	both := floorFeatureTransport{feature: true, ceiling: true}
	_, baseline := floorRequest(t, true, free, p)
	if _, got := featureRequest(t, both, free, p); !bytes.Equal(got, baseline) {
		t.Fatalf("request changed without a ceiling:\n%s\n%s", got, baseline)
	}
	full, _ := eveningDrain(0)
	for i := range full {
		full[i].SoCCeiling = p.SoCMax
	}
	if _, got := featureRequest(t, both, full, p); !bytes.Equal(got, baseline) {
		t.Fatalf("request changed with a ceiling at the maximum:\n%s\n%s", got, baseline)
	}
	capped, _ := eveningDrain(0)
	for i := range capped {
		capped[i].SoCCeiling = 0.5
	}
	if _, got := floorRequest(t, true, capped, p); bytes.Contains(got, []byte("max_energy_wh_by_slot")) {
		t.Fatalf("a worker without the feature got ceilings: %s", got)
	}
	r, _ := featureRequest(t, both, capped, p)
	got := r.Storages[0].MaxEnergyWhBySlot
	if len(got) != len(capped) {
		t.Fatalf("ceilings %v for %d slots", got, len(capped))
	}
	for i, wh := range got {
		if math.Abs(wh-4800) > 1e-6 {
			t.Fatalf("slot %d ceiling %.3f Wh, want 4800", i, wh)
		}
	}
}

// Two batteries share the fleet's ceiling as they share its floor. A slot
// without a ceiling sends each maximum, and a ceiling under the slot's
// floor is sent at the floor, which the worker requires.
func TestTwoBatteriesShareTheFleetCeiling(t *testing.T) {
	slots, p := eveningDrain(0)
	slots[0].SoCCeiling = 0.5
	slots[2].SoCCeiling, slots[2].SoCFloor = 0.4, 0.6
	p.CapacityWh = 15000
	p.Storages = []StorageAssetSpec{
		{ID: "a", CapacityWh: 10000, MinEnergyWh: 1000, MaxEnergyWh: 9000},
		{ID: "b", CapacityWh: 5000, MinEnergyWh: 1000, MaxEnergyWh: 5000},
	}
	request := externalRequest{Slots: make([]externalSlot, len(slots))}
	for _, s := range p.Storages {
		request.Storages = append(request.Storages, externalStorage{ID: s.ID, CapacityWh: s.CapacityWh,
			MinEnergyWh: s.MinEnergyWh, MaxEnergyWh: s.MaxEnergyWh})
	}
	addStorageMinEnergySchedule(&request, slots, p)
	addStorageMaxEnergySchedule(&request, slots, p)
	a, b := request.Storages[0].MaxEnergyWhBySlot, request.Storages[1].MaxEnergyWhBySlot
	if math.Abs(a[0]+b[0]-7500) > 1e-6 || math.Abs(a[0]-(1000+8000*5500.0/12000)) > 1e-6 {
		t.Fatalf("slot 0 ceilings %.1f + %.1f, want 7500 Wh shared by room", a[0], b[0])
	}
	if a[1] != 9000 || b[1] != 5000 {
		t.Fatalf("a slot without a ceiling gives %.1f and %.1f, want each maximum", a[1], b[1])
	}
	floorA, floorB := request.Storages[0].MinEnergyWhBySlot[2], request.Storages[1].MinEnergyWhBySlot[2]
	if a[2] != floorA || b[2] != floorB {
		t.Fatalf("a ceiling under the floor gives %.1f and %.1f, want the floors %.1f and %.1f", a[2], b[2], floorA, floorB)
	}
}

// Two batteries share the fleet's floor in proportion to their room between
// their own minimum and maximum: the shares add up to the fleet floor and
// none passes its maximum.
func TestTwoBatteriesShareTheFleetFloor(t *testing.T) {
	slots, p := eveningDrain(0)
	slots[0].SoCFloor, slots[1].SoCFloor, slots[2].SoCFloor = 0.5, 1, 0.01
	p.CapacityWh = 15000
	p.Storages = []StorageAssetSpec{
		{ID: "a", CapacityWh: 10000, MinEnergyWh: 1000, MaxEnergyWh: 9000},
		{ID: "b", CapacityWh: 5000, MinEnergyWh: 1000, MaxEnergyWh: 5000},
	}
	request := externalRequest{Slots: make([]externalSlot, len(slots))}
	for _, s := range p.Storages {
		request.Storages = append(request.Storages, externalStorage{ID: s.ID, CapacityWh: s.CapacityWh,
			MinEnergyWh: s.MinEnergyWh, MaxEnergyWh: s.MaxEnergyWh})
	}
	addStorageMinEnergySchedule(&request, slots, p)
	a, b := request.Storages[0].MinEnergyWhBySlot, request.Storages[1].MinEnergyWhBySlot
	// 7500 Wh is 5500 above the minimums, of 12000 room: 8000 to a, 4000 to b.
	if math.Abs(a[0]-(1000+8000*5500.0/12000)) > 1e-6 || math.Abs(a[0]+b[0]-7500) > 1e-6 {
		t.Fatalf("slot 0 floors %.1f + %.1f, want 7500 Wh shared by room", a[0], b[0])
	}
	if a[1] != 9000 || b[1] != 5000 {
		t.Fatalf("a floor above the fleet's maximum gives %.1f and %.1f, want each maximum", a[1], b[1])
	}
	if a[2] != 1000 || b[2] != 1000 || a[3] != 1000 {
		t.Fatalf("a floor under the minimums gives %.1f, %.1f, %.1f; want each minimum", a[2], b[2], a[3])
	}
}

// twoBatteryPlan replays one hour of 2 kW house load on two storages: a at
// 6 kWh, over its share of a 0.5 fleet floor, and b at 1.2 kWh, under its
// own. The fleet as a whole starts under its floor.
func twoBatteryPlan(aW, bW float64) ([]Slot, Params, Plan) {
	start := time.Now().Truncate(time.Hour).Add(time.Hour).UnixMilli()
	slots := []Slot{{StartMs: start, LenMin: 60, PriceOre: 100, SpotOre: 50, LoadW: 2000,
		Limits: PowerLimits{MaxImportW: 17000, MaxExportW: 17000}, SoCFloor: 0.5}}
	p := Params{Mode: ModeArbitrage, CapacityWh: 15000, SoCMin: 2000.0 / 15000, SoCMax: 14000.0 / 15000,
		InitialSoC: 7200.0 / 15000, MaxChargeW: 10000, MaxDischargeW: 10000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
		SoCLevels: 49, ActionLevels: 21,
		Storages: []StorageAssetSpec{
			{ID: "a", CapacityWh: 10000, InitialEnergyWh: 6000, MinEnergyWh: 1000, MaxEnergyWh: 9000,
				MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95},
			{ID: "b", CapacityWh: 5000, InitialEnergyWh: 1200, MinEnergyWh: 1000, MaxEnergyWh: 5000,
				MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95},
		}}
	a := Action{SlotStartMs: start, SlotLenMin: 60, PriceOre: 100, SpotOre: 50, LoadW: 2000,
		BatteryW: aW + bW, StoragePowerW: map[string]float64{"a": aW, "b": bW}, StorageEnergyWh: map[string]float64{}}
	total := 0.0
	for _, s := range p.Storages {
		e := s.InitialEnergyWh + loadpoint.BatteryEnergyDeltaWh(a.StoragePowerW[s.ID], 1, s.ChargeEfficiency, s.DischargeEfficiency)
		a.StorageEnergyWh[s.ID] = e
		total += e
	}
	a.SoC = total / p.CapacityWh
	a.GridW = loadpoint.GridW(a.LoadW, a.PVW, a.BatteryW, 0)
	a.CostOre = reserveSlotCost(slots[0], p, a)
	plan := Plan{Mode: p.Mode, HorizonSlots: 1, CapacityWh: p.CapacityWh, InitialSoC: p.InitialSoC,
		Actions: []Action{a}, TotalCostOre: a.CostOre}
	return slots, p, plan
}

// With a trajectory per battery, each battery holds its own share: a may
// spend down to its share while b, under its own, holds, though the fleet
// starts under its floor. Neither may discharge under its share.
func TestValidatePlanHoldsEachBatteryToItsShare(t *testing.T) {
	// a's share is 1000 + 8000*5500/12000, 4666.7 Wh: 1 kW for an hour
	// leaves it 4947 Wh.
	slots, p, plan := twoBatteryPlan(-1000, 0)
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatalf("a over its share discharging to it: %v", err)
	}
	slots, p, plan = twoBatteryPlan(-2000, 0)
	if err := ValidatePlan(slots, p, &plan); err == nil || !strings.Contains(err.Error(), "storage a") {
		t.Fatalf("a discharging under its share: %v", err)
	}
	slots, p, plan = twoBatteryPlan(0, -150)
	if err := ValidatePlan(slots, p, &plan); err == nil || !strings.Contains(err.Error(), "storage b") {
		t.Fatalf("b discharging under its share: %v", err)
	}
	slots, p, plan = twoBatteryPlan(0, 1000)
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatalf("b charging under its share: %v", err)
	}
}

// The ceiling is judged the same way: b may charge up to its share while a,
// over its own, holds, though that takes the fleet over its ceiling. Neither
// may charge over its share, and a ceiling at the fleet's minimum leaves
// neither any room.
func TestValidatePlanHoldsEachBatteryToItsCeiling(t *testing.T) {
	const minimum = 2000.0 / 15000
	// b's share of 0.5 is 1000 + 4000*5500/12000, 2833.3 Wh: 1 kW for an
	// hour takes it to 2150 Wh, 2 kW to 3100 Wh.
	for _, tc := range []struct {
		name        string
		ceiling     float64
		aW, bW      float64
		wantStorage string
	}{
		{"b charging under its share", 0.5, 0, 1000, ""},
		{"b charging over its share", 0.5, 0, 2000, "storage b"},
		{"a charging from over its share", 0.5, 1000, 0, "storage a"},
		{"b charging with the ceiling at the minimum", minimum, 0, 1000, "storage b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slots, p, plan := twoBatteryPlan(tc.aW, tc.bW)
			slots[0].SoCFloor, slots[0].SoCCeiling = 0, tc.ceiling
			err := ValidatePlan(slots, p, &plan)
			if tc.wantStorage == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantStorage+" energy") || !strings.Contains(err.Error(), "ceiling") {
				t.Fatalf("got %v, want %s over its ceiling", err, tc.wantStorage)
			}
		})
	}
}
