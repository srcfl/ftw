package mpc

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/state"
)

func TestApplyConsumerLoadsLeavesLiveSlot(t *testing.T) {
	start := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)
	slots := []Slot{
		{StartMs: start.UnixMilli(), LenMin: 60, LoadW: 7000},
		{StartMs: start.Add(time.Hour).UnixMilli(), LenMin: 60, LoadW: 800},
	}
	sauna := consumers.Report{Name: "bastu", Kind: consumers.KindSauna, Windows: []consumers.Window{
		{StartMs: start.UnixMilli(), EndMs: start.Add(90 * time.Minute).UnixMilli(), W: 6000}}}
	added := applyConsumerLoads(slots, []consumers.Report{sauna}, true)
	if slots[0].LoadW != 7000 {
		t.Fatalf("the measured slot was raised to %.0f W", slots[0].LoadW)
	}
	if slots[1].LoadW != 3800 || added[slots[1].StartMs] != 3000 || len(added) != 1 {
		t.Fatalf("next slot = %.0f W, added = %v", slots[1].LoadW, added)
	}
	model := withoutConsumerLoads(slots, added)
	if model[1].LoadW != 800 || slots[1].LoadW != 3800 {
		t.Fatalf("model = %.0f W, planning = %.0f W", model[1].LoadW, slots[1].LoadW)
	}
}

// saunaRig is a site on a winter evening with a measured sauna (a Shelly on
// its heater) and a NIBE heat pump that reports its power, both through the
// one consumers path the box wires in main.go.
type saunaRig struct {
	now     time.Time
	readW   map[string]float64
	store   *consumers.Store
	tracker *consumers.Tracker
	svc     *Service
}

func newSaunaRig(t *testing.T) *saunaRig {
	t.Helper()
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(10 * 24 * time.Hour)
	r := &saunaRig{now: midnight.Add(17 * time.Hour), readW: map[string]float64{}}
	r.store = consumers.NewStore()
	r.tracker = consumers.NewTracker(r.store, func(driver, metric string) (float64, time.Time, bool) {
		w, ok := r.readW[driver+"/"+metric]
		return w, r.now, ok
	})
	r.tracker.SetMeters([]consumers.Meter{
		{Name: "bastu", Kind: consumers.KindSauna, RunMinutes: 90, OnW: 500},
		{Name: "nibe", Kind: consumers.KindHeatPump, PowerMetric: "hp_power_w", OnW: 300},
	})
	r.svc = endValueService(t, r.now, hourPrices(midnight, winterDay[:]...))
	r.svc.now = func() time.Time { return r.now }
	r.svc.Load = func(time.Time) float64 { return 900 }
	r.svc.ConsumerReports = r.store.Reports
	return r
}

func (r *saunaRig) plan(t *testing.T) *Plan {
	t.Helper()
	r.tracker.Sample(r.now)
	p := r.svc.Replan(context.Background())
	if p == nil || len(p.Actions) < 4 {
		t.Fatal("no plan")
	}
	return p
}

func slotByHour(t *testing.T, p *Plan, hour int) Action {
	t.Helper()
	for _, a := range p.Actions {
		if time.UnixMilli(a.SlotStartMs).UTC().Hour() == hour {
			return a
		}
	}
	t.Fatalf("no slot at %02d:00", hour)
	return Action{}
}

func importWh(p *Plan) float64 {
	var wh float64
	for _, a := range p.Actions {
		if a.GridW > 0 {
			wh += a.GridW * float64(a.SlotLenMin) / 60
		}
	}
	return wh
}

func logPlan(t *testing.T, label string, p *Plan) {
	t.Helper()
	for _, a := range p.Actions[:6] {
		t.Logf("%-12s %02d:00 price %3.0f öre  load %5.0f W (consumers %5.0f)  battery %6.0f W  grid %6.0f W  soc %.2f",
			label, time.UnixMilli(a.SlotStartMs).UTC().Hour(), a.PriceOre, a.LoadW, a.ConsumerLoadW, a.BatteryW, a.GridW, a.SoC)
	}
	t.Logf("%-12s cost %.0f öre, import %.1f kWh", label, p.TotalCostOre, importWh(p)/1000)
}

// The sauna turns on at 17:00 and off again. The plan's load, its battery
// and its grid follow it, and come back when it stops.
func TestSaunaSessionChangesThePlan(t *testing.T) {
	r := newSaunaRig(t)
	r.readW["bastu/"] = 2 // standby
	before := r.plan(t)
	logPlan(t, "sauna off", before)
	if a := slotByHour(t, before, 18); a.ConsumerLoadW != 0 || a.LoadW != 900 {
		t.Fatalf("an idle sauna changed the plan: %+v", a)
	}

	r.readW["bastu/"] = 6000
	on := r.plan(t)
	logPlan(t, "sauna on", on)
	// 17:00–18:30 at 6 kW: the whole of 17:00 and half of 18:00.
	if a := slotByHour(t, on, 17); a.ConsumerLoadW != 6000 || a.LoadW != 6900 {
		t.Fatalf("17:00 = load %.0f W, consumers %.0f W", a.LoadW, a.ConsumerLoadW)
	}
	if a := slotByHour(t, on, 18); a.ConsumerLoadW != 3000 || a.LoadW != 3900 {
		t.Fatalf("18:00 = load %.0f W, consumers %.0f W", a.LoadW, a.ConsumerLoadW)
	}
	if a := slotByHour(t, on, 19); a.ConsumerLoadW != 0 || a.LoadW != 900 {
		t.Fatalf("19:00 = load %.0f W, consumers %.0f W", a.LoadW, a.ConsumerLoadW)
	}
	if a := slotByHour(t, on, 18); a.ForecastLoadW == nil || *a.ForecastLoadW != a.LoadW {
		t.Fatalf("the point forecast the plan used leaves the sauna out: %+v", a.ForecastLoadW)
	}
	if len(on.Consumers) != 1 || on.Consumers[0].Name != "bastu" || !on.Consumers[0].Running {
		t.Fatalf("plan consumers = %+v", on.Consumers)
	}
	// The battery covers more of the 17:00 load, the site imports the
	// rest, and the 9 kWh of sauna cost money.
	b17, o17 := slotByHour(t, before, 17), slotByHour(t, on, 17)
	if o17.BatteryW > b17.BatteryW-IdleGateThresholdW && o17.GridW < b17.GridW+1000 {
		t.Fatalf("17:00 neither discharges nor imports more: battery %.0f→%.0f W, grid %.0f→%.0f W",
			b17.BatteryW, o17.BatteryW, b17.GridW, o17.GridW)
	}
	if on.TotalCostOre <= before.TotalCostOre {
		t.Fatalf("cost %.0f → %.0f öre with a sauna on", before.TotalCostOre, on.TotalCostOre)
	}
	if d := importWh(on) - importWh(before); d < 3000 {
		t.Fatalf("import grew %.0f Wh for 9 kWh of sauna", d)
	}

	// The heater stops; ten minutes later the session ends and the plan is
	// the one without the sauna again.
	r.readW["bastu/"] = 0
	for i := 0; i <= 10; i++ {
		r.tracker.Sample(r.now.Add(time.Duration(i) * time.Minute))
	}
	after := r.plan(t)
	logPlan(t, "sauna done", after)
	for _, a := range after.Actions {
		if a.ConsumerLoadW != 0 {
			t.Fatalf("%02d:00 still plans %.0f W of sauna", time.UnixMilli(a.SlotStartMs).UTC().Hour(), a.ConsumerLoadW)
		}
	}
	if math.Abs(after.TotalCostOre-before.TotalCostOre) > 1 {
		t.Fatalf("cost after = %.0f öre, before = %.0f öre", after.TotalCostOre, before.TotalCostOre)
	}
}

// A heat pump's average draw is in the load model already, so what it says
// it draws raises the forecast to that draw and never adds on top of it.
func TestHeatPumpRaisesTheForecastWithoutCountingTwice(t *testing.T) {
	r := newSaunaRig(t)
	r.readW["nibe/hp_power_w"] = 2400
	// Home Assistant reads the F750 over NibeGW and says a hot-water run
	// comes at 21:00.
	day := r.now.Truncate(24 * time.Hour)
	if _, err := r.store.Announce("nibe", consumers.Announcement{Windows: []consumers.Window{
		{StartMs: day.Add(21 * time.Hour).UnixMilli(), EndMs: day.Add(22 * time.Hour).UnixMilli(), W: 3200}}}, r.now); err != nil {
		t.Fatal(err)
	}
	p := r.plan(t)
	logPlan(t, "heat pump", p)
	if a := slotByHour(t, p, 17); a.LoadW != 2400 || a.ConsumerLoadW != 1500 {
		t.Fatalf("17:00 = load %.0f W, consumers %.0f W; want the 900 W forecast raised to 2.4 kW", a.LoadW, a.ConsumerLoadW)
	}
	if a := slotByHour(t, p, 21); a.LoadW != 3200 {
		t.Fatalf("21:00 = load %.0f W, want the announced 3.2 kW", a.LoadW)
	}
	if a := slotByHour(t, p, 20); a.LoadW != 900 {
		t.Fatalf("20:00 = load %.0f W; the measured run lasts an hour", a.LoadW)
	}
}

// The forecast archive scores the load model, so a sauna the plan knew about
// must not reach it as forecast load, nor as a load Core recovered.
func TestForecastArchiveKeepsTheModelsLoad(t *testing.T) {
	r := newSaunaRig(t)
	var base, planning []Slot
	var recovered []bool
	r.svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
		return ForecastInputs{Load: r.svc.Load, Record: func(b, p []Slot, rec []bool, _ string, _ int64) {
			base, planning, recovered = b, p, rec
		}}
	}
	r.readW["bastu/"] = 6000
	r.plan(t)
	if len(base) < 2 || len(planning) < 2 {
		t.Fatal("nothing recorded")
	}
	for i := range base[:3] {
		if base[i].LoadW != 900 || recovered[i] {
			t.Fatalf("archived slot %d = %.0f W, recovered %v; want the model's 900 W", i, base[i].LoadW, recovered[i])
		}
	}
	if planning[0].LoadW != 6900 {
		t.Fatalf("archived planning load = %.0f W, want the 6.9 kW the plan used", planning[0].LoadW)
	}
}
