package mpc

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/state"
)

// #2542: a battery that covers the cautious load lost the caution wherever
// the battery may not export, because the replay sold what the house did not
// draw. Dispatch does not: control's TestCautiousCoverLoadSlotSellsNothing.
func TestCautionKeptWhenTheBatteryCoversTheCautiousLoad(t *testing.T) {
	cautionKeptTable(t, nil)
}

func TestNativeCautionKeptWhenTheBatteryCoversTheCautiousLoad(t *testing.T) {
	worker := nativeWorker(t, time.Second)
	t.Cleanup(func() { _ = worker.Close() })
	cautionKeptTable(t, &EnergyplanOptimizer{ExternalOptimizer: worker})
}

func cautionKeptTable(t *testing.T, optimizer PlanOptimizer) {
	for _, mode := range allModes {
		for _, cautiousW := range []float64{1100, 1300, 1600} {
			t.Run(fmt.Sprintf("%s/%g", mode, cautiousW), func(t *testing.T) {
				svc := plannerTestService(t)
				start := time.Now().UTC().Truncate(time.Hour)
				svc.now = func() time.Time { return start.Add(5 * time.Minute) }
				svc.Defaults.Mode, svc.Defaults.SoCLevels, svc.Defaults.ActionLevels = mode, 101, 41
				svc.FuseMaxW, svc.PVForecastSafetyK = 11000, .3
				if optimizer != nil {
					svc.Optimizer = optimizer
				}
				svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
					return ForecastInputs{Load: func(time.Time) float64 { return 1000 },
						Risk: func(_, risk []Slot, _ float64) {
							for i := range risk {
								risk[i].LoadW = cautiousW
							}
						}}
				}
				plan := svc.Replan(context.Background())
				if plan == nil || len(plan.Actions) != 4 || plan.Solver.Fallback {
					t.Fatalf("no full plan: %+v", svc.PlanSnapshot())
				}
				if plan.CautionOff {
					t.Fatalf("caution off: %q", svc.PlanSnapshot().Warnings)
				}
				covers := false
				for i, a := range plan.Actions {
					if a.LoadW != cautiousW || a.GridW != a.LoadW+a.BatteryW {
						t.Fatalf("slot %d is not the cautious plan's: %+v", i, a)
					}
					covers = covers || a.BatteryW < -1000
				}
				if !covers {
					t.Fatal("no slot discharges past the point load; the table does not show the fault")
				}
			})
		}
	}
}

var allModes = []Mode{ModeSelfConsumption, ModePassiveArbitrage, ModeArbitrage}

// marginSite is hourly slots with a 10 kWh battery that starts at 5 kWh,
// holds 1 to 9.5 kWh and loses nothing.
func marginSite(mode Mode, loadW, generationW []float64) ([]Slot, Params) {
	slots := make([]Slot, len(loadW))
	for i := range slots {
		slots[i] = Slot{StartMs: 1 + int64(i)*3600000, LenMin: 60, PriceOre: 100, SpotOre: 50, LoadW: loadW[i],
			Limits: PowerLimits{MaxImportW: 11000, MaxExportW: 11000}}
		if generationW != nil {
			slots[i].PVW = -generationW[i]
		}
	}
	return slots, Params{Mode: mode, CapacityWh: 10000, InitialSoC: .5, SoCMin: .1, SoCMax: .95, SoCLevels: 96, ActionLevels: 61,
		MaxChargeW: 6000, MaxDischargeW: 6000, ChargeEfficiency: 1, DischargeEfficiency: 1}
}

// marginCar charges at 2 kW or not at all.
func marginCar(blocked bool) *LoadpointSpec {
	return &LoadpointSpec{ID: "car", CapacityWh: 50000, InitialSoC: .2, SoCMax: 1, Levels: 51, PluggedIn: true,
		MaxChargeW: 2000, AllowedStepsW: []float64{0, 2000}, ChargeEfficiency: 1, NoBatteryToEV: blocked}
}

// marginPlan is the plan that runs batteryW per slot, split between the
// storages by share, and a car that averages carW.
func marginPlan(slots []Slot, p Params, batteryW, carW []float64, share map[string]float64) Plan {
	plan := Plan{Mode: p.Mode, CapacityWh: p.CapacityWh, InitialSoC: p.InitialSoC, HorizonSlots: len(slots)}
	soc, carSoC := p.InitialSoC, .2
	stored := map[string]float64{}
	for _, s := range p.Storages {
		stored[s.ID] = s.InitialEnergyWh
	}
	for i, slot := range slots {
		a := Action{SlotStartMs: slot.StartMs, SlotLenMin: slot.LenMin, LoadW: slot.LoadW, PVW: slot.PVW,
			BatteryW: batteryW[i], GridW: slot.LoadW + slot.PVW + batteryW[i]}
		if len(p.Storages) > 0 {
			a.StoragePowerW, a.StorageEnergyWh, soc = map[string]float64{}, map[string]float64{}, 0
			for _, s := range p.Storages {
				w := batteryW[i] * share[s.ID]
				stored[s.ID] += loadpoint.BatteryEnergyDeltaWh(w, 1, s.ChargeEfficiency, s.DischargeEfficiency)
				a.StoragePowerW[s.ID], a.StorageEnergyWh[s.ID] = w, stored[s.ID]
				soc += stored[s.ID] / p.CapacityWh
			}
		} else {
			soc += loadpoint.BatteryEnergyDeltaWh(batteryW[i], 1, p.ChargeEfficiency, p.DischargeEfficiency) / p.CapacityWh
		}
		a.SoC = soc
		if carW != nil {
			carSoC += carW[i] / 50000
			a.GridW += carW[i]
			a.LoadpointW, a.LoadpointSoC = carW[i], carSoC
			a.LoadpointPowerW, a.LoadpointSoCByID = map[string]float64{"car": carW[i]}, map[string]float64{"car": carSoC}
			a.LoadpointMaxPowerW = map[string]float64{"car": 0}
			if carW[i] > 0 {
				a.LoadpointMaxPowerW["car"] = 2000
			}
		}
		a.CostOre = reserveSlotCost(slot, p, a)
		plan.TotalCostOre += a.CostOre
		plan.Actions = append(plan.Actions, a)
	}
	return plan
}

// The cautious plan is judged on what dispatch does when the house draws
// 1,000 W in every slot rather than the cautious 1,300 W.
func TestPointLoadReplayRunsTheBatteryAsDispatchDoes(t *testing.T) {
	buys := []Mode{ModePassiveArbitrage, ModeArbitrage}
	for _, tc := range []struct {
		name                        string
		modes                       []Mode
		generationW, batteryW, carW []float64
		blocked                     bool
		exportW, priceOre, ceiling  float64
		wantBatteryW, wantGridW     []float64
	}{
		{name: "the battery keeps what the house does not draw", batteryW: []float64{-1300, -1100, -500},
			wantBatteryW: []float64{-1000, -1000, -500}, wantGridW: []float64{0, 0, 500}},
		{name: "solar meets the point load", generationW: []float64{1000}, batteryW: []float64{-300},
			wantBatteryW: []float64{0}, wantGridW: []float64{0}},
		{name: "solar passes the point load and only solar is sold", generationW: []float64{1200}, batteryW: []float64{-100},
			wantBatteryW: []float64{0}, wantGridW: []float64{-200}},
		{name: "a planned sale keeps its power", modes: []Mode{ModeArbitrage}, batteryW: []float64{-3000},
			wantBatteryW: []float64{-3000}, wantGridW: []float64{-2000}},
		{name: "no export allowed", exportW: 1, batteryW: []float64{-1300},
			wantBatteryW: []float64{-1000}, wantGridW: []float64{0}},
		// The plan ends full. 300 Wh is still in the battery by then, so the
		// last hour's surplus finds that much less room.
		{name: "solar later in the day", generationW: []float64{0, 6800, 2600}, batteryW: []float64{-1300, 5000, 800},
			wantBatteryW: []float64{-1000, 5000, 500}, wantGridW: []float64{0, -800, -1100}},
		{name: "a later purchase at a negative price", modes: buys, priceOre: -20, batteryW: []float64{-1300, 5000, 800},
			wantBatteryW: []float64{-1000, 5000, 500}, wantGridW: []float64{0, 6000, 1500}},
		{name: "a later purchase under a charge ceiling", modes: buys, ceiling: .9, batteryW: []float64{-1300, 5000, 300},
			wantBatteryW: []float64{-1000, 5000, 0}, wantGridW: []float64{0, 6000, 1000}},
		{name: "a car the battery may not feed", blocked: true, batteryW: []float64{-1300}, carW: []float64{2000},
			wantBatteryW: []float64{-1000}, wantGridW: []float64{2000}},
		{name: "a car the battery covers", batteryW: []float64{-3300}, carW: []float64{2000},
			wantBatteryW: []float64{-3000}, wantGridW: []float64{0}},
		{name: "a covered car that also imports", batteryW: []float64{-1300}, carW: []float64{2000},
			wantBatteryW: []float64{-1300}, wantGridW: []float64{1700}},
		{name: "a covered car that is off half the slot", batteryW: []float64{-1300}, carW: []float64{1000},
			wantBatteryW: []float64{-1000}, wantGridW: []float64{1000}},
	} {
		modes := tc.modes
		if modes == nil {
			modes = allModes
		}
		for _, mode := range modes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				n := len(tc.batteryW)
				point, p := marginSite(mode, slices.Repeat([]float64{1000}, n), tc.generationW)
				for i := range point {
					point[i].SoCCeiling = tc.ceiling
					if tc.exportW > 0 {
						point[i].Limits.MaxExportW = tc.exportW
					}
					if tc.priceOre != 0 {
						point[i].PriceOre, point[i].SpotOre = tc.priceOre, tc.priceOre
					}
				}
				if tc.carW != nil {
					p.Loadpoint = marginCar(tc.blocked)
				}
				risk := append([]Slot(nil), point...)
				for i := range risk {
					risk[i].LoadW = 1300
				}
				plan := marginPlan(risk, p, tc.batteryW, tc.carW, nil)
				if err := ValidatePlan(risk, p, &plan); err != nil {
					t.Fatalf("the cautious plan must hold on its own load: %v", err)
				}
				before, _ := json.Marshal(plan)
				if err := validateMarginPointLoad(point, risk, p, plan); err != nil {
					t.Fatalf("caution refused: %v", err)
				}
				_, replay := pointLoadReplay(point, risk, p, plan)
				for i, a := range replay.Actions {
					if math.Abs(a.BatteryW-tc.wantBatteryW[i]) > 1e-6 || math.Abs(a.GridW-tc.wantGridW[i]) > 1e-6 {
						t.Fatalf("slot %d runs battery %.1f W and grid %.1f W, want %.1f and %.1f",
							i, a.BatteryW, a.GridW, tc.wantBatteryW[i], tc.wantGridW[i])
					}
				}
				if after, _ := json.Marshal(plan); string(before) != string(after) {
					t.Fatal("the replay changed the plan")
				}
			})
		}
	}
}

// What the point load really breaks still costs the plan its caution, and so
// does a cautious plan that breaks a rule on its own load.
func TestCautionStillRefusedForRealViolations(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		modes                       []Mode
		generationW, batteryW, carW []float64
		blocked                     bool
		importW, exportW            float64
		target                      float64
		want                        string
	}{
		{name: "a planned sale where the battery may not sell", modes: []Mode{ModeSelfConsumption, ModePassiveArbitrage},
			batteryW: []float64{-3000}, want: "violates mode"},
		{name: "a planned sale past the export limit at the point load", modes: []Mode{ModeArbitrage},
			batteryW: []float64{-3000}, exportW: 1800, want: "violates grid limits"},
		{name: "solar past the export limit at the point load",
			generationW: []float64{3000}, batteryW: []float64{0}, exportW: 1800, want: "violates grid limits"},
		// 1 kW holds the export on the plan's own battery level, and 800 W in
		// each hour at the point load. The 300 Wh kept takes the last hour over.
		{name: "solar later in the day a fuller battery cannot take",
			generationW: []float64{0, 6800, 2600}, batteryW: []float64{-1300, 5000, 800}, exportW: 1000, want: "slot 2 grid_w -1100.000 violates grid limits"},
		{name: "import past the limit on the cautious load", modes: []Mode{ModePassiveArbitrage, ModeArbitrage},
			batteryW: []float64{2000}, importW: 3100, want: "violates grid limits"},
		{name: "a discharge below the lowest charge level",
			batteryW: []float64{-1300, -1300, -1300, -1300}, want: "inconsistent with replay"},
		{name: "a car the battery may not feed", blocked: true,
			batteryW: []float64{-2500}, carW: []float64{2000}, want: "battery discharge feeds loadpoint car"},
		{name: "a missed departure", blocked: true, target: .24,
			batteryW: []float64{-1300}, carW: []float64{0}, want: "departure shortfall"},
	} {
		modes := tc.modes
		if modes == nil {
			modes = allModes
		}
		for _, mode := range modes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				n := len(tc.batteryW)
				point, p := marginSite(mode, slices.Repeat([]float64{1000}, n), tc.generationW)
				for i := range point {
					if tc.importW > 0 {
						point[i].Limits.MaxImportW = tc.importW
					}
					if tc.exportW > 0 {
						point[i].Limits.MaxExportW = tc.exportW
					}
				}
				if tc.carW != nil {
					p.Loadpoint = marginCar(tc.blocked)
					p.Loadpoint.TargetSoC = tc.target
				}
				risk := append([]Slot(nil), point...)
				for i := range risk {
					risk[i].LoadW = 1300
				}
				choice, err := planWithForecastMargin(context.Background(), point, risk, p,
					func() time.Time { return time.UnixMilli(point[0].ExecutionStart()) },
					func(ctx context.Context, inputs []Slot, p Params) (Plan, []Slot, error) {
						if inputs[0].LoadW == 1300 {
							return marginPlan(inputs, p, tc.batteryW, tc.carW, nil), inputs, nil
						}
						return corePlanWithRecovery(ctx, inputs, p)
					})
				if err != nil {
					t.Fatal(err)
				}
				if !choice.withoutCaution || !sameForecast(choice.slots, point) || !strings.Contains(choice.warning, tc.want) {
					t.Fatalf("without caution = %v, warning %q; want the point plan because %q", choice.withoutCaution, choice.warning, tc.want)
				}
			})
		}
	}
}

// Each battery keeps its own share of the discharge the house does not draw,
// and each stops at its own top.
func TestPointLoadReplayWithSeveralStorages(t *testing.T) {
	for _, tc := range []struct {
		name    string
		exportW float64
		refused bool
	}{
		{"room on the grid", 11000, false},
		// The last hour exports 400 W when both batteries take their charge,
		// and 484 W when the small one is full first.
		{"no room on the grid", 450, true},
	} {
		for _, mode := range allModes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				point, p := marginSite(mode, []float64{1000, 1000}, []float64{0, 6300})
				p.CapacityWh, p.InitialSoC = 14000, 7000.0/14000
				p.Storages = []StorageAssetSpec{
					{ID: "large", CapacityWh: 10000, InitialEnergyWh: 5000, MinEnergyWh: 1000, MaxEnergyWh: 9500,
						MaxChargeW: 4000, MaxDischargeW: 4000, ChargeEfficiency: 1, DischargeEfficiency: 1},
					{ID: "small", CapacityWh: 4000, InitialEnergyWh: 2000, MinEnergyWh: 400, MaxEnergyWh: 2600,
						MaxChargeW: 2000, MaxDischargeW: 2000, ChargeEfficiency: .8, DischargeEfficiency: .8},
				}
				for i := range point {
					point[i].Limits.MaxExportW = tc.exportW
				}
				risk := append([]Slot(nil), point...)
				for i := range risk {
					risk[i].LoadW = 1400
				}
				// The small battery draws 437.5 Wh from its cells to give 350 W,
				// then takes 1,225 W and ends 57.5 Wh under its top.
				plan := marginPlan(risk, p, []float64{-1400, 4900}, nil, map[string]float64{"large": .75, "small": .25})
				if err := ValidatePlan(risk, p, &plan); err != nil {
					t.Fatalf("the cautious plan must hold on its own load: %v", err)
				}
				if err := validateMarginPointLoad(point, risk, p, plan); (err != nil) != tc.refused {
					t.Fatalf("refused = %v, want %v: %v", err != nil, tc.refused, err)
				}
				_, replay := pointLoadReplay(point, risk, p, plan)
				// 100 of the 400 W the house does not draw stay in the small
				// battery as 125 Wh, 67.5 more than it later has room for.
				want := []map[string][2]float64{
					{"large": {-750, 4250}, "small": {-250, 1687.5}},
					{"large": {3675, 7925}, "small": {1225 - 67.5/.8, 2600}},
				}
				for i, a := range replay.Actions {
					total := 0.0
					for id, w := range want[i] {
						total += w[0]
						if math.Abs(a.StoragePowerW[id]-w[0]) > 1e-6 || math.Abs(a.StorageEnergyWh[id]-w[1]) > 1e-6 {
							t.Fatalf("slot %d %s runs %.2f W to %.2f Wh, want %.2f W to %.2f Wh",
								i, id, a.StoragePowerW[id], a.StorageEnergyWh[id], w[0], w[1])
						}
					}
					if math.Abs(a.BatteryW-total) > 1e-6 {
						t.Fatalf("slot %d fleet %.2f W, want %.2f", i, a.BatteryW, total)
					}
				}
			})
		}
	}
}

// The bundled worker plans a fleet and a car. The cautious plan keeps its
// caution where the battery may not export.
func TestNativeCautionKeptForAFleetAndACar(t *testing.T) {
	for _, mode := range allModes {
		for _, blocked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/blocked=%v", mode, blocked), func(t *testing.T) {
				worker := nativeWorker(t, time.Second)
				t.Cleanup(func() { _ = worker.Close() })
				point, p := marginSite(mode, []float64{1000, 1000, 1000, 1000, 1000, 1000}, []float64{0, 0, 0, 4000, 4000, 0})
				for i, ore := range []float64{300, 280, 60, 50, 50, 320} {
					point[i].PriceOre, point[i].SpotOre = ore, ore/2
				}
				p.CapacityWh, p.InitialSoC = 20000, .5
				for _, id := range []string{"a", "b"} {
					p.Storages = append(p.Storages, StorageAssetSpec{ID: id, CapacityWh: 10000, InitialEnergyWh: 5000,
						MinEnergyWh: 1000, MaxEnergyWh: 9500, MaxChargeW: 3000, MaxDischargeW: 3000, ChargeEfficiency: .95, DischargeEfficiency: .95})
				}
				p.Loadpoint = marginCar(blocked)
				p.Loadpoint.TargetSoC, p.Loadpoint.TargetSlotIdx = .28, 4
				p.Loadpoints = []*LoadpointSpec{p.Loadpoint}
				risk := append([]Slot(nil), point...)
				for i := range risk {
					risk[i].LoadW = 1400
				}
				choice := cautionChoice(t, point, risk, p, func(ctx context.Context, inputs []Slot, p Params) (Plan, []Slot, error) {
					plan, err := worker.Optimize(ctx, inputs, p)
					return plan, inputs, err
				})
				if a := choice.plan.Actions[0]; a.BatteryW > -1200 || len(a.StoragePowerW) != 2 {
					t.Fatalf("the fleet does not cover the cautious load: %+v", a)
				}
			})
		}
	}
}
