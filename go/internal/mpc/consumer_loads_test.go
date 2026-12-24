package mpc

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/state"
)

func TestApplyConsumerForecastLeavesLiveSlot(t *testing.T) {
	start := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)
	slots := []Slot{
		{StartMs: start.UnixMilli(), LenMin: 60, LoadW: 7000, Limits: PowerLimits{MaxImportW: 11000}},
		{StartMs: start.Add(time.Hour).UnixMilli(), LenMin: 60, LoadW: 2500, Limits: PowerLimits{MaxImportW: 11000}},
	}
	// A sauna on phase 1: 6 kW now, 3 kW next hour; its habit is 200 W.
	f := consumerForecastByStart(slots, []consumers.SlotForecast{
		{PartsW: 6000, HabitW: 200, PhaseW: [3]float64{6000}, SitePhases: 3},
		{PartsW: 3000, HabitW: 200, PhaseW: [3]float64{3000}, SitePhases: 3},
	})
	moved, parts := applyConsumerForecast(slots, append([]Slot(nil), slots...), f, true, 11000)
	if slots[0].LoadW != 7000 || parts[slots[0].StartMs] != 6000 || slots[0].Limits.MaxImportW != 11000 {
		t.Fatalf("the measured slot = %.0f W, limit %.0f W, parts %v", slots[0].LoadW, slots[0].Limits.MaxImportW, parts)
	}
	if slots[1].LoadW != 5300 || moved[slots[1].StartMs] != 2800 || len(moved) != 1 {
		t.Fatalf("next slot = %.0f W, moved = %v", slots[1].LoadW, moved)
	}
	// Phases 3767, 767, 767 W: three times the excess over the mean takes
	// 6000 W of the fuse, which leaves less than the slot's own load.
	if slots[1].Limits.MaxImportW != 5300 {
		t.Fatalf("slot 1 import limit = %.0f W, want its own load", slots[1].Limits.MaxImportW)
	}
	model := withoutConsumerLoads(slots, moved)
	if model[1].LoadW != 2500 || slots[1].LoadW != 5300 {
		t.Fatalf("model = %.0f W, planning = %.0f W", model[1].LoadW, slots[1].LoadW)
	}
}

func TestImbalanceNeedsAThreePhaseSite(t *testing.T) {
	f := consumers.SlotForecast{PartsW: 7000, PhaseW: [3]float64{7000}}
	if f.ImbalanceW(1000) != 0 {
		t.Fatal("a site of unknown phases has an imbalance")
	}
	f.SitePhases = 3
	if got := f.ImbalanceW(1500); math.Abs(got-14000) > 1e-6 {
		t.Fatalf("imbalance = %.0f W, want 3·(7500 − 8500/3)", got)
	}
	f.RestShare = [3]float64{0, 0.5, 0.5}
	if got := f.ImbalanceW(1500); math.Abs(got-(3*7000-8500)) > 1e-6 {
		t.Fatalf("imbalance with the rest on L2/L3 = %.0f W", got)
	}
}

// partsRig is a site on a winter day whose house forecast is a flat 2.5 kW,
// heat pump included, with a sauna measured by a Shelly and a NIBE heat
// pump that reports its power: the parts the box wires in main.go.
type partsRig struct {
	midnight time.Time
	now      time.Time
	read     map[string]float64
	hub      *consumers.Hub
	tracker  *consumers.Tracker
	svc      *Service
}

const houseW = 2500

func newPartsRig(t *testing.T, hour int) *partsRig {
	t.Helper()
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(10 * 24 * time.Hour)
	r := &partsRig{midnight: midnight, now: midnight.Add(time.Duration(hour) * time.Hour), read: map[string]float64{}}
	r.hub = consumers.NewHub(nil)
	r.hub.SetSitePhases(3)
	r.tracker = consumers.NewTracker(r.hub, func(driver, metric string) (consumers.Reading, bool) {
		w, ok := r.read[driver+"/"+metric]
		return consumers.Reading{W: w, At: r.now}, ok
	}, nil)
	r.tracker.SetMeters([]consumers.Config{
		{Name: "bastu", Kind: consumers.KindSauna, OnW: 500},
		{Name: "nibe", Kind: consumers.KindHeatPump, PowerMetric: "hp_power_w", OnW: 300},
	})
	r.svc = endValueService(t, r.now, hourPrices(midnight, winterDay[:]...))
	r.svc.now = func() time.Time { return r.now }
	r.svc.Load = func(time.Time) float64 { return houseW }
	r.svc.ConsumerForecast = r.hub.Forecast
	return r
}

// history feeds a driver's reading at each minute from `from` until the
// rig's now, w(at) giving the draw.
func (r *partsRig) history(driver, metric string, from time.Time, w func(time.Time) float64) {
	now := r.now
	for at := from; at.Before(now); at = at.Add(time.Minute) {
		r.now = at
		r.read[driver+"/"+metric] = w(at)
		r.tracker.Sample(at)
	}
	r.now = now
}

func (r *partsRig) plan(t *testing.T) *Plan {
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
	for _, a := range p.Actions[:min(7, len(p.Actions))] {
		t.Logf("%-12s %02d:00 price %3.0f öre  load %5.0f W (parts %5.0f)  battery %6.0f W  grid %6.0f W  soc %.2f",
			label, time.UnixMilli(a.SlotStartMs).UTC().Hour(), a.PriceOre, a.LoadW, a.ConsumerLoadW, a.BatteryW, a.GridW, a.SoC)
	}
	t.Logf("%-12s cost %.0f öre, import %.1f kWh", label, p.TotalCostOre, importWh(p)/1000)
}

// worker stands in for Energyplan's forecast of the parts: what it
// returns for each slot, by the slot's hour.
func (r *partsRig) worker(byHour map[int]consumers.SlotForecast) {
	r.svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
		return ForecastInputs{Load: r.svc.Load, Parts: func(_ time.Time, slots []Slot) []consumers.SlotForecast {
			out := make([]consumers.SlotForecast, len(slots))
			for i, s := range slots {
				out[i] = byHour[time.UnixMilli(s.StartMs).UTC().Hour()]
				out[i].Source, out[i].SitePhases = "energyplan", 3
			}
			return out
		}}
	}
}

// The sauna turns on at 17:00 and the worker expects it to run into 18:00.
// The plan carries the run; once the worker expects nothing the plan is
// the one without it again.
func TestASaunaThatStartsChangesThePlan(t *testing.T) {
	r := newPartsRig(t, 17)
	r.read["bastu/"] = 2 // standby
	before := r.plan(t)
	logPlan(t, "sauna off", before)
	if a := slotByHour(t, before, 18); a.ConsumerLoadW != 0 || a.LoadW != houseW || before.ConsumerSource != "" {
		t.Fatalf("an idle sauna changed the plan: %+v, source %q", a, before.ConsumerSource)
	}

	r.read["bastu/"] = 6000
	r.worker(map[int]consumers.SlotForecast{17: {PartsW: 6000}, 18: {PartsW: 3000}})
	on := r.plan(t)
	logPlan(t, "sauna on", on)
	for hour, parts := range map[int]float64{17: 6000, 18: 3000, 19: 0} {
		if a := slotByHour(t, on, hour); a.ConsumerLoadW != parts || a.LoadW != houseW+parts {
			t.Fatalf("%02d:00 = load %.0f W, parts %.0f W; want %.0f W of sauna", hour, a.LoadW, a.ConsumerLoadW, parts)
		}
	}
	if on.ConsumerSource != "energyplan" {
		t.Fatalf("consumer source = %q", on.ConsumerSource)
	}
	if a := slotByHour(t, on, 18); a.ForecastLoadW == nil || *a.ForecastLoadW != a.LoadW {
		t.Fatalf("the point forecast the plan used leaves the sauna out: %+v", a.ForecastLoadW)
	}
	b17, o17 := slotByHour(t, before, 17), slotByHour(t, on, 17)
	if o17.BatteryW > b17.BatteryW-IdleGateThresholdW && o17.GridW < b17.GridW+1000 {
		t.Fatalf("17:00 neither discharges nor imports more: battery %.0f→%.0f W, grid %.0f→%.0f W",
			b17.BatteryW, o17.BatteryW, b17.GridW, o17.GridW)
	}
	if on.TotalCostOre <= before.TotalCostOre || importWh(on)-importWh(before) < 3000 {
		t.Fatalf("9 kWh of sauna: cost %.0f → %.0f öre, import %.1f → %.1f kWh",
			before.TotalCostOre, on.TotalCostOre, importWh(before)/1000, importWh(on)/1000)
	}

	r.worker(map[int]consumers.SlotForecast{})
	after := r.plan(t)
	for _, a := range after.Actions {
		if a.ConsumerLoadW != 0 {
			t.Fatalf("%02d:00 still plans %.0f W of sauna", time.UnixMilli(a.SlotStartMs).UTC().Hour(), a.ConsumerLoadW)
		}
	}
	if math.Abs(after.TotalCostOre-before.TotalCostOre) > 1 {
		t.Fatalf("cost after = %.0f öre, before = %.0f öre", after.TotalCostOre, before.TotalCostOre)
	}
}

// A heat pump's usual draw is in the house forecast already. The worker
// expects 2.4 kW where its habit is 1.5 kW: the house rises by the
// difference only.
func TestAHeatPumpCountsOnce(t *testing.T) {
	r := newPartsRig(t, 17)
	r.worker(map[int]consumers.SlotForecast{17: {PartsW: 2400, HabitW: 1500}, 18: {PartsW: 1500, HabitW: 1500}})
	p := r.plan(t)
	a17, a18 := slotByHour(t, p, 17), slotByHour(t, p, 18)
	if a17.LoadW != houseW+900 || a17.ConsumerLoadW != 2400 {
		t.Fatalf("17:00 = load %.0f W, parts %.0f W; want the house raised by 900 W", a17.LoadW, a17.ConsumerLoadW)
	}
	if a18.LoadW != houseW {
		t.Fatalf("18:00 load = %.0f W, want the house forecast", a18.LoadW)
	}
}

// The worker has no forecast of the parts (missing, or refusing): the
// plan takes Core's own, the parts' announced windows.
func TestWithoutTheWorkerThePartsOwnForecastHolds(t *testing.T) {
	r := newPartsRig(t, 17)
	r.svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
		return ForecastInputs{Load: r.svc.Load, Parts: func(time.Time, []Slot) []consumers.SlotForecast { return nil }}
	}
	in := consumers.Input{Kind: "sauna", ForecastUntilMs: r.midnight.Add(20 * time.Hour).UnixMilli(),
		Forecast: []consumers.Window{{StartMs: r.midnight.Add(18 * time.Hour).UnixMilli(), EndMs: r.midnight.Add(19 * time.Hour).UnixMilli(), W: 6000}}}
	if _, err := r.hub.Report("bastu-hus", in, r.now); err != nil {
		t.Fatal(err)
	}
	p := r.plan(t)
	if a := slotByHour(t, p, 18); a.ConsumerLoadW != 6000 || a.LoadW != houseW+6000 || p.ConsumerSource != "core" {
		t.Fatalf("18:00 = load %.0f W, parts %.0f W, source %q", a.LoadW, a.ConsumerLoadW, p.ConsumerSource)
	}
}

// A charger someone else controls (another service's plan, sent on by the
// owner's automation) charges at 11 kW 21–23 and nothing else until 23:30. FTW
// does not control it; it plans the battery around it.
func TestAChargePlanFromElsewhere(t *testing.T) {
	r := newPartsRig(t, 17)
	before := r.plan(t)
	in := consumers.Input{Kind: "ev_charger", ForecastUntilMs: r.midnight.Add(23*time.Hour + 30*time.Minute).UnixMilli(),
		Forecast: []consumers.Window{{StartMs: r.midnight.Add(21 * time.Hour).UnixMilli(), EndMs: r.midnight.Add(23 * time.Hour).UnixMilli(), W: 11000}}}
	if _, err := r.hub.Report("laddbox", in, r.now); err != nil {
		t.Fatal(err)
	}
	p := r.plan(t)
	logPlan(t, "charge plan", p)
	for hour, parts := range map[int]float64{20: 0, 21: 11000, 22: 11000, 23: 0} {
		if a := slotByHour(t, p, hour); a.ConsumerLoadW != parts || a.LoadW != houseW+parts {
			t.Fatalf("%02d:00 = load %.0f W, parts %.0f W", hour, a.LoadW, a.ConsumerLoadW)
		}
	}
	if p.TotalCostOre <= before.TotalCostOre {
		t.Fatalf("22 kWh of charging: cost %.0f → %.0f öre", before.TotalCostOre, p.TotalCostOre)
	}
}

// A charger on one phase at 7 kW leaves a balanced three-phase battery no
// grid headroom on a 16 A fuse: the plan keeps the slot at its own load.
func TestASinglePhaseLoadNarrowsImport(t *testing.T) {
	limits := func(phases []int) (map[int]float64, *Plan) {
		r := newPartsRig(t, 1)
		r.svc.FuseMaxW = 16 * 230 * 3
		var planning []Slot
		r.svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
			return ForecastInputs{Load: r.svc.Load, Record: func(_, p []Slot, _ []bool, _ string, _ int64) { planning = p }}
		}
		in := consumers.Input{Kind: "ev_charger", Phases: phases, ForecastUntilMs: r.midnight.Add(5 * time.Hour).UnixMilli(),
			Forecast: []consumers.Window{{StartMs: r.midnight.Add(2 * time.Hour).UnixMilli(), EndMs: r.midnight.Add(5 * time.Hour).UnixMilli(), W: 7000}}}
		if _, err := r.hub.Report("laddbox", in, r.now); err != nil {
			t.Fatal(err)
		}
		p := r.plan(t)
		out := map[int]float64{}
		for _, s := range planning {
			out[time.UnixMilli(s.StartMs).UTC().Hour()] = s.Limits.MaxImportW
		}
		return out, p
	}
	balanced, _ := limits(nil)
	onePhase, p := limits([]int{1})
	logPlan(t, "one phase", p)
	if balanced[2] != 16*230*3 {
		t.Fatalf("balanced 02:00 import limit = %.0f W, want the fuse", balanced[2])
	}
	if onePhase[2] != houseW+7000 || onePhase[1] != 16*230*3 || onePhase[5] != 16*230*3 {
		t.Fatalf("one phase import limits = %v; want 02–04 held at their own 9.5 kW", onePhase)
	}
}

// The forecast archive scores the house model, so a sauna the plan knew
// about must not reach it as forecast load, nor as a load Core recovered.
func TestForecastArchiveKeepsTheModelsLoad(t *testing.T) {
	r := newPartsRig(t, 17)
	var base, planning []Slot
	var recovered []bool
	r.svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
		return ForecastInputs{Load: r.svc.Load, Record: func(b, p []Slot, rec []bool, _ string, _ int64) {
			base, planning, recovered = b, p, rec
		}}
	}
	byHour := map[int]consumers.SlotForecast{17: {PartsW: 6000}}
	snapshot := r.svc.ForecastSnapshot
	r.worker(byHour)
	parts := r.svc.ForecastSnapshot
	r.svc.ForecastSnapshot = func(at time.Time, w []state.ForecastPoint) ForecastInputs {
		in := snapshot(at, w)
		in.Parts = parts(at, w).Parts
		return in
	}
	r.plan(t)
	if len(base) < 3 || len(planning) < 2 {
		t.Fatal("nothing recorded")
	}
	for i := range base[:3] {
		if base[i].LoadW != houseW || recovered[i] {
			t.Fatalf("archived slot %d = %.0f W, recovered %v; want the model's %d W", i, base[i].LoadW, recovered[i], houseW)
		}
	}
	if planning[0].LoadW != houseW+6000 {
		t.Fatalf("archived planning load = %.0f W, want the %d W the plan used", planning[0].LoadW, houseW+6000)
	}
}

// The household's caution must outlive a known load. The phase limit follows
// the load, so the cautious forecast would get another limit than the point
// forecast, and Core refuses a cautious plan whose site limits differ.
func TestAKnownLoadKeepsTheForecastCaution(t *testing.T) {
	const extraW = 600
	for name, part := range map[string]consumers.SlotForecast{
		"an uneven home":              {PartsW: 300, HabitW: 300, RestShare: [3]float64{0.6, 0.2, 0.2}},
		"a load that fills one phase": {PartsW: 7000, PhaseW: [3]float64{7000}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPartsRig(t, 1)
			r.svc.FuseMaxW, r.svc.PVForecastSafetyK = 16*230*3, 0.3
			byHour := map[int]consumers.SlotForecast{}
			for h := range 24 {
				byHour[h] = part
			}
			r.worker(byHour)
			withParts := r.svc.ForecastSnapshot
			var point, planning []Slot
			r.svc.ForecastSnapshot = func(now time.Time, w []state.ForecastPoint) ForecastInputs {
				in := withParts(now, w)
				in.Risk = func(base, planning []Slot, _ float64) {
					for i := range base {
						planning[i].LoadW = base[i].LoadW + extraW
					}
				}
				in.Record = func(b, p []Slot, _ []bool, _ string, _ int64) { point, planning = b, p }
				return in
			}
			p := r.plan(t)
			if p.CautionOff {
				t.Fatal("the plan left the forecast caution out")
			}
			for i := 1; i < len(planning); i++ {
				a, s := p.Actions[i], planning[i]
				if want := point[i].LoadW - part.HabitW + part.PartsW + extraW; math.Abs(a.LoadW-want) > 1 {
					t.Fatalf("slot %d plans for %.0f W, want %.0f with the margin", i, a.LoadW, want)
				}
				if s.Limits.MaxImportW < a.LoadW {
					t.Fatalf("slot %d may import %.0f W, less than its own %.0f", i, s.Limits.MaxImportW, a.LoadW)
				}
			}
		})
	}
}
