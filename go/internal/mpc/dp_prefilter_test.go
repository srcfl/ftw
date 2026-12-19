package mpc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// prefilterScenarios cover every rule the DP decides once per slot and
// action before its backward pass: the three modes, spill past an export
// limit, import and export limits, hourly import ceilings, and a car that
// is surplus-only or may not take the battery.
func prefilterScenarios() map[string]func() ([]Slot, Params) {
	base := func(mode Mode, soc, act int) ([]Slot, Params) {
		slots := resolutionBenchSlots()
		p := resolutionBenchParams()
		p.Mode, p.SoCLevels, p.ActionLevels = mode, soc, act
		return slots, p
	}
	limited := func(mode Mode) func() ([]Slot, Params) {
		return func() ([]Slot, Params) {
			slots, p := base(mode, 51, 101)
			for i := range slots {
				slots[i].Limits.MaxExportW = 3000
				if i%3 == 0 {
					slots[i].Limits.MaxImportW = 6000
				}
			}
			hourStart := slots[0].StartMs
			for h := 0; h < 49; h++ {
				p.ImportHours = append(p.ImportHours, ImportHour{
					StartMs: hourStart + int64(h)*hourMs,
					EndMs:   hourStart + int64(h+1)*hourMs,
				})
			}
			p.ImportMeanW = 2500
			return slots, p
		}
	}
	car := func(mode Mode, surplusOnly bool) func() ([]Slot, Params) {
		return func() ([]Slot, Params) {
			slots, p := base(mode, 21, 41)
			lp := &LoadpointSpec{
				ID: "garage", CapacityWh: 60000, Levels: 11, SoCMax: 1,
				InitialSoC: 0.35, PluggedIn: true, TargetSoC: 0.80, TargetSlotIdx: 64,
				MaxChargeW: 11000, AllowedStepsW: []float64{0, 4140, 6900, 11000},
				ChargeEfficiency: 0.90, SurplusOnly: surplusOnly, NoBatteryToEV: true,
			}
			p.Loadpoint, p.Loadpoints = lp, []*LoadpointSpec{lp}
			return slots, p
		}
	}
	return map[string]func() ([]Slot, Params){
		"self_consumption_default_grid": func() ([]Slot, Params) { return base(ModeSelfConsumption, 201, 401) },
		"passive_arbitrage":             func() ([]Slot, Params) { return base(ModePassiveArbitrage, 51, 101) },
		"arbitrage":                     func() ([]Slot, Params) { return base(ModeArbitrage, 51, 101) },
		"self_consumption_limits":       limited(ModeSelfConsumption),
		"passive_arbitrage_limits":      limited(ModePassiveArbitrage),
		"arbitrage_limits":              limited(ModeArbitrage),
		"self_consumption_car":          car(ModeSelfConsumption, false),
		"arbitrage_car_surplus_only":    car(ModeArbitrage, true),
	}
}

func planFingerprint(t *testing.T, plan Plan) string {
	t.Helper()
	plan.GeneratedAtMs = 0
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// TestDPPrefilterKeepsPlans pins each scenario's whole plan to what the DP
// published before it decided the slot rules ahead of its backward pass.
func TestDPPrefilterKeepsPlans(t *testing.T) {
	want := map[string]string{
		"self_consumption_default_grid": "ac8c5ea170e4f677",
		"passive_arbitrage":             "7d159e320b667ec5",
		"arbitrage":                     "484236b7f26faf68",
		"self_consumption_limits":       "ff25a3a5d8a7eb88",
		"passive_arbitrage_limits":      "0f85afd1e4e89b70",
		"arbitrage_limits":              "f3e921182c4e5633",
		"self_consumption_car":          "b7c35636433f395d",
		"arbitrage_car_surplus_only":    "5b14ad4f0bc805f1",
	}
	for name, build := range prefilterScenarios() {
		slots, p := build()
		plan := Optimize(slots, p)
		if len(plan.Actions) == 0 {
			t.Fatalf("%s: empty plan", name)
		}
		got := planFingerprint(t, plan)
		if w := want[name]; w != got {
			t.Errorf("%s: plan changed: fingerprint %s, want %s", name, got, w)
		}
	}
}
