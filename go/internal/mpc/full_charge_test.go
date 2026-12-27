package mpc

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// fullChargeService plans 32 hours from midnight on hourly prices, with one
// 10 kWh battery at half charge.
func fullChargeService(t testing.TB, mode Mode, spot func(hour int) float64) (*Service, time.Time) {
	t.Helper()
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, stockholm(t))
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var prices []state.PricePoint
	for i := range 32 * 4 {
		ore := spot(i / 4)
		prices = append(prices, state.PricePoint{Zone: "SE3", SlotTsMs: start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli(), SlotLenMin: 15,
			SpotOreKwh: ore, TotalOreKwh: ore*1.25 + 60, Source: "test", FetchedAtMs: start.UnixMilli()})
	}
	if err := st.SavePrices(prices); err != nil {
		t.Fatal(err)
	}
	svc := New(st, nil, "SE3", Params{Mode: mode, SoCLevels: 101, ActionLevels: 101,
		CapacityWh: 10000, InitialSoC: .5, SoCMin: .1, SoCMax: .95,
		MaxChargeW: 4000, MaxDischargeW: 4000, ChargeEfficiency: .95, DischargeEfficiency: .95})
	svc.Horizon, svc.BaseLoad = 32*time.Hour, 600
	svc.now = func() time.Time { return start.Add(30 * time.Second) }
	tel := telemetry.NewStore()
	soc := .5
	tel.Update("battery", telemetry.DerBattery, 0, &soc, json.RawMessage(`{}`))
	tel.DriverHealthMut("battery").RecordSuccess()
	svc.Tele = tel
	svc.UpdateBatteryFleet([]BatteryFleetMember{{Driver: "battery", CapacityWh: 10000, MaxChargeW: 4000, MaxDischargeW: 4000}}, 10000, 4000, 4000)
	svc.UpdateSiteEconomics(SiteEconomics{FuseMaxW: 11000, Timezone: "Europe/Stockholm"})
	if svc.Replan(context.Background()) == nil {
		t.Fatalf("no plan: %+v", svc.PlanSnapshot())
	}
	return svc, start
}

// Cheap from 02 to 06 and from 25 to 29, dear in the evening.
func twoNights(hour int) float64 {
	switch h := hour % 24; {
	case h >= 2 && h < 6:
		return 20
	case h >= 17 && h < 21:
		return 250
	default:
		return 100
	}
}

func socAt(p *Plan, at time.Time) float64 {
	for _, a := range p.Actions {
		if a.SlotStartMs+int64(a.SlotLenMin)*60000 >= at.UnixMilli() {
			return a.SoC
		}
	}
	return 0
}

func TestFullChargeIsPlannedInTheCheapHoursAndHeld(t *testing.T) {
	svc, start := fullChargeService(t, ModeArbitrage, twoNights)
	peak := 0.0
	for _, a := range svc.Latest().Actions {
		peak = max(peak, a.SoC)
	}
	if peak > .951 {
		t.Fatalf("the plan without a full charge reaches %.2f", peak)
	}
	now := start.Add(30 * time.Second)
	w, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now, now)
	if err != nil {
		t.Fatal(err)
	}
	from, until := time.UnixMilli(w.FromMs), time.UnixMilli(w.UntilMs)
	if h := from.Sub(start).Hours(); h < 3 || h > 14 {
		t.Fatalf("starts at hour %.1f: want after the cheap night hours and before the evening peak", h)
	}
	// It can pay: the last 5 % is sold in the evening peak.
	if w.CostOre < -150 || w.CostOre > 150 {
		t.Fatalf("cost %.0f öre, want a small one either way", w.CostOre)
	}
	svc.SetFullCharge(&w)
	plan := svc.Replan(context.Background())
	if plan == nil {
		t.Fatalf("no plan with a full charge: %+v", svc.PlanSnapshot())
	}
	for at := from; !at.After(until); at = at.Add(15 * time.Minute) {
		if soc := socAt(plan, at); soc < .995 {
			t.Fatalf("%.3f at %s, want full from %s to %s", soc, at, from, until)
		}
	}
	if soc := socAt(plan, start.Add(21*time.Hour)); soc > .5 {
		t.Fatalf("still at %.2f after the evening peak: the hold should be over", soc)
	}
	if b := plan.Bands; len(b) != 1 || b[0].Band.ID != fullChargeBandID || b[0].ShortWh != 0 {
		t.Fatalf("bands %+v, want the full charge, reached", b)
	}
	if len(svc.SocBands(now)) != 0 {
		t.Fatal("the full charge shows up among the owner's bands")
	}
	// Choosing again from that plan must not see its own hold.
	again, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now, now)
	if err != nil || again.FromMs != w.FromMs || math.Abs(again.CostOre-w.CostOre) > 5 {
		t.Fatalf("chose %+v (%v) from a plan with the window, want %+v", again, err, w)
	}
	svc.SetFullCharge(nil)
	for _, a := range svc.Replan(context.Background()).Actions {
		if a.SoC > .951 {
			t.Fatalf("still planned to %.2f after the window was cleared", a.SoC)
		}
	}
}

func TestFullChargeEndsInTimeWhenItCan(t *testing.T) {
	// The second night is much cheaper than the first.
	svc, start := fullChargeService(t, ModeArbitrage, func(hour int) float64 {
		if hour >= 24 {
			return 1
		}
		return 100
	})
	now := start.Add(30 * time.Second)
	free, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now, now)
	if err != nil || time.UnixMilli(free.FromMs).Before(start.Add(24*time.Hour)) {
		t.Fatalf("chose %+v (%v), want the cheap second night", free, err)
	}
	by := start.Add(20 * time.Hour)
	bound, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, by, now)
	if err != nil || bound.UntilMs > by.UnixMilli() {
		t.Fatalf("chose %+v (%v), want it done by hour 20", bound, err)
	}
}

// In passive arbitrage the planner values what is left at the evening's
// price. A late window must not win on that.
func TestFullChargeIsNotPutOffToTheEndOfTheHorizon(t *testing.T) {
	svc, start := fullChargeService(t, ModePassiveArbitrage, twoNights)
	now := start.Add(30 * time.Second)
	w, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now, now)
	if h := time.UnixMilli(w.FromMs).Sub(start).Hours(); err != nil || h < 3 || h > 14 || math.Abs(w.CostOre) > 150 {
		t.Fatalf("starts at hour %.0f for %.0f öre (%v), want it right after the cheap hours", h, w.CostOre, err)
	}
}

func TestFullChargeInSelfConsumptionNeedsSun(t *testing.T) {
	svc, start := fullChargeService(t, ModeSelfConsumption, twoNights)
	now := start.Add(30 * time.Second)
	if w, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now, now); !errors.Is(err, ErrNoFullChargeWindow) {
		t.Fatalf("chose %+v (%v) without sun, want no window", w, err)
	}
}

func TestFullChargeKeepsOutOfAnOwnersBand(t *testing.T) {
	svc, start := fullChargeService(t, ModeArbitrage, twoNights)
	now := start.Add(30 * time.Second)
	band := SocBand{ID: "room", MaxSoC: .6, FromMs: start.Add(2 * time.Hour).UnixMilli(), UntilMs: start.Add(22 * time.Hour).UnixMilli()}
	svc.SetSocBands([]SocBand{band})
	svc.now = func() time.Time { return now }
	w, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now, now)
	if err != nil || svc.FullChargeBlocked(w, now) || w.FromMs < band.UntilMs {
		t.Fatalf("chose %+v (%v), want it after the band", w, err)
	}
	if !svc.FullChargeBlocked(FullChargeWindow{FromMs: band.FromMs, UntilMs: band.UntilMs}, now) {
		t.Fatal("a window inside the band is not blocked")
	}
	// A minimum keeps nothing from the top.
	svc.SetSocBands([]SocBand{{ID: "floor", MinSoC: .4, FromMs: band.FromMs, UntilMs: band.UntilMs}})
	if svc.FullChargeBlocked(FullChargeWindow{FromMs: band.FromMs, UntilMs: band.UntilMs}, now) {
		t.Fatal("blocked by a minimum")
	}
}

func TestOnlyBatteriesInTheWindowGoPastTheirMaximum(t *testing.T) {
	tel := telemetry.NewStore()
	soc := .5
	for _, name := range []string{"a", "b"} {
		tel.Update(name, telemetry.DerBattery, 0, &soc, json.RawMessage(`{}`))
		tel.DriverHealthMut(name).RecordSuccess()
	}
	svc := &Service{Tele: tel, Defaults: Params{SoCMin: .1, SoCMax: .95}}
	svc.UpdateBatteryFleet([]BatteryFleetMember{{Driver: "a", CapacityWh: 10000, SoCMax: .8}, {Driver: "b", CapacityWh: 10000}}, 20000, 0, 0)
	svc.SetFullCharge(&FullChargeWindow{Drivers: []string{"a"}})
	p, ok := svc.onlineFleetParams(svc.Defaults, svc.planningFleetLocked(), 0)
	if !ok || p.Storages[0].MaxEnergyWh != 10000 || p.Storages[1].MaxEnergyWh != 9500 {
		t.Fatalf("storages %+v, want a to 100 %% and b to its 95 %%", p.Storages)
	}
	if svc.BatteryFleet[0].SoCMax != .8 {
		t.Fatal("the owner's maximum was overwritten")
	}
}

// twoStorages is an hour a slot with a, which takes part in the full charge
// in the second and third, and b, which does not.
func twoStorages() ([]Slot, Params, externalRequest) {
	slots, p := eveningDrain(0)
	slots[1].FullCharge, slots[2].FullCharge = true, true
	p.CapacityWh = 65000
	p.Storages = []StorageAssetSpec{
		{ID: "a", CapacityWh: 5000, InitialEnergyWh: 4000, MinEnergyWh: 500, MaxEnergyWh: 5000, FullCharge: true},
		{ID: "b", CapacityWh: 60000, InitialEnergyWh: 12000, MinEnergyWh: 6000, MaxEnergyWh: 57000},
	}
	request := externalRequest{Slots: make([]externalSlot, len(slots))}
	for _, s := range p.Storages {
		request.Storages = append(request.Storages, externalStorage{ID: s.ID, CapacityWh: s.CapacityWh,
			MinEnergyWh: s.MinEnergyWh, MaxEnergyWh: s.MaxEnergyWh})
	}
	return slots, p, request
}

// With another battery on the site, only the one with the setting is asked
// to be full. The other keeps its own floor and has no target.
func TestAFullChargeAsksNothingOfTheOtherBattery(t *testing.T) {
	slots, p, request := twoStorages()
	addStorageMinEnergySchedule(&request, slots, p)
	addStorageEnergyTargets(&request, slots, p)
	a, b := request.Storages[0], request.Storages[1]
	if !slices.Equal(a.MinEnergyWhBySlot[:4], []float64{500, 5000, 5000, 500}) || !slices.Equal(a.TargetEnergyWhBySlot[:4], []float64{0, 5000, 5000, 0}) {
		t.Fatalf("a: floors %v targets %v", a.MinEnergyWhBySlot, a.TargetEnergyWhBySlot)
	}
	for i := range slots {
		if b.MinEnergyWhBySlot[i] != 6000 || b.TargetEnergyWhBySlot[i] != 0 {
			t.Fatalf("slot %d asks b for a floor of %.0f and a target of %.0f", i, b.MinEnergyWhBySlot[i], b.TargetEnergyWhBySlot[i])
		}
	}
	if request.Settings.StorageTargetShortfallOreKwh == nil {
		t.Fatal("no price on falling short")
	}
}

// An owner's floor for the fleet still counts for both beside it.
func TestAFullChargeKeepsTheFleetsFloor(t *testing.T) {
	slots, p, request := twoStorages()
	for i := range slots {
		slots[i].SoCFloor = 0.3
	}
	addStorageMinEnergySchedule(&request, slots, p)
	a, b := request.Storages[0].MinEnergyWhBySlot, request.Storages[1].MinEnergyWhBySlot
	if a[1] != 5000 || a[0] >= 5000 || a[0] <= 500 || b[1] != b[0] || b[0] <= 6000 {
		t.Fatalf("floors a %v b %v", a[:2], b[:2])
	}
}

func TestValidatePlanHoldsTheBatteryInAFullCharge(t *testing.T) {
	for name, tc := range map[string]struct {
		aW, bW float64
		ok     bool
	}{
		"a discharges":          {-1000, 0, false},
		"b discharges, a stays": {0, -1000, true},
		"a charges":             {500, 0, true},
	} {
		slots, p, plan := twoBatteryPlan(tc.aW, tc.bW)
		slots[0].SoCFloor, slots[0].FullCharge = 0, true
		p.Storages[0].FullCharge = true
		p.Storages[1].InitialEnergyWh += 2000
		p.InitialSoC += 2000.0 / p.CapacityWh
		plan.InitialSoC = p.InitialSoC
		plan.Actions[0].SoC += 2000.0 / p.CapacityWh
		plan.Actions[0].StorageEnergyWh["b"] += 2000
		if err := ValidatePlan(slots, p, &plan); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A small battery that needs a kWh gets the next cheap hours whatever a big
// one beside it holds, and the plan's use of the big one counts as load.
func TestAFullChargeIsNotTimedByTheOtherBattery(t *testing.T) {
	svc, start := fullChargeService(t, ModeArbitrage, twoNights)
	now := start.Add(time.Minute)
	alone, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now.Add(20*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	soc := .2
	svc.Tele.Update("big", telemetry.DerBattery, 0, &soc, json.RawMessage(`{}`))
	svc.Tele.DriverHealthMut("big").RecordSuccess()
	svc.BatteryFleet = append(svc.BatteryFleet, BatteryFleetMember{Driver: "big", CapacityWh: 90000, MaxChargeW: 4000, MaxDischargeW: 4000})
	beside, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now.Add(20*time.Hour), now)
	if err != nil || beside.FromMs != alone.FromMs || beside.CostOre != alone.CostOre {
		t.Fatalf("beside a big battery %+v (%v), alone %+v", beside, err, alone)
	}
	// The house and the big one then fill the 11 kW fuse.
	for i := range svc.last.Actions {
		svc.last.Actions[i].StoragePowerW = map[string]float64{"big": 10400}
	}
	if w, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now.Add(20*time.Hour), now); !errors.Is(err, ErrNoFullChargeWindow) {
		t.Fatalf("planned %+v (%v) on a fuse the other battery fills", w, err)
	}
}

// A plan restored after a restart has no slots to choose hours from, so the
// search waits for this run's first plan instead of failing and waiting an
// hour.
func TestNoHoursAreChosenFromARestoredPlan(t *testing.T) {
	svc, start := fullChargeService(t, ModeArbitrage, twoNights)
	if got, want := svc.PlannedUntil(), start.Add(32*time.Hour); !got.Equal(want) {
		t.Fatalf("planned until %s, want %s", got, want)
	}
	svc.fullChargeSlots = nil // as RestoreLast leaves it
	if got := svc.PlannedUntil(); !got.IsZero() {
		t.Fatalf("planned until %s with nothing to choose from", got)
	}
}

func TestApplyFullChargeMarksOnlyWhatTakesPart(t *testing.T) {
	slots, p, _ := twoStorages()
	for i := range slots {
		slots[i].FullCharge = false
	}
	band := SocBand{ID: fullChargeBandID, MinSoC: 1, FromMs: slots[1].StartMs, UntilMs: slots[3].StartMs}
	if _, fleet := applyFullCharge([][]Slot{slots}, slots, p, band); fleet || slots[1].SoCTarget != 0 || !slots[1].FullCharge || !slots[2].FullCharge || slots[3].FullCharge {
		t.Fatalf("fleet band %v, slots %+v", fleet, slots[:4])
	}
	for i := range slots {
		slots[i].FullCharge = false
	}
	p.Storages[0].FullCharge = false // it is offline or calibrating
	if _, fleet := applyFullCharge([][]Slot{slots}, slots, p, band); fleet || slots[1].FullCharge || slots[1].SoCTarget != 0 {
		t.Fatal("held the battery that takes no part")
	}
	p.Storages = p.Storages[:1]
	p.Storages[0].FullCharge = true
	if _, fleet := applyFullCharge([][]Slot{slots}, slots, p, band); !fleet || slots[1].SoCTarget == 0 || slots[1].FullCharge {
		t.Fatal("one battery alone is a band on the fleet")
	}
}

// The bill the search compares counts a peak tariff as it is billed: the
// mean of the highest days, one hour a day, night hours at their weight.
func TestPlannedDemandCost(t *testing.T) {
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	hour := func(h int) int64 { return start.Add(time.Duration(h) * time.Hour).UnixMilli() }
	slots := []Slot{{StartMs: hour(0), LenMin: 60}, {StartMs: hour(1), LenMin: 60}, {StartMs: hour(24), LenMin: 60}}
	plan := Plan{Actions: []Action{{GridW: 4000}, {GridW: 6000}, {GridW: -3000}}}
	charge := DemandCharge{PricePerKW: 100, TopN: 3, AlreadyKW: []float64{5, 1, 2}, Hours: []DemandHour{
		{StartMs: hour(0), EndMs: hour(1), Group: "mon"},
		{StartMs: hour(1), EndMs: hour(2), Group: "mon", Weight: .5},
		{StartMs: hour(24), EndMs: hour(25), Group: "tue"},
	}}
	// Monday peaks at 4 kW: 6 kW at half weight is 3. Top three: 5, 4, 2.
	if got, want := plannedDemandOre([]DemandCharge{charge}, slots, plan), 100*(5.0+4+2)/3; math.Abs(got-want) > 1e-6 {
		t.Fatalf("demand cost %.2f, want %.2f", got, want)
	}
}

func BenchmarkCheapestFullCharge(b *testing.B) {
	svc, start := fullChargeService(b, ModeArbitrage, twoNights)
	now := start.Add(30 * time.Second)
	for b.Loop() {
		if _, err := svc.CheapestFullCharge(context.Background(), []string{"battery"}, 3*time.Hour, now, now); err != nil {
			b.Fatal(err)
		}
	}
}
