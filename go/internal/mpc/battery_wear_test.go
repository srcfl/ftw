package mpc

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"
)

// wearFixture is one cheap hour and one dear hour with the house drawing
// 2 kW in both. Charging at 50 öre and covering the house at 150 öre gains
// 150 − 50/(0.95·0.95) ≈ 94.6 öre per kWh the battery delivers.
func wearFixture(wear float64) ([]Slot, Params) {
	slots := []Slot{
		{StartMs: 0, LenMin: 60, LoadW: 2000, PriceOre: 50, SpotOre: 10},
		{StartMs: 3600000, LenMin: 60, LoadW: 2000, PriceOre: 150, SpotOre: 10},
	}
	p := Params{Mode: ModeArbitrage, CapacityWh: 10000, InitialSoC: .1, SoCMin: .1, SoCMax: .9,
		SoCLevels: 81, ActionLevels: 81, MaxChargeW: 4000, MaxDischargeW: 4000,
		ChargeEfficiency: .95, DischargeEfficiency: .95, BatteryWearOreKwh: wear}
	return slots, p
}

func dischargedKWh(plan Plan) float64 {
	var kwh float64
	for _, a := range plan.Actions {
		if a.BatteryW < 0 {
			kwh += -a.BatteryW * a.DurationHours() / 1000
		}
	}
	return kwh
}

func TestCoreDPBatteryWearSetsTheCycleThreshold(t *testing.T) {
	for _, tc := range []struct {
		wear  float64
		cycle bool
	}{{0, true}, {80, true}, {110, false}} {
		slots, p := wearFixture(tc.wear)
		plan := Optimize(slots, p)
		if err := ValidatePlan(slots, p, &plan); err != nil {
			t.Fatal(err)
		}
		if got := dischargedKWh(plan) > 0.5; got != tc.cycle {
			t.Fatalf("wear %g öre/kWh: cycled=%v (%.2f kWh out), want %v", tc.wear, got, dischargedKWh(plan), tc.cycle)
		}
	}
}

func TestCoreDPBatteryWearLeavesTheReportedCostOnRealPrices(t *testing.T) {
	slots, p := wearFixture(80)
	plan := Optimize(slots, p)
	var grid float64
	for i, a := range plan.Actions {
		grid += SlotGridCostOre(slots[i], a.GridW*a.DurationHours()/1000, p)
	}
	if math.Abs(plan.TotalCostOre-grid) > 1e-6 {
		t.Fatalf("plan cost %.3f includes wear; grid cost is %.3f", plan.TotalCostOre, grid)
	}
}

// The wear applies in every mode, not only in the arbitrage modes the
// minimum spread is limited to. Self-consumption stores midday PV for the
// evening unless the owner prices a cycle above what it saves.
func TestCoreDPBatteryWearAppliesInSelfConsumption(t *testing.T) {
	slots := []Slot{
		{StartMs: 0, LenMin: 60, PVW: -3000, PriceOre: 40, SpotOre: 5},
		{StartMs: 3600000, LenMin: 60, LoadW: 2000, PriceOre: 40, SpotOre: 5},
	}
	p := Params{Mode: ModeSelfConsumption, CapacityWh: 10000, InitialSoC: .1, SoCMin: .1, SoCMax: .9,
		SoCLevels: 81, ActionLevels: 81, MaxChargeW: 4000, MaxDischargeW: 4000,
		ChargeEfficiency: .95, DischargeEfficiency: .95}
	if plan := Optimize(slots, p); dischargedKWh(plan) < 0.5 {
		t.Fatalf("no wear: PV not used in the evening (%.2f kWh out)", dischargedKWh(plan))
	}
	p.BatteryWearOreKwh = 500
	if plan := Optimize(slots, p); dischargedKWh(plan) > 0.01 {
		t.Fatalf("wear 500 öre/kWh: battery still cycled %.2f kWh", dischargedKWh(plan))
	}
}

func TestEnergyplanRequestCarriesBatteryWearOnEveryStorage(t *testing.T) {
	o := &ExternalOptimizer{}
	slots, p := wearFixture(30)
	single := o.buildRequest(slots, p)
	if len(single.Storages) != 1 || single.Storages[0].CycleCostOreKWh != 30 {
		t.Fatalf("single battery: %+v", single.Storages)
	}
	p.Storages = []StorageAssetSpec{
		{ID: "a", CapacityWh: 5000, InitialEnergyWh: 500, MinEnergyWh: 500, MaxEnergyWh: 4500,
			MaxChargeW: 2000, MaxDischargeW: 2000, ChargeEfficiency: .95, DischargeEfficiency: .95},
		{ID: "b", CapacityWh: 5000, InitialEnergyWh: 500, MinEnergyWh: 500, MaxEnergyWh: 4500,
			MaxChargeW: 2000, MaxDischargeW: 2000, ChargeEfficiency: .95, DischargeEfficiency: .95},
	}
	fleet := o.buildRequest(slots, p)
	if len(fleet.Storages) != 2 {
		t.Fatalf("fleet storages: %d", len(fleet.Storages))
	}
	for _, s := range fleet.Storages {
		if s.CycleCostOreKWh != 30 {
			t.Fatalf("storage %s: cycle cost %g", s.ID, s.CycleCostOreKWh)
		}
	}
	raw, err := json.Marshal(fleet.Storages[0])
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["cycle_cost_per_kwh"] != 30.0 {
		t.Fatalf("wire field: %s", raw)
	}
}

func TestNativeEnergyplanBatteryWearSetsTheCycleThreshold(t *testing.T) {
	worker := nativeWorker(t, 500*time.Millisecond)
	t.Cleanup(func() { _ = worker.Close() })
	for _, tc := range []struct {
		wear  float64
		cycle bool
	}{{0, true}, {80, true}, {110, false}} {
		slots, p := wearFixture(tc.wear)
		plan, err := worker.Optimize(context.Background(), slots, p)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidatePlan(slots, p, &plan); err != nil {
			t.Fatal(err)
		}
		if got := dischargedKWh(plan) > 0.5; got != tc.cycle {
			t.Fatalf("Energyplan, wear %g öre/kWh: cycled=%v (%.2f kWh out), want %v", tc.wear, got, dischargedKWh(plan), tc.cycle)
		}
	}
}
