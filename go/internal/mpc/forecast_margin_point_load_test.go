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
		a := Action{SlotStartMs: slot.StartMs, SlotLenMin: slot.LenMin, ExecutionStartMs: slot.ExecutionStartMs, LoadW: slot.LoadW, PVW: slot.PVW,
			BatteryW: batteryW[i], GridW: slot.LoadW + slot.PVW + batteryW[i]}
		if len(p.Storages) > 0 {
			a.StoragePowerW, a.StorageEnergyWh, soc = map[string]float64{}, map[string]float64{}, 0
			for _, s := range p.Storages {
				w := batteryW[i] * share[s.ID]
				stored[s.ID] += loadpoint.BatteryEnergyDeltaWh(w, slot.DurationHours(), s.ChargeEfficiency, s.DischargeEfficiency)
				a.StoragePowerW[s.ID], a.StorageEnergyWh[s.ID] = w, stored[s.ID]
				soc += stored[s.ID] / p.CapacityWh
			}
		} else {
			soc += loadpoint.BatteryEnergyDeltaWh(batteryW[i], slot.DurationHours(), p.ChargeEfficiency, p.DischargeEfficiency) / p.CapacityWh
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

// The house draws 1,000 W in every slot rather than the cautious 1,300 W. The
// battery keeps the difference where it was to cover it, and no later charge
// goes past a full battery.
func TestPointLoadReplayKeepsWhatTheHouseDoesNotDraw(t *testing.T) {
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
		// Two hours in, a newer plan has the charge and holds the ceiling.
		{name: "a purchase under the owner's ceiling, past this plan's age", modes: buys, ceiling: .9, batteryW: []float64{-1300, 5000, 300},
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

// A plan that holds on its own load loses its caution for what the point load
// really breaks.
func TestCautionRefusedForWhatThePointLoadBreaks(t *testing.T) {
	refusedTable(t, true, []refusedCase{
		{name: "a planned sale past the export limit", modes: []Mode{ModeArbitrage},
			batteryW: []float64{-3000}, exportW: 1800, want: "violates grid limits"},
		{name: "solar past the export limit",
			generationW: []float64{3000}, batteryW: []float64{0}, exportW: 1800, want: "violates grid limits"},
		// 1 kW holds the export on the plan's own battery level, and 800 W in
		// each hour at the point load. The 300 Wh kept takes the last hour over.
		{name: "solar later in the day a fuller battery cannot take",
			generationW: []float64{0, 6800, 2600}, batteryW: []float64{-1300, 5000, 800}, exportW: 1000, want: "slot 2 grid_w -1100.000 violates grid limits"},
		// Dispatch does not know the owner's ceiling, and this plan can still
		// be the one that runs the second quarter-hour.
		{name: "a charge past the owner's ceiling", modes: []Mode{ModePassiveArbitrage, ModeArbitrage}, lenMin: 15,
			batteryW: []float64{-1300, 5000}, ceiling: .5925, want: "charges over its ceiling"},
	})
}

// A plan that breaks a rule on its own cautious load never gets as far as the
// point load. In a mode that forbids battery export this is what stops a
// planned sale: no valid plan has one.
func TestCautionRefusedForARuleThePlanItselfBreaks(t *testing.T) {
	refusedTable(t, false, []refusedCase{
		{name: "a planned sale where the battery may not sell", modes: []Mode{ModeSelfConsumption, ModePassiveArbitrage},
			batteryW: []float64{-3000}, want: "violates mode"},
		{name: "import past the limit", modes: []Mode{ModePassiveArbitrage, ModeArbitrage},
			batteryW: []float64{2000}, importW: 3100, want: "violates grid limits"},
		{name: "a discharge below the lowest charge level",
			batteryW: []float64{-1300, -1300, -1300, -1300}, want: "inconsistent with replay"},
		{name: "a car the battery may not feed", blocked: true,
			batteryW: []float64{-2500}, carW: []float64{2000}, want: "battery discharge feeds loadpoint car"},
	})
}

// A cautious plan may hold on both loads and still miss a departure that the
// point plan meets.
func TestCautionRefusedForAMissedDeparture(t *testing.T) {
	refusedTable(t, true, []refusedCase{
		{name: "a missed departure", blocked: true, target: .24, departure: true,
			batteryW: []float64{-1300}, carW: []float64{0}, want: "departure shortfall"},
	})
}

type refusedCase struct {
	name                        string
	modes                       []Mode
	lenMin                      int
	generationW, batteryW, carW []float64
	blocked, departure          bool
	importW, exportW, ceiling   float64
	target                      float64
	want                        string
}

// refusedTable runs a cautious plan made for 1,300 W against a 1,000 W house.
// holds says whether the plan passes every rule on its own load.
func refusedTable(t *testing.T, holds bool, cases []refusedCase) {
	for _, tc := range cases {
		modes := tc.modes
		if modes == nil {
			modes = allModes
		}
		for _, mode := range modes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				n := len(tc.batteryW)
				point, p := marginSite(mode, slices.Repeat([]float64{1000}, n), tc.generationW)
				for i := range point {
					if tc.lenMin > 0 {
						point[i].StartMs, point[i].LenMin = 1+int64(i*tc.lenMin)*60000, tc.lenMin
					}
					if tc.importW > 0 {
						point[i].Limits.MaxImportW = tc.importW
					}
					if tc.exportW > 0 {
						point[i].Limits.MaxExportW = tc.exportW
					}
					point[i].SoCCeiling = tc.ceiling
				}
				if tc.carW != nil {
					p.Loadpoint = marginCar(tc.blocked)
					p.Loadpoint.TargetSoC = tc.target
				}
				risk := append([]Slot(nil), point...)
				for i := range risk {
					risk[i].LoadW = 1300
				}
				plan := marginPlan(risk, p, tc.batteryW, tc.carW, nil)
				if err := ValidatePlan(risk, p, &plan); (err == nil) != holds {
					t.Fatalf("the plan holds on its own load = %v, want %v: %v", err == nil, holds, err)
				}
				if holds {
					if err := validateMarginPointLoad(point, risk, p, plan); (err == nil) != tc.departure {
						t.Fatalf("the plan holds at the point load = %v, want %v: %v", err == nil, tc.departure, err)
					}
				}
				choice, err := planWithForecastMargin(context.Background(), point, risk, p,
					func() time.Time { return time.UnixMilli(point[0].ExecutionStart()) },
					func(ctx context.Context, inputs []Slot, p Params) (Plan, []Slot, error) {
						if inputs[0].LoadW == 1300 {
							return plan, inputs, nil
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

// In a planner mode, dispatch leaves the battery at 0 W in a slot planned to
// discharge no more than 50 Wh over the full price slot, so the battery keeps
// all of it. Self-consumption runs no plan: the battery follows the meter there
// too, and keeps only what the house does not draw.
func TestPointLoadReplayKeepsADischargeDispatchDoesNotRun(t *testing.T) {
	planner, follows := []Mode{ModePassiveArbitrage, ModeArbitrage}, []Mode{ModeSelfConsumption}
	for _, tc := range []struct {
		name                string
		modes               []Mode
		pointW, cautiousW   float64
		batteryW, importW   float64
		leftMin             int // of the quarter-hour
		wantBatteryW, gridW float64
	}{
		{name: "47.5 Wh", modes: planner, pointW: 150, cautiousW: 190, batteryW: -190, wantBatteryW: 0, gridW: 150},
		{name: "47.5 Wh", modes: follows, pointW: 150, cautiousW: 190, batteryW: -190, wantBatteryW: -150, gridW: 0},
		{name: "55 Wh", pointW: 150, cautiousW: 220, batteryW: -220, wantBatteryW: -150, gridW: 0},
		{name: "57.5 Wh with a third of the slot left", pointW: 150, cautiousW: 230, batteryW: -230, leftMin: 5, wantBatteryW: -150, gridW: 0},
		{name: "47.5 Wh with a third of the slot left", modes: planner, pointW: 150, cautiousW: 190, batteryW: -190, leftMin: 5, wantBatteryW: 0, gridW: 150},
		{name: "47.5 Wh with a third of the slot left", modes: follows, pointW: 150, cautiousW: 190, batteryW: -190, leftMin: 5, wantBatteryW: -150, gridW: 0},
		{name: "a sale of 47.5 Wh", modes: []Mode{ModeArbitrage}, pointW: 0, cautiousW: 40, batteryW: -190, wantBatteryW: 0, gridW: 0},
		{name: "the import limit needs some of it", modes: planner, pointW: 2100, cautiousW: 2150, batteryW: -190, importW: 2000, wantBatteryW: -100, gridW: 2000},
		{name: "a house that draws more than it", modes: follows, pointW: 2100, cautiousW: 2150, batteryW: -190, importW: 2000, wantBatteryW: -190, gridW: 1910},
	} {
		modes := tc.modes
		if modes == nil {
			modes = allModes
		}
		for _, mode := range modes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				point, p := marginSite(mode, []float64{tc.pointW}, nil)
				point[0].LenMin = 15
				if tc.leftMin > 0 {
					point[0].ExecutionStartMs = point[0].StartMs + int64(15-tc.leftMin)*60000
				}
				if tc.importW > 0 {
					point[0].Limits.MaxImportW = tc.importW
				}
				risk := append([]Slot(nil), point...)
				risk[0].LoadW = tc.cautiousW
				plan := marginPlan(risk, p, []float64{tc.batteryW}, nil, nil)
				if err := ValidatePlan(risk, p, &plan); err != nil {
					t.Fatalf("the cautious plan must hold on its own load: %v", err)
				}
				if err := validateMarginPointLoad(point, risk, p, plan); err != nil {
					t.Fatalf("caution refused: %v", err)
				}
				_, replay := pointLoadReplay(point, risk, p, plan)
				if a := replay.Actions[0]; math.Abs(a.BatteryW-tc.wantBatteryW) > 1e-6 || math.Abs(a.GridW-tc.gridW) > 1e-6 {
					t.Fatalf("battery %.1f W and grid %.1f W, want %.1f and %.1f", a.BatteryW, a.GridW, tc.wantBatteryW, tc.gridW)
				}
			})
		}
	}
}

// Sixteen quarter-hours of 47.5 Wh stay in the battery, which is then full
// before the solar is over. That costs the caution where the plan had room
// for all the solar, and not where it was to spill some anyway. In
// self-consumption the battery runs them for the house and has the room.
func TestPointLoadReplayCarriesWhatSmallDischargesKeep(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		generationW, exportW float64
		spillW               float64 // in the last slot
		refused              bool
	}{
		{"past the export limit", 3190, 1200, 0, true},
		{"room on the grid", 3190, 3100, 0, false},
		{"more of a planned spill", 5340, 2500, 190, false},
	} {
		for _, mode := range allModes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				loadW, generationW, batteryW := slices.Repeat([]float64{150}, 24), make([]float64, 24), slices.Repeat([]float64{-190}, 24)
				for i := 16; i < 24; i++ {
					generationW[i], batteryW[i] = 3190, 2500
				}
				point, p := marginSite(mode, loadW, generationW)
				point[23].PVW = -tc.generationW
				p.InitialSoC = .95 + (16*47.5-8*625)/10000 // the plan ends full
				for i := range point {
					point[i].StartMs, point[i].LenMin, point[i].Limits.MaxExportW = 1+int64(i)*900000, 15, tc.exportW
				}
				risk := append([]Slot(nil), point...)
				for i := range risk {
					if i < 16 {
						risk[i].LoadW = 190
					}
				}
				plan := marginPlan(risk, p, batteryW, nil, nil)
				last := &plan.Actions[23]
				last.PVSpillW, last.GridW = tc.spillW, last.GridW+tc.spillW
				plan.TotalCostOre -= last.CostOre
				last.CostOre = reserveSlotCost(risk[23], p, *last)
				plan.TotalCostOre += last.CostOre
				if err := ValidatePlan(risk, p, &plan); err != nil {
					t.Fatalf("the cautious plan must hold on its own load: %v", err)
				}
				refused := tc.refused && mode != ModeSelfConsumption
				if err := validateMarginPointLoad(point, risk, p, plan); (err != nil) != refused {
					t.Fatalf("refused = %v, want %v: %v", err != nil, refused, err)
				}
			})
		}
	}
}

// A battery over its own top may come down slower than planned while another
// one fills. Each is held to its own top, so the fleet's is not a limit too.
func TestCautionKeptWithABatteryOverItsTop(t *testing.T) {
	for _, tc := range []struct {
		name              string
		highW, highEndsWh float64 // the battery at 98 %, in the first hour
		otherW            float64 // the battery at 70 %, in the second
		refused           string
	}{
		{"it comes down slower than planned", -1800, 9300, 2000, ""},
		{"it stays where it is", 0, 9800, 2000, ""},
		{"the other one goes past its top", -1800, 0, 2100, "storage other worsens operating-bound recovery"},
	} {
		for _, mode := range []Mode{ModePassiveArbitrage, ModeArbitrage} {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				point, p := marginSite(mode, []float64{500, 500}, nil)
				p.CapacityWh, p.InitialSoC, p.SoCMax = 20000, .84, .9
				for _, s := range []StorageAssetSpec{{ID: "high", InitialEnergyWh: 9800}, {ID: "other", InitialEnergyWh: 7000}} {
					s.CapacityWh, s.MinEnergyWh, s.MaxEnergyWh, s.MaxChargeW, s.MaxDischargeW = 10000, 1000, 9000, 3000, 3000
					s.ChargeEfficiency, s.DischargeEfficiency = 1, 1
					p.Storages = append(p.Storages, s)
				}
				risk := append([]Slot(nil), point...)
				for i := range risk {
					risk[i].LoadW = 1800
				}
				plan := marginPlan(risk, p, []float64{tc.highW, tc.otherW}, nil, nil)
				for i, w := range []map[string]float64{{"high": tc.highW, "other": 0}, {"high": 0, "other": tc.otherW}} {
					wh := map[string]float64{"high": 9800 + tc.highW, "other": 7000 + w["other"]}
					a := &plan.Actions[i]
					a.StoragePowerW, a.StorageEnergyWh, a.SoC = w, wh, (wh["high"]+wh["other"])/20000
				}
				err := ValidatePlan(risk, p, &plan)
				if tc.refused != "" {
					if err == nil || !strings.Contains(err.Error(), tc.refused) {
						t.Fatalf("got %v, want %q", err, tc.refused)
					}
					return
				}
				if err != nil {
					t.Fatalf("the plan must hold on its own load: %v", err)
				}
				if err := validateMarginPointLoad(point, risk, p, plan); err != nil {
					t.Fatalf("caution refused: %v", err)
				}
				_, replay := pointLoadReplay(point, risk, p, plan)
				if got := replay.Actions[1].StorageEnergyWh["high"]; math.Abs(got-tc.highEndsWh) > 1e-6 {
					t.Fatalf("the high battery ends at %.0f Wh, want %.0f", got, tc.highEndsWh)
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
