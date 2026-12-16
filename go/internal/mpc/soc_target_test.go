package mpc

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// targetDay is eight hours at 100 öre, two of them at 95, with no house
// load, on a 9.6 kWh battery at 20 % in cheap-charge mode, which may charge
// from the grid. Energy in the battery has no use here, so without a target
// it never charges.
func targetDay(target float64, at int) ([]Slot, Params) {
	start := time.Now().Truncate(time.Hour).Add(time.Hour).UnixMilli()
	slots := make([]Slot, 8)
	for i := range slots {
		slots[i] = Slot{StartMs: start + int64(i)*3600000, LenMin: 60, PriceOre: 100, SpotOre: 50,
			Limits: PowerLimits{MaxImportW: 17000, MaxExportW: 17000}}
	}
	slots[2].PriceOre, slots[3].PriceOre = 95, 95
	if at >= 0 {
		slots[at].SoCTarget = target
	}
	p := Params{Mode: ModePassiveArbitrage, CapacityWh: 9600, SoCMin: 0.05, SoCMax: 0.95, InitialSoC: 0.2,
		MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
		SoCLevels: 49, ActionLevels: 21,
		Storages: []StorageAssetSpec{{ID: "b", CapacityWh: 9600, InitialEnergyWh: 1920, MinEnergyWh: 480,
			MaxEnergyWh: 9120, MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95}}}
	return slots, p
}

func TestCoreDPChargesInTheCheapestHoursToReachATarget(t *testing.T) {
	free, p := targetDay(0, -1)
	plan := Optimize(free, p)
	for i, a := range plan.Actions {
		if a.BatteryW > 1e-6 {
			t.Fatalf("without a target slot %d charges %.0f W", i, a.BatteryW)
		}
	}

	slots, _ := targetDay(0.6, 5)
	plan = Optimize(slots, p)
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatal(err)
	}
	// The DP's 1.9 % SoC grid lands within a step of the target.
	if soc := plan.Actions[5].SoC; soc < 0.6-0.02 {
		t.Fatalf("slot 5 ends at %.3f; want its 0.6 target", soc)
	}
	if short, _ := batteryTargetShortfallWh(slots, plan, p.CapacityWh); short > 0.02*p.CapacityWh {
		t.Fatalf("shortfall %.0f Wh on a target the battery can reach", short)
	}
	cheap, dear := 0.0, 0.0
	for i, a := range plan.Actions[:6] {
		if a.BatteryW <= 0 {
			continue
		}
		if i == 2 || i == 3 {
			cheap += a.BatteryW
		} else {
			dear += a.BatteryW
		}
	}
	// Most of it goes in the cheaper hours. The forward pass reads the
	// policy at the nearest SoC grid point, so its last step may land in a
	// dearer hour, as any Core DP decision may.
	if cheap < 2*dear {
		t.Fatalf("charges %.0f W in the cheaper hours and %.0f W in the dearer ones", cheap, dear)
	}
}

// A target the battery cannot reach in time is planned as far as it can
// go, and the plan reports what is missing.
func TestATargetOutOfReachChargesAllItCanAndReportsTheShortfall(t *testing.T) {
	// At 1 kW, three hours take the battery to about 50 %, not 90 %.
	slots, p := targetDay(0.9, 2)
	p.MaxChargeW, p.Storages[0].MaxChargeW = 1000, 1000
	plan := Optimize(slots, p)
	if err := ValidatePlan(slots, p, &plan); err != nil {
		t.Fatal(err)
	}
	for i, a := range plan.Actions[:3] {
		if a.BatteryW < p.MaxChargeW-1 {
			t.Fatalf("slot %d charges %.0f W towards a target it cannot reach", i, a.BatteryW)
		}
	}
	short, at := batteryTargetShortfallWh(slots, plan, p.CapacityWh)
	if at != 2 || short < 1000 {
		t.Fatalf("shortfall %.0f Wh at slot %d; want the 0.9 target's", short, at)
	}
}

// A target at or under where the battery is changes no plan.
func TestATargetTheBatteryHoldsChangesNothing(t *testing.T) {
	free, p := targetDay(0, -1)
	a := Optimize(free, p)
	for _, target := range []float64{p.SoCMin, 0.01} {
		slots, _ := targetDay(target, 0)
		b := Optimize(slots, p)
		for i := range a.Actions {
			if a.Actions[i].BatteryW != b.Actions[i].BatteryW {
				t.Fatalf("target %.2f: slot %d %.0f W, want %.0f W", target, i, b.Actions[i].BatteryW, a.Actions[i].BatteryW)
			}
		}
	}
}

func TestPlanningSlotsRejectAnUnusableTarget(t *testing.T) {
	for _, target := range []float64{math.NaN(), math.Inf(1), -0.1, 1.1} {
		slots, _ := targetDay(target, 3)
		if err := validatePlanningSlots(slots); err == nil || !strings.Contains(err.Error(), "soc_target") {
			t.Fatalf("target %v: %v", target, err)
		}
	}
}

type targetFeatureTransport struct{ feature bool }

func (c targetFeatureTransport) RoundTrip(ctx context.Context, b []byte) ([]byte, error) {
	features := []string{"champion", "published_prices"}
	if c.feature {
		features = append(features, "storage_energy_targets")
	}
	return json.Marshal(map[string]any{"name": "ftw-solver", "version": "test", "protocol_version": 1, "features": features})
}
func (targetFeatureTransport) Close() error { return nil }

func targetRequest(t *testing.T, feature bool, slots []Slot, p Params) externalRequest {
	t.Helper()
	external := &ExternalOptimizer{cfg: ExternalOptimizerConfig{Timeout: time.Second}, transport: targetFeatureTransport{feature: feature}}
	o := &EnergyplanOptimizer{ExternalOptimizer: external}
	r := external.buildRequest(slots, p)
	if err := o.prepareEnergyplanRequest(context.Background(), &r, slots, p); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEnergyplanRequestCarriesTargetsOnlyWhenSetAndTaken(t *testing.T) {
	free, p := targetDay(0, -1)
	if r := targetRequest(t, true, free, p); r.Storages[0].TargetEnergyWhBySlot != nil || r.Settings.StorageTargetShortfallOreKwh != nil {
		t.Fatalf("request without a target carries one: %+v", r.Storages[0])
	}
	slots, _ := targetDay(0.6, 5)
	if r := targetRequest(t, false, slots, p); r.Storages[0].TargetEnergyWhBySlot != nil {
		t.Fatalf("a worker without the feature got targets: %+v", r.Storages[0])
	}
	r := targetRequest(t, true, slots, p)
	got := r.Storages[0].TargetEnergyWhBySlot
	for i, wh := range got {
		want := 0.0
		if i == 5 {
			want = 0.6 * 9600
		}
		if math.Abs(wh-want) > 1e-6 {
			t.Fatalf("slot %d target %.3f Wh, want %.3f", i, wh, want)
		}
	}
	if r.Settings.StorageTargetShortfallOreKwh == nil || *r.Settings.StorageTargetShortfallOreKwh != batteryTargetPenaltyOre(slots, p) {
		t.Fatalf("penalty %v", r.Settings.StorageTargetShortfallOreKwh)
	}
}

// The penalty outweighs any kWh the horizon prices: ten times the dearest
// import or export, and never under 1000 öre.
func TestBatteryTargetPenaltyOutweighsEveryPrice(t *testing.T) {
	slots, p := targetDay(0.6, 5)
	if got := batteryTargetPenaltyOre(slots, p); got != 1000 {
		t.Fatalf("penalty %.0f at 100 öre, want the 1000 floor", got)
	}
	slots[4].PriceOre = 450
	slots[6].SpotOre = -700
	if got := batteryTargetPenaltyOre(slots, p); got < 10*math.Abs(SlotExportPriceOre(slots[6], p)) || got < 4500 {
		t.Fatalf("penalty %.0f under ten times the dearest price", got)
	}
}

// A kWh that sets a new billed peak costs its demand charge as well, so the
// penalty outweighs that too (review on #2128): an hour at 2000 öre per kW
// makes a kWh worth up to 2100 öre at 100 öre per kWh.
func TestBatteryTargetPenaltyOutweighsADemandCharge(t *testing.T) {
	slots, p := targetDay(0.6, 5)
	hour := DemandHour{StartMs: slots[2].StartMs, EndMs: slots[2].StartMs + 3600000, Weight: 1}
	night := DemandHour{StartMs: slots[3].StartMs, EndMs: slots[3].StartMs + 3600000, Weight: 0.5}
	p.DemandCharges = []DemandCharge{{ID: "peak", PricePerKW: 2000, TopN: 1, Hours: []DemandHour{hour, night}}}
	if got := batteryTargetPenaltyOre(slots, p); got != 10*(100+2000) {
		t.Fatalf("penalty %.0f, want %d", got, 10*(100+2000))
	}
	// The target is reached where a peak would be cheaper than missing it
	// under the old penalty.
	plan := Optimize(slots, p)
	if soc := plan.Actions[5].SoC; soc < 0.6-0.02 {
		t.Fatalf("slot 5 ends at %.3f under its 0.6 target", soc)
	}
}
