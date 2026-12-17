package mpc

import (
	"context"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func TestDepartureSlot(t *testing.T) {
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	timeline := func(minutes ...int) []Slot {
		slots, at := make([]Slot, 0, len(minutes)), start
		for _, m := range minutes {
			slots = append(slots, Slot{StartMs: at.UnixMilli(), LenMin: m})
			at = at.Add(time.Duration(m) * time.Minute)
		}
		return slots
	}
	hours, quartersThenHours := timeline(60, 60, 60), timeline(15, 15, 15, 15, 60, 60)
	for _, tc := range []struct {
		name   string
		slots  []Slot
		leaves int // minutes after start
		want   int
	}{
		{"on a slot edge", hours, 120, 1},
		{"inside a later slot: ready by its start", hours, 150, 1},
		{"inside the first slot", hours, 30, 0},
		{"already left", hours, -5, 0},
		{"at the end of the horizon", hours, 180, 2},
		{"past the horizon", hours, 181, 3},
		{"quarters, then hours", quartersThenHours, 120, 4},
		{"first slot cut by a battery goal", timeline(5, 55, 60, 60), 180, 3},
	} {
		if got := departureSlot(tc.slots, start.Add(time.Duration(tc.leaves)*time.Minute)); got != tc.want {
			t.Errorf("%s: slot %d, want %d", tc.name, got, tc.want)
		}
	}
}

// A battery goal due inside the current slot cuts that slot short. The car
// still leaves when it leaves: read with the short slot's length, its
// departure landed past the horizon, and the car charged in the cheap hour
// after it had gone.
func TestBatteryGoalDoesNotMoveTheCarsDeparture(t *testing.T) {
	for _, tc := range []struct {
		name string
		goal time.Duration // after the slot starts; 0 is no goal
	}{{"no goal", 0}, {"goal due in the current slot", 5 * time.Minute}, {"goal due in a later slot", 70 * time.Minute}} {
		svc := plannerTestService(t)
		start := time.Now().UTC().Truncate(time.Hour)
		for i, total := range []float64{300, 260, 220, 40} {
			if err := svc.Store.SavePrices([]state.PricePoint{{Zone: "SE3", SlotTsMs: start.Add(time.Duration(i) * time.Hour).UnixMilli(),
				SlotLenMin: 60, SpotOreKwh: total / 2, TotalOreKwh: total, Source: "test", FetchedAtMs: start.UnixMilli()}}); err != nil {
				t.Fatal(err)
			}
		}
		svc.now = func() time.Time { return start.Add(time.Minute) }
		leaves := start.Add(3 * time.Hour)
		svc.Loadpoints = func() []*LoadpointSpec {
			return []*LoadpointSpec{{ID: "car", CapacityWh: 60000, Levels: 11, SoCMax: 0.6, InitialSoC: 0.5, PluggedIn: true,
				TargetSoC: 0.6, TargetAt: leaves, MaxChargeW: 7360, ChargeEfficiency: 0.9}}
		}
		if tc.goal > 0 {
			svc.SetBatteryGoal(&BatteryGoal{SoC: 0.6, ByMs: start.Add(tc.goal).UnixMilli()})
		}
		plan := svc.Replan(context.Background())
		if plan == nil {
			t.Fatalf("%s: no plan", tc.name)
		}
		var before, after float64
		for _, a := range plan.Actions {
			wh := a.LoadpointW * a.DurationHours()
			if a.SlotStartMs < leaves.UnixMilli() {
				before += wh
			} else {
				after += wh
			}
		}
		// 6 kWh in the car at 90 % is 6,667 Wh from the charger.
		if before < 6600 || after > 1 {
			t.Errorf("%s: %.0f Wh before the car leaves and %.0f Wh after, want all 6,667 Wh before", tc.name, before, after)
		}
	}
}
