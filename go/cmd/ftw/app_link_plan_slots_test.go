package main

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/mpc"
)

// carSlotsPlan charges "easee" two night quarters from the grid, rests a
// quarter, then takes 4 kW of sun the site would have sold.
func carSlotsPlan(start time.Time) mpc.Plan {
	at := func(i int) int64 { return start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli() }
	easee := func(w float64) map[string]float64 { return map[string]float64{"easee": w} }
	return mpc.Plan{GeneratedAtMs: time.Now().UnixMilli(), Actions: []mpc.Action{
		{SlotStartMs: at(0), SlotLenMin: 15, PriceOre: 200, SpotOre: 120, LoadW: 500, GridW: 11500, LoadpointPowerW: easee(11000)},
		{SlotStartMs: at(1), SlotLenMin: 15, PriceOre: 100, SpotOre: 40, LoadW: 500, GridW: 11500, LoadpointPowerW: easee(11000)},
		{SlotStartMs: at(2), SlotLenMin: 15, PriceOre: 100, SpotOre: 40, LoadW: 500, GridW: 500, LoadpointPowerW: easee(0)},
		{SlotStartMs: at(3), SlotLenMin: 15, PriceOre: 100, SpotOre: 40, LoadW: 500, PVW: -6000, GridW: -1500, LoadpointPowerW: easee(4000)},
	}}
}

// chargersFor is the box's chargers with the plan installed, read three
// minutes into its first quarter.
func chargersFor(t *testing.T, mgr *loadpoint.Manager, plan mpc.Plan) ([]appproto.PlanCharger, time.Time) {
	t.Helper()
	svc := &mpc.Service{}
	svc.InstallPlan(plan, mpc.Params{}, "")
	start := time.UnixMilli(plan.Actions[0].SlotStartMs)
	return (&appPlanChargers{planner: svc, mgr: mgr}).PlanChargers(start.Add(3 * time.Minute)), start
}

func plugIn(t *testing.T, mgr *loadpoint.Manager, id string) {
	t.Helper()
	mgr.Observe(id, true, 0, 0, true)
	if st, _ := mgr.State(id); !st.PluggedIn {
		t.Fatalf("%s is not plugged in", id)
	}
}

// A car with a goal and a level the owner set: each planned quarter, what the
// site buys of it, the car's expected level after it, and what the charge
// costs. A charger with no car beside it gets none of it.
func TestThePlanGivesACarWithAGoalItsSlotsCostAndLevel(t *testing.T) {
	mgr := loadpoint.NewManager()
	mgr.Load([]loadpoint.Config{
		{ID: "easee", DriverName: "easee", VehicleCapacityWh: 60000, MaxChargeW: 11000},
		{ID: "garage", DriverName: "zaptec", VehicleCapacityWh: 60000, MaxChargeW: 11000},
	})
	plugIn(t, mgr, "easee")
	if !mgr.SetCurrentSoC("easee", 0.4) {
		t.Fatal("level not set")
	}
	start := time.Now().UTC().Truncate(15 * time.Minute)
	chargers, _ := chargersFor(t, mgr, carSlotsPlan(start))
	if len(chargers) != 2 {
		t.Fatalf("%d chargers", len(chargers))
	}
	easee, garage := chargers[0], chargers[1]
	if easee.ID != "easee" {
		easee, garage = garage, easee
	}

	// 12 minutes of the first quarter still to come: 0.4 + 11 kW × 0.2 h ×
	// 0.9 / 60 kWh, and on from there.
	want := []struct{ w, gridW, soc int64 }{{11000, 11000, 433}, {11000, 11000, 474}, {4000, 0, 489}}
	if len(easee.Slots) != len(want) {
		t.Fatalf("%d slots: %+v", len(easee.Slots), easee.Slots)
	}
	for i, w := range want {
		s := easee.Slots[i]
		if s.W != w.w || s.GridW != w.gridW || s.SocPermille == nil || *s.SocPermille != w.soc || s.DurationMs != 900_000 {
			t.Errorf("slot %d: %+v (level %v), want %d W, %d W bought, level %d", i, s, s.SocPermille, w.w, w.gridW, w.soc)
		}
	}
	if easee.Slots[2].StartMs != start.Add(45*time.Minute).UnixMilli() {
		t.Errorf("the sun quarter starts at %d", easee.Slots[2].StartMs)
	}
	// 2.75 kWh at 200 and at 100 öre, and 1 kWh of sun not sold at 40.
	if easee.CostMinor == nil || *easee.CostMinor != 550+275+40 || easee.TotalWh != 6500 || !easee.SocEstimate {
		t.Fatalf("cost %v, %d Wh, estimate %v", easee.CostMinor, easee.TotalWh, easee.SocEstimate)
	}
	if len(garage.Slots) != 0 || garage.CostMinor != nil || garage.SocEstimate {
		t.Fatalf("a charger without a car got %+v", garage)
	}
}

// A level the box only assumed at plug-in, a visitor's car, and a capacity
// nobody gave all leave the levels out. The plan's power and cost stay, and
// the two grid quarters, now alike, are one run.
func TestThePlanLeavesOutALevelTheBoxDoesNotKnow(t *testing.T) {
	start := time.Now().UTC().Truncate(15 * time.Minute)
	for _, c := range []struct {
		name string
		cfg  loadpoint.Config
		set  func(*loadpoint.Manager)
	}{
		{"assumed at plug-in", loadpoint.Config{ID: "easee", DriverName: "easee", VehicleCapacityWh: 60000}, func(*loadpoint.Manager) {}},
		{"a visitor", loadpoint.Config{ID: "easee", DriverName: "easee", VehicleCapacityWh: 60000}, func(m *loadpoint.Manager) {
			m.SetCurrentSoC("easee", 0.4)
			m.SeedSessionLevel("easee", loadpoint.LevelSeed{})
		}},
		{"no capacity", loadpoint.Config{ID: "easee", DriverName: "easee"}, func(m *loadpoint.Manager) { m.SetCurrentSoC("easee", 0.4) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			mgr := loadpoint.NewManager()
			mgr.Load([]loadpoint.Config{c.cfg})
			plugIn(t, mgr, "easee")
			c.set(mgr)
			chargers, _ := chargersFor(t, mgr, carSlotsPlan(start))
			ch := chargers[0]
			if !runsAre(ch.Slots, start, run{0, 30, 11000, 11000}, run{45, 15, 4000, 0}) || ch.CostMinor == nil || *ch.CostMinor != 865 {
				t.Fatalf("slots %+v, cost %v", ch.Slots, ch.CostMinor)
			}
			for _, s := range ch.Slots {
				if s.SocPermille != nil {
					t.Fatalf("a level the box does not know: %+v", ch.Slots)
				}
			}
			if ch.SocEstimate {
				t.Fatal("an estimate without levels")
			}
		})
	}
}

// With cars, the level is the car's: assumed at plug-in it stays out, and a
// level the owner sets for the car comes in.
func TestThePlanCountsFromTheCarsOwnLevel(t *testing.T) {
	mgr, rt, _ := carsOnEasee(t, nil)
	mgr.ObserveSession("easee", true, 0, 0, true, "easee:EH1", "s1")
	rt.Tick()
	start := time.Now().UTC().Truncate(15 * time.Minute)
	svc := &mpc.Service{}
	svc.InstallPlan(carSlotsPlan(start), mpc.Params{}, "")
	chargers := &appPlanChargers{planner: svc, mgr: mgr, cars: rt}
	now := start.Add(3 * time.Minute)

	if v, ok := rt.Session("easee"); ok && v.Source != "assumed" {
		t.Fatalf("the plug-in level comes from %q", v.Source)
	}
	if ch := chargers.PlanChargers(now)[0]; !runsAre(ch.Slots, start, run{0, 30, 11000, 11000}, run{45, 15, 4000, 0}) || ch.Slots[0].SocPermille != nil {
		t.Fatalf("an assumed level gave levels: %+v", ch.Slots)
	}
	if _, err := rt.SetSessionLevel("easee", 0.4); err != nil {
		t.Fatal(err)
	}
	rt.Tick()
	ch := chargers.PlanChargers(now)[0]
	if len(ch.Slots) != 3 || ch.Slots[0].SocPermille == nil || !ch.SocEstimate {
		t.Fatalf("the car's level gave no levels: %+v", ch.Slots)
	}
	// The car made from the Easee keeps the charger's 76 kWh: 0.4 + 11 kW
	// × 0.2 h × 0.9 / 76 kWh.
	if got, want := *ch.Slots[0].SocPermille, int64(426); got != want {
		t.Fatalf("level after the first quarter %d, want %d", got, want)
	}
}

// run is a charger slot as a test expects it: its start and length in
// minutes from the plan's start, its power and the part of it bought.
type run struct{ fromMin, lenMin, w, gridW int64 }

func runsAre(got []appproto.PlanChargerSlot, start time.Time, want ...run) bool {
	if len(got) != len(want) {
		return false
	}
	for i, w := range want {
		g := got[i]
		if g.StartMs != start.Add(time.Duration(w.fromMin)*time.Minute).UnixMilli() || g.DurationMs != w.lenMin*60_000 || g.W != w.w || g.GridW != w.gridW {
			return false
		}
	}
	return true
}
