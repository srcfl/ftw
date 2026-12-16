package mpc

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func reserveSlots(n int, loadW, pvW float64) []Slot {
	start := time.Now().Truncate(time.Hour).Add(time.Hour).UnixMilli()
	slots := make([]Slot, n)
	for i := range slots {
		slots[i] = Slot{StartMs: start + int64(i)*3600000, LenMin: 60, PriceOre: 100, SpotOre: 50,
			LoadW: loadW, PVW: pvW, Limits: PowerLimits{MaxImportW: 17000, MaxExportW: 17000}}
	}
	return slots
}

func reserveParams(mode Mode) Params {
	return Params{Mode: mode, CapacityWh: 10000, SoCMin: 0.1, SoCMax: 0.95, InitialSoC: 0.8,
		MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: 0.95, DischargeEfficiency: 0.95,
		SoCLevels: 49, ActionLevels: 21}
}

func TestBackupReserveValidates(t *testing.T) {
	for _, ok := range []BackupReserve{{}, {Kind: BackupReserveOff}, {Kind: BackupReservePercent, Value: 30},
		{Kind: BackupReserveHours, Value: 4}, {Kind: BackupReserveHours, Value: 48}} {
		if err := ok.Validate(); err != nil {
			t.Fatalf("%+v: %v", ok, err)
		}
	}
	for _, bad := range []BackupReserve{{Kind: BackupReservePercent}, {Kind: BackupReservePercent, Value: 101},
		{Kind: BackupReserveHours, Value: -1}, {Kind: BackupReserveHours, Value: 49},
		{Kind: BackupReserveHours, Value: math.NaN()}, {Kind: "days", Value: 1}} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
}

func TestAPercentReserveIsOneFloorInTheBand(t *testing.T) {
	p := reserveParams(ModePassiveArbitrage)
	for pct, want := range map[float64]float64{30: 0.3, 5: 0.1, 100: 0.95} {
		floors := backupReserveFloors(reserveSlots(4, 1000, 0), p, BackupReserve{Kind: BackupReservePercent, Value: pct}, 500)
		for i, f := range floors {
			if math.Abs(f-want) > 1e-12 {
				t.Fatalf("%.0f %%: slot %d floor %.4f, want %.4f", pct, i, f, want)
			}
		}
	}
	if backupReserveFloors(reserveSlots(4, 1000, 0), p, BackupReserve{Kind: BackupReserveOff}, 500) != nil {
		t.Fatal("an off reserve set floors")
	}
}

// An hours reserve holds what the house draws, net of PV, over the hours
// after each slot, by the cautious forecast: a surplus hour counts 0, and
// past the horizon the base load counts with no PV.
func TestAnHoursReserveHoldsTheNextHoursOfNetLoad(t *testing.T) {
	p := reserveParams(ModePassiveArbitrage)
	caution := reserveSlots(4, 1000, 0)
	caution[2].PVW = -1500 // a surplus hour
	floors := backupReserveFloors(caution, p, BackupReserve{Kind: BackupReserveHours, Value: 2}, 400)
	// Slot 0 is followed by slots 1 (1 kWh) and 2 (surplus, 0); slot 2 by
	// slot 3 (1 kWh) and an hour past the horizon at the 400 W base load.
	want := []float64{1000, 1000, 1400, 800}
	for i, f := range floors {
		if w := 0.1 + want[i]/0.95/10000; math.Abs(f-w) > 1e-12 {
			t.Fatalf("slot %d floor %.5f, want %.5f", i, f, w)
		}
	}
	high := backupReserveFloors(caution, p, BackupReserve{Kind: BackupReserveHours, Value: 48}, 5000)
	for i, f := range high {
		if f > p.SoCMax {
			t.Fatalf("slot %d floor %.3f above the band", i, f)
		}
	}
}

// Short of its reserve, the fleet gets a refill target at the slot its
// refill is due, in a mode that may charge from the grid. Self-consumption
// keeps the reserve as a floor only, refilled from PV.
func TestARefillTargetOnlyWhereTheGridMayCharge(t *testing.T) {
	r := BackupReserve{Kind: BackupReservePercent, Value: 50}
	slots := reserveSlots(16, 1000, 0)
	since := time.UnixMilli(slots[0].StartMs).Add(-2 * time.Hour)
	for _, mode := range []Mode{ModePassiveArbitrage, ModeCheapCharge, ModeArbitrage, ModeSelfConsumption} {
		set := append([]Slot(nil), slots...)
		plan := applyBackupReserve([][]Slot{set}, set, reserveParams(mode), r, 500, since)
		if plan == nil || plan.FloorSoC != 0.5 || plan.RefillByMs != since.Add(12*time.Hour).UnixMilli() {
			t.Fatalf("%s: %+v", mode, plan)
		}
		for i, s := range set {
			if s.SoCFloor != 0.5 {
				t.Fatalf("%s: slot %d floor %.2f", mode, i, s.SoCFloor)
			}
			// Due ten hours after the first slot starts: the end of slot 9.
			want := 0.0
			if i == 9 && mode != ModeSelfConsumption {
				want = 0.5
			}
			if s.SoCTarget != want {
				t.Fatalf("%s: slot %d target %.2f, want %.2f", mode, i, s.SoCTarget, want)
			}
		}
	}
	// A refill already late is due now.
	set := append([]Slot(nil), slots...)
	applyBackupReserve([][]Slot{set}, set, reserveParams(ModePassiveArbitrage), r, 500, since.Add(-13*time.Hour))
	if set[0].SoCTarget != 0.5 {
		t.Fatalf("a late refill targets slot 0: %+v", set[0])
	}
	// A fleet at its reserve has no target.
	set = append([]Slot(nil), slots...)
	applyBackupReserve([][]Slot{set}, set, reserveParams(ModePassiveArbitrage), r, 500, time.Time{})
	for i, s := range set {
		if s.SoCTarget != 0 {
			t.Fatalf("slot %d target %.2f without a shortfall", i, s.SoCTarget)
		}
	}
}

// The refill clock starts when the fleet falls under its reserve, keeps its
// start while it stays under, ends once the fleet is back within the
// tolerance, and starts again when the owner changes the reserve.
func TestTheRefillClock(t *testing.T) {
	svc := &Service{}
	svc.SetBackupReserve(BackupReserve{Kind: BackupReservePercent, Value: 50})
	t0 := time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC)
	if got := svc.reserveShortfall(0.497, 0.5, t0); !got.IsZero() {
		t.Fatalf("within the tolerance started the clock at %v", got)
	}
	if got := svc.reserveShortfall(0.3, 0.5, t0); !got.Equal(t0) {
		t.Fatalf("clock %v, want %v", got, t0)
	}
	if got := svc.reserveShortfall(0.35, 0.5, t0.Add(time.Hour)); !got.Equal(t0) {
		t.Fatalf("clock moved to %v while still short", got)
	}
	if got := svc.reserveShortfall(0.5, 0.5, t0.Add(2*time.Hour)); !got.IsZero() {
		t.Fatalf("clock kept %v once refilled", got)
	}
	svc.reserveShortfall(0.3, 0.5, t0)
	svc.SetBackupReserve(BackupReserve{Kind: BackupReservePercent, Value: 60})
	if got := svc.reserveShortfall(0.3, 0.6, t0.Add(3*time.Hour)); !got.Equal(t0.Add(3 * time.Hour)) {
		t.Fatalf("a changed reserve kept the clock at %v", got)
	}
}

// A replan holds the reserve and publishes what it does for it.
func TestReplanHoldsTheBackupReserve(t *testing.T) {
	svc := recoveryTestService(t)
	svc.SetBackupReserve(BackupReserve{Kind: BackupReservePercent, Value: 50})
	svc.Defaults.InitialSoC = 0.3
	plan := svc.Replan(context.Background())
	if plan == nil || plan.Reserve == nil {
		t.Fatalf("plan %+v", plan)
	}
	if plan.Reserve.FloorSoC != 0.5 || plan.Reserve.ShortSinceMs == 0 || plan.Reserve.RefillByMs-plan.Reserve.ShortSinceMs != (12*time.Hour).Milliseconds() {
		t.Fatalf("reserve %+v", plan.Reserve)
	}
	for i, a := range plan.Actions {
		if a.BatteryW < -1e-6 {
			t.Fatalf("slot %d discharges %.0f W under the reserve", i, a.BatteryW)
		}
	}
	svc.Defaults.InitialSoC = 0.8
	plan = svc.Replan(context.Background())
	if plan.Reserve == nil || plan.Reserve.ShortSinceMs != 0 {
		t.Fatalf("reserve %+v once the fleet holds it", plan.Reserve)
	}
	for i, a := range plan.Actions {
		if a.SoC < 0.5-1e-6 {
			t.Fatalf("slot %d ends at %.3f under the reserve", i, a.SoC)
		}
	}
	svc.SetBackupReserve(BackupReserve{Kind: BackupReserveOff})
	if plan = svc.Replan(context.Background()); plan.Reserve != nil {
		t.Fatalf("an off reserve published %+v", plan.Reserve)
	}
}

// Dispatch reads the reserve's floor now: the latest plan's, else what the
// reserve holds before any plan.
func TestBackupReserveFloorForDispatch(t *testing.T) {
	svc := &Service{Defaults: reserveParams(ModePassiveArbitrage), BaseLoad: 500}
	if got := svc.BackupReserveFloorSoC(); got != 0 {
		t.Fatalf("no reserve: %.3f", got)
	}
	svc.SetBackupReserve(BackupReserve{Kind: BackupReservePercent, Value: 40})
	if got := svc.BackupReserveFloorSoC(); got != 0.4 {
		t.Fatalf("percent before a plan: %.3f", got)
	}
	svc.SetBackupReserve(BackupReserve{Kind: BackupReserveHours, Value: 4})
	if got, want := svc.BackupReserveFloorSoC(), 0.1+2000/0.95/10000; math.Abs(got-want) > 1e-12 {
		t.Fatalf("hours before a plan: %.4f, want %.4f", got, want)
	}
	svc.InstallPlan(Plan{Reserve: &ReservePlan{Reserve: BackupReserve{Kind: BackupReserveHours, Value: 4}, FloorSoC: 0.33}}, reserveParams(ModePassiveArbitrage), "")
	if got := svc.BackupReserveFloorSoC(); got != 0.33 {
		t.Fatalf("with a plan: %.3f", got)
	}
	svc.SetBackupReserve(BackupReserve{Kind: BackupReservePercent, Value: 60})
	if got := svc.BackupReserveFloorSoC(); got != 0.6 {
		t.Fatalf("a reserve changed since the plan: %.3f", got)
	}
}

// An invalid optional caution value may not cut the valid point plan short
// through the reserve's floors: the floor for that slot counts its load, or
// the base load if higher, with no PV instead (review on #2129).
func TestAnInvalidCautionValueKeepsTheReservesFullPlan(t *testing.T) {
	for _, badSlot := range []int{0, 2} {
		svc := plannerTestService(t)
		start := time.Now().UTC().Truncate(time.Hour)
		svc.now = func() time.Time { return start.Add(5 * time.Minute) }
		svc.SetBackupReserve(BackupReserve{Kind: BackupReserveHours, Value: 2})
		svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
			return ForecastInputs{Load: func(time.Time) float64 { return 1000 },
				Risk: func(_, risk []Slot, _ float64) { risk[badSlot].PVW = math.NaN() }}
		}
		plan := svc.Replan(context.Background())
		svc.reserveCostWG.Wait()
		if plan == nil || len(plan.Actions) != 4 || plan.Reserve == nil {
			t.Fatalf("slot %d: an invalid caution value cut the plan: %+v", badSlot, plan)
		}
		for i, s := range svc.lastSlots {
			if !finite(s.SoCFloor) {
				t.Fatalf("slot %d: floor %v in slot %d", badSlot, s.SoCFloor, i)
			}
		}
	}
}

func TestAnInvalidCautionValueCountsTheLoadWithoutPV(t *testing.T) {
	p := reserveParams(ModePassiveArbitrage)
	caution := reserveSlots(3, 1000, -500)
	caution[1].PVW = math.NaN()
	floors := backupReserveFloors(caution, p, BackupReserve{Kind: BackupReserveHours, Value: 1}, 400)
	if want := 0.1 + 1000/0.95/10000; math.Abs(floors[0]-want) > 1e-12 {
		t.Fatalf("slot 0 floor %.5f, want the 1 kW load with no PV: %.5f", floors[0], want)
	}
	caution[1].LoadW = math.Inf(1)
	floors = backupReserveFloors(caution, p, BackupReserve{Kind: BackupReserveHours, Value: 1}, 400)
	if want := 0.1 + 400/0.95/10000; math.Abs(floors[0]-want) > 1e-12 {
		t.Fatalf("slot 0 floor %.5f, want the base load: %.5f", floors[0], want)
	}
}
