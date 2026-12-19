package mpc

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// gridOnlyOptimizer stands in for the Energyplan worker, which plans a site
// without storage; Core's own planner needs a battery. Without one, every
// slot meets the house from the grid.
type gridOnlyOptimizer struct{}

func (gridOnlyOptimizer) Optimize(ctx context.Context, slots []Slot, p Params) (Plan, error) {
	if p.CapacityWh > 0 {
		return testPrimaryOptimizer{}.Optimize(ctx, slots, p)
	}
	plan := Plan{Mode: p.Mode, HorizonSlots: len(slots),
		Solver: &SolverInfo{Engine: "native", Backend: "grid-only-test", Status: "optimal"}}
	for _, slot := range slots {
		a := Action{SlotStartMs: slot.StartMs, SlotLenMin: slot.LenMin, ExecutionStartMs: slot.ExecutionStartMs,
			PriceOre: slot.PriceOre, SpotOre: slot.SpotOre, LoadW: slot.LoadW, PVW: slot.PVW}
		a.GridW = loadpoint.GridW(slot.LoadW, slot.PVW, 0, 0)
		a.CostOre = reserveSlotCost(slot, p, a)
		plan.TotalCostOre += a.CostOre
		plan.Actions = append(plan.Actions, a)
	}
	return plan, nil
}

func (gridOnlyOptimizer) Close() error { return nil }

// calibrationService is a planner whose primary optimizer is optimizer, or
// the Energyplan worker when FTW_NATIVE_SOLVER names it.
func calibrationService(t *testing.T, optimizer PlanOptimizer) *Service {
	t.Helper()
	svc := plannerTestService(t)
	svc.Tele = telemetry.NewStore()
	svc.Optimizer = optimizer
	return svc
}

// A Pixii calibrates on its own for hours and charges as it likes. The plan
// made before it began held a charge level the battery left long ago, so the
// planner plans the site without it until it is done, and then from the
// level it reports.
func TestReplanLeavesACalibratingBatteryOutUntilItIsDone(t *testing.T) {
	leavesACalibratingBatteryOut(t, func(t *testing.T) PlanOptimizer { return gridOnlyOptimizer{} })
}

// The same with the Energyplan worker that plans real sites.
func TestNativeLeavesACalibratingBatteryOut(t *testing.T) {
	leavesACalibratingBatteryOut(t, func(t *testing.T) PlanOptimizer { return nativeWorker(t, 500*time.Millisecond) })
}

func leavesACalibratingBatteryOut(t *testing.T, optimizer func(*testing.T) PlanOptimizer) {
	for _, fleet := range []bool{false, true} {
		t.Run(map[bool]string{false: "aggregate", true: "fleet"}[fleet], func(t *testing.T) {
			o := optimizer(t)
			defer o.Close()
			svc := calibrationService(t, o)
			if fleet {
				svc.BatteryFleet = []BatteryFleetMember{{Driver: "pixii", CapacityWh: 10000, MaxChargeW: 2000, MaxDischargeW: 2000}}
			}
			setSoC := func(soc float64) {
				svc.Tele.Update("pixii", telemetry.DerBattery, 0, &soc, nil)
				svc.Tele.RecordDriverSuccess("pixii")
			}
			setSoC(.43)
			before := svc.Replan(context.Background())
			if before == nil || before.CapacityWh != 10000 || math.Abs(before.InitialSoC-.43) > 1e-9 {
				t.Fatalf("no plan from 43%%: %+v", svc.PlanSnapshot())
			}

			svc.Tele.SetDriverCalibrating("pixii", true)
			setSoC(.96)
			during := svc.Replan(context.Background())
			snap := svc.PlanSnapshot()
			if during == nil || during == before || snap.Outdated || snap.Error != "" {
				t.Fatalf("calibration kept the old plan: outdated %v, error %q", snap.Outdated, snap.Error)
			}
			if during.CapacityWh != 0 || during.InitialSoC != 0 {
				t.Fatalf("plan counts the calibrating battery: capacity %v Wh, start %v", during.CapacityWh, during.InitialSoC)
			}
			for _, a := range during.Actions {
				if a.BatteryW != 0 || len(a.StoragePowerW) != 0 {
					t.Fatalf("plan moves the calibrating battery at %d: %+v", a.SlotStartMs, a)
				}
			}
			if w := strings.Join(snap.Warnings, " "); !strings.Contains(w, "pixii is calibrating") {
				t.Fatalf("warnings %q do not say the battery is calibrating", snap.Warnings)
			}

			svc.Tele.SetDriverCalibrating("pixii", false)
			setSoC(.80)
			after := svc.Replan(context.Background())
			snap = svc.PlanSnapshot()
			if after == nil || after.CapacityWh != 10000 || math.Abs(after.InitialSoC-.80) > 1e-9 {
				t.Fatalf("plan after the calibration does not start from 80%%: %+v", after)
			}
			if strings.Contains(strings.Join(snap.Warnings, " "), "calibrating") {
				t.Fatalf("warning outlived the calibration: %q", snap.Warnings)
			}
		})
	}
}

// A battery that stops answering mid-calibration is offline. The planner
// waits for it, as for any battery that went quiet.
func TestReplanWaitsForACalibratingBatteryThatWentQuiet(t *testing.T) {
	svc := calibrationService(t, gridOnlyOptimizer{})
	svc.BatteryFleet = []BatteryFleetMember{{Driver: "pixii", CapacityWh: 10000, MaxChargeW: 2000, MaxDischargeW: 2000}}
	soc := .5
	svc.Tele.Update("pixii", telemetry.DerBattery, 0, &soc, nil)
	svc.Tele.RecordDriverSuccess("pixii")
	accepted := svc.Replan(context.Background())
	if accepted == nil {
		t.Fatal("no healthy baseline")
	}
	svc.Tele.SetDriverCalibrating("pixii", true)
	svc.Tele.DriverHealthMut("pixii").SetOffline()
	if got := svc.Replan(context.Background()); got != accepted || !svc.PlanSnapshot().Outdated {
		t.Fatalf("a quiet battery got a new plan: %+v", svc.PlanSnapshot())
	}
}

// With two batteries the one that is not calibrating is planned as before,
// and the plan says which one it leaves out.
func TestReplanPlansTheOtherBatteryWhileOneCalibrates(t *testing.T) {
	svc := calibrationService(t, gridOnlyOptimizer{})
	svc.BatteryFleet = []BatteryFleetMember{
		{Driver: "pixii", CapacityWh: 20000, MaxChargeW: 2000, MaxDischargeW: 2000},
		{Driver: "sungrow", CapacityWh: 10000, MaxChargeW: 2000, MaxDischargeW: 2000},
	}
	for name, soc := range map[string]float64{"pixii": .96, "sungrow": .30} {
		svc.Tele.Update(name, telemetry.DerBattery, 0, &soc, nil)
		svc.Tele.RecordDriverSuccess(name)
	}
	svc.Tele.SetDriverCalibrating("pixii", true)
	plan := svc.Replan(context.Background())
	if plan == nil || plan.CapacityWh != 10000 || math.Abs(plan.InitialSoC-.30) > 1e-9 {
		t.Fatalf("plan is not the Sungrow's alone: %+v", plan)
	}
	if w := strings.Join(svc.PlanSnapshot().Warnings, " "); !strings.Contains(w, "pixii is calibrating") {
		t.Fatalf("warnings %q do not name the calibrating battery", svc.PlanSnapshot().Warnings)
	}
}

// Core's own planner needs a battery. With no Energyplan worker it keeps the
// last plan and says it waits for the calibration, not for a battery that is
// offline.
func TestCorePlannerWaitsForTheCalibrationWithTheLastPlan(t *testing.T) {
	svc := calibrationService(t, nil)
	svc.BatteryFleet = []BatteryFleetMember{{Driver: "pixii", CapacityWh: 10000, MaxChargeW: 2000, MaxDischargeW: 2000}}
	soc := .43
	svc.Tele.Update("pixii", telemetry.DerBattery, 0, &soc, nil)
	svc.Tele.RecordDriverSuccess("pixii")
	accepted := svc.Replan(context.Background())
	if accepted == nil {
		t.Fatal("no healthy baseline")
	}
	svc.Tele.SetDriverCalibrating("pixii", true)
	if got := svc.Replan(context.Background()); got != accepted {
		t.Fatalf("Core's planner replaced the plan: %+v", svc.PlanSnapshot())
	}
	if e := svc.PlanSnapshot().Error; !strings.Contains(e, "pixii to finish calibrating") {
		t.Fatalf("error %q does not say it waits for the calibration", e)
	}
}

// With one battery calibrating and the other offline, the plan waits for the
// offline one as before rather than plan the site without any battery.
func TestReplanWaitsForAnOfflineBatteryWhileAnotherCalibrates(t *testing.T) {
	for _, fleet := range []bool{false, true} {
		t.Run(map[bool]string{false: "aggregate", true: "fleet"}[fleet], func(t *testing.T) {
			svc := calibrationService(t, gridOnlyOptimizer{})
			if fleet {
				svc.BatteryFleet = []BatteryFleetMember{
					{Driver: "pixii", CapacityWh: 20000, MaxChargeW: 2000, MaxDischargeW: 2000},
					{Driver: "sungrow", CapacityWh: 10000, MaxChargeW: 2000, MaxDischargeW: 2000},
				}
			}
			for name, soc := range map[string]float64{"pixii": .43, "sungrow": .30} {
				svc.Tele.Update(name, telemetry.DerBattery, 0, &soc, nil)
				svc.Tele.RecordDriverSuccess(name)
			}
			svc.Tele.DriverHealthMut("sungrow").SetOffline()
			accepted := svc.Replan(context.Background())
			if accepted == nil {
				t.Fatal("no healthy baseline")
			}
			svc.Tele.SetDriverCalibrating("pixii", true)
			if got := svc.Replan(context.Background()); got != accepted || !svc.PlanSnapshot().Outdated {
				t.Fatalf("planned without the offline battery: %+v", svc.PlanSnapshot())
			}
		})
	}
}
