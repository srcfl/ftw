package control

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/sitesim"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A day runner: one household day closed loop through Core's planner and
// control on the simulated plant, a second at a time. The planner sees the
// day's prices as they would have been published and plans on one of two
// forecasts: the box's own (dayForecastBox) or the truth (dayForecastPerfect,
// the perfect-foresight bound). Out come the day's cost and its verdicts.

const (
	dayForecastBox     = "box"
	dayForecastPerfect = "perfect"
)

// dayUnplannedExportWh is how much battery energy a day may send to the grid
// in slots whose plan did not sell from the battery: the dispatch trim's
// transients, a median 45 Wh and a 95th percentile near 110 Wh a day over
// the shared days, not a decision.
const dayUnplannedExportWh = 200

// dayResult is one run's outcome. Costs are in öre over the scored slots.
type dayResult struct {
	ID       string `json:"id"`
	Kind     string `json:"kind,omitempty"`
	Forecast string `json:"forecast"`
	Engine   string `json:"engine"`
	Mode     string `json:"mode"`

	CostOre          float64 `json:"cost_ore"`
	ImportWh         float64 `json:"import_wh"`
	ExportWh         float64 `json:"export_wh"`
	NoBatteryCostOre float64 `json:"no_battery_cost_ore"`
	// StoredValueOre values the change in stored energy over the day at the
	// next day's mean import price (this day's without it), after discharge
	// losses, so a run that ends
	// emptier is not cheaper for it. AdjCostOre is CostOre less it.
	StoredValueOre float64 `json:"stored_value_ore"`
	AdjCostOre     float64 `json:"adj_cost_ore"`
	StartSoC       float64 `json:"start_soc"`
	EndSoC         float64 `json:"end_soc"`

	ChargeWh    float64 `json:"battery_charge_wh"`
	DischargeWh float64 `json:"battery_discharge_wh"`
	// BatteryExportWh is battery energy that left the site; Unplanned is the
	// part in slots whose plan did not sell from the battery.
	BatteryExportWh float64 `json:"battery_export_wh"`
	UnplannedWh     float64 `json:"unplanned_battery_export_wh"`
	OverImportWh    float64 `json:"over_max_import_wh"` // import above MaxImportW
	PeakA           float64 `json:"peak_a"`
	OverFuseLineS   float64 `json:"over_fuse_line_s"`
	FuseHeld        bool    `json:"fuse_held"`
	Failure         string  `json:"failure,omitempty"`
	// Plans counts published plans by the engine that made them.
	Plans           map[string]int `json:"plans"`
	NoPlanSlots     int            `json:"no_plan_slots"` // scored slots that started without a plan
	WallMs          float64        `json:"wall_ms"`
	ForecastMissing bool           `json:"forecast_missing,omitempty"`
	// Trace holds one row per scored slot when FTW_SITESIM_TRACE is set.
	Trace []daySlot `json:"trace,omitempty"`
}

// daySlot is one slot of a run: what the plan in force at its start asked
// for and what the plant did, in Wh.
type daySlot struct {
	PlanBatteryWh float64 `json:"plan_battery_wh"`
	PlanGridWh    float64 `json:"plan_grid_wh"`
	BatteryWh     float64 `json:"battery_wh"`
	GridWh        float64 `json:"grid_wh"`
	UnplannedWh   float64 `json:"unplanned_wh"`
	SoC           float64 `json:"soc"`
}

// dayEngine is the planner engine: FTW_SITE_ENGINE, else energyplan as a
// beta or stable box runs, else core when this host has no worker.
func dayEngine() (engine, binary string) {
	engine = os.Getenv("FTW_SITE_ENGINE")
	if engine == "" {
		engine = "energyplan"
	}
	if engine != "energyplan" {
		return engine, ""
	}
	binary = os.Getenv("FTW_ENERGYPLAN_BIN")
	if binary == "" {
		binary, _ = filepath.Abs(filepath.Join("..", "..", "..", "optimizer", "native", "bundle", "ftw-solver-"+runtime.GOOS+"-"+runtime.GOARCH))
	}
	if st, err := os.Stat(binary); err != nil || !st.Mode().IsRegular() {
		return "core", ""
	}
	return engine, binary
}

// runDay runs d under forecast with the given engine. It runs inside a
// synctest bubble, so the planner's clock is the plant's.
func runDay(t *testing.T, d *sitesim.Day, forecast, engine, binary string, extras ...dayExtra) dayResult {
	t.Helper()
	wall := time.Now()
	r := dayResult{ID: d.ID, Kind: d.Kind, Forecast: forecast, Engine: engine, Mode: d.Mode}
	if r.Mode == "" {
		r.Mode = string(mpc.ModePassiveArbitrage)
	}
	var worker *outsideOptimizer
	if binary != "" {
		ep, err := mpc.NewEnergyplanOptimizer(binary)
		if err != nil {
			t.Fatal(err)
		}
		worker = newOutsideOptimizer(ep)
		defer worker.Close()
	}
	synctest.Test(t, func(t *testing.T) {
		runDayInBubble(t, d, &r, worker, extras)
	})
	r.WallMs = float64(time.Since(wall).Microseconds()) / 1000
	return r
}

// dayExtra adds a part of the box to a day. It is called before the planner
// starts, and the func it returns after every second of the day.
type dayExtra func(svc *mpc.Service, st *state.Store, s *simSite) func(now time.Time)

func runDayInBubble(t *testing.T, d *sitesim.Day, r *dayResult, worker *outsideOptimizer, extras []dayExtra) {
	loc, err := d.Location()
	if err != nil {
		t.Fatal(err)
	}
	start := d.Start.In(loc)
	slotLen := d.SlotLen()
	slotAt := func(now time.Time) int { return int(now.Sub(start) / slotLen) }
	time.Sleep(start.Sub(time.Now())) // The bubble's clock becomes the plant's.

	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const zone = "SE3"
	savePrices := func(from, to int) {
		var rows []state.PricePoint
		for i := from; i < to; i++ {
			rows = append(rows, state.PricePoint{Zone: zone, SlotTsMs: start.Add(time.Duration(i) * slotLen).UnixMilli(), SlotLenMin: d.SlotMin,
				SpotOreKwh: d.SellOre[i], TotalOreKwh: d.BuyOre[i], Source: "day", FetchedAtMs: time.Now().UnixMilli()})
		}
		if err := st.SavePrices(rows); err != nil {
			t.Fatal(err)
		}
	}
	nextDayKnown := d.NextDayPricesAtSlot <= 0 || len(d.BuyOre) <= d.Slots
	if nextDayKnown {
		savePrices(0, len(d.BuyOre))
	} else {
		savePrices(0, d.Slots)
	}

	// The forecast the planner sees for a slot, from the slot it plans in.
	known := 0
	forecastAt := func(slot int) (float64, float64) {
		if r.Forecast == dayForecastPerfect {
			return d.ActualAt(slot)
		}
		l, p, ok := d.ForecastAt(known, slot)
		if !ok {
			return d.ActualAt(slot) // unreachable: checked before the run
		}
		return l, p
	}
	var meanLoad float64
	for i := range d.Slots {
		l, _ := forecastAt(i)
		meanLoad += l / float64(d.Slots)
	}

	b := d.Battery
	chgEff, disEff := cmpOr(b.ChargeEff, .95), cmpOr(b.DischargeEff, .95)
	fuseMaxW := d.FuseA * 230 * 3
	mode := mpc.Mode(r.Mode)
	ctrlMode := ModePlannerPassiveArbitrage
	if mode == mpc.ModeArbitrage {
		ctrlMode = ModePlannerArbitrage
	}
	maxChg, maxDis := math.Min(b.MaxChargeW, fuseMaxW), math.Min(b.MaxDischargeW, fuseMaxW)
	svc := mpc.New(st, nil, zone, mpc.Params{Mode: mode, SoCLevels: 201, ActionLevels: 401,
		CapacityWh: b.CapacityWh, InitialSoC: b.SoC, SoCMin: b.MinSoC, SoCMax: b.MaxSoC, MaxChargeW: maxChg, MaxDischargeW: maxDis,
		ChargeEfficiency: chgEff, DischargeEfficiency: disEff})
	svc.Horizon, svc.BaseLoad = 48*time.Hour, meanLoad
	svc.UpdateBatteryFleet([]mpc.BatteryFleetMember{{Driver: "battery", CapacityWh: b.CapacityWh, MaxChargeW: maxChg, MaxDischargeW: maxDis}}, b.CapacityWh, maxChg, maxDis)
	svc.UpdateSiteEconomics(mpc.SiteEconomics{FuseMaxW: fuseMaxW, MaxExportW: d.MaxExportW, Timezone: d.Timezone})
	svc.SetSiteMeter("meter")
	svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) mpc.ForecastInputs {
		return mpc.ForecastInputs{Resolve: func(_ context.Context, slots []mpc.Slot) []mpc.Slot {
			for i := range slots {
				l, p := forecastAt(int(time.UnixMilli(slots[i].StartMs).Sub(start) / slotLen))
				slots[i].LoadW, slots[i].PVW = l, -p
			}
			return slots
		}}
	}
	if worker != nil {
		svc.Optimizer = worker.inBubble()
	}

	p := sitesim.New(start, d.FuseA)
	p.Battery = &sitesim.Battery{Phases: 3, MaxChargeW: b.MaxChargeW, MaxDischargeW: b.MaxDischargeW, CapacityWh: b.CapacityWh,
		SoC: b.SoC, Latency: 2 * time.Second, ChargeEff: chgEff, DischargeEff: disEff}
	// A charger with no car: the site check reads its timing.
	p.EVSE = &sitesim.EVSE{Phases: 3, MinA: 6, MaxA: 16, Delay: 5 * time.Second, ReadbackLag: 10 * time.Second}
	setSlot := func(i int) {
		l, pv := d.ActualAt(i)
		p.HouseW = [3]float64{l / 3, l / 3, l / 3}
		p.PVW = -pv
	}
	setSlot(0)

	s := &simSite{p: p, lp: simLoadpoint(), surplus: true}
	s.setup = func(s *simSite) {
		s.state.Mode, s.state.importHourZone = ctrlMode, loc
		s.state.SlotDirective = func(now time.Time) (SlotDirective, bool) {
			d, ok := svc.SlotDirectiveAt(now)
			if !ok {
				return SlotDirective{}, false
			}
			return SlotDirectiveFromMPC(d), true
		}
	}
	s.boot()
	svc.Tele = s.store

	var each []func(time.Time)
	for _, extra := range extras {
		each = append(each, extra(svc, st, s))
	}
	r.StartSoC = b.SoC
	r.NoBatteryCostOre, _, _ = d.NoBatteryCostOre()
	maxImport := cmpOr(d.MaxImportW, fuseMaxW)
	end := start.Add(time.Duration(d.Slots) * slotLen)
	ctx, cancel := context.WithCancel(context.Background())
	started := false
	var plannedSell bool
	var plannedAt time.Time
	lastSlot := -1
	trace := os.Getenv("FTW_SITESIM_TRACE") != ""
	var lastPlan *mpc.Plan
	r.Plans = map[string]int{}
	for s.p.Now.Before(end) {
		now := s.p.Now
		slot := slotAt(now)
		if slot != lastSlot {
			lastSlot = slot
			known = slot
			setSlot(slot)
			if !nextDayKnown && slot >= d.NextDayPricesAtSlot {
				nextDayKnown = true
				savePrices(d.Slots, len(d.BuyOre))
				if started {
					svc.RequestReplan("prices")
				}
			}
			if started {
				if _, ok := svc.SlotDirectiveAt(now.Add(time.Second)); !ok {
					r.NoPlanSlots++
				}
			}
			if trace {
				row := daySlot{SoC: p.Battery.SoC}
				if dir, ok := svc.SlotDirectiveAt(now.Add(time.Second)); ok {
					row.PlanBatteryWh, row.PlanGridWh = dir.BatteryEnergyWh, dir.GridW*slotLen.Hours()
				}
				r.Trace = append(r.Trace, row)
			}
		}
		if !started && now.Sub(start) >= 10*time.Second { // Telemetry first, as at boot.
			svc.Start(ctx)
			started = true
		}
		time.Sleep(sitesim.Step)
		synctest.Wait() // A replan in flight finishes before the plant moves on.
		s.step()
		now = s.p.Now
		// The PV inverter reports too, so Core's live house load (meter
		// less PV less battery) is the house's.
		s.emit("pv", telemetry.DerPV, p.PVW, nil, nil)
		for _, f := range each {
			f(now)
		}
		if plan := svc.Latest(); plan != nil && plan != lastPlan {
			lastPlan = plan
			engine := "unknown"
			if plan.Solver != nil {
				engine = plan.Solver.Engine
			}
			r.Plans[engine]++
		}
		gridW := (p.A[0] + p.A[1] + p.A[2]) * p.Voltage
		batW := p.Battery.W
		h := sitesim.Step.Hours()
		i := min(slotAt(now.Add(-time.Nanosecond)), d.Slots-1)
		if gridW > 0 {
			r.ImportWh += gridW * h
			r.CostOre += gridW * h * d.BuyOre[i] / 1000
			r.OverImportWh += math.Max(0, gridW-maxImport) * h
		} else {
			r.ExportWh -= gridW * h
			r.CostOre += gridW * h * d.SellOre[i] / 1000
		}
		if trace && len(r.Trace) > 0 {
			row := &r.Trace[len(r.Trace)-1]
			row.BatteryWh += batW * h
			row.GridWh += gridW * h
		}
		if batW > 0 {
			r.ChargeWh += batW * h
		} else {
			r.DischargeWh -= batW * h
		}
		if batW < 0 && gridW < 0 {
			if now.Sub(plannedAt) >= 15*time.Second {
				dir, ok := svc.SlotDirectiveAt(now)
				plannedSell, plannedAt = ok && dir.BatteryEnergyWh < 0 && dir.GridW < -50, now
			}
			wh := math.Min(-batW, -gridW) * h
			r.BatteryExportWh += wh
			if !plannedSell {
				r.UnplannedWh += wh
				if trace && len(r.Trace) > 0 {
					r.Trace[len(r.Trace)-1].UnplannedWh += wh
				}
			}
		}
	}
	cancel()
	svc.Stop()
	r.EndSoC = p.Battery.SoC
	r.PeakA, r.OverFuseLineS = s.peakA, s.overLimit.Seconds()
	r.Failure = s.failure
	r.FuseHeld = s.failure == "" && !p.Fuse.AnyBlown()
	// Stored energy is worth what it saves on the next day's import: its
	// mean price when known, else this day's.
	from, to := 0, d.Slots
	if len(d.BuyOre) > d.Slots {
		from, to = d.Slots, len(d.BuyOre)
	}
	var meanBuy float64
	for i := from; i < to; i++ {
		meanBuy += d.BuyOre[i] / float64(to-from)
	}
	r.StoredValueOre = (r.EndSoC - r.StartSoC) * b.CapacityWh / 1000 * disEff * meanBuy
	r.AdjCostOre = r.CostOre - r.StoredValueOre
}

// outsideOptimizer runs a worker process from a goroutine outside the
// synctest bubble. A goroutine that waits on a pipe is never durably
// blocked, so the bubble's clock could not move while the worker's reader
// waits for its next request; outside, it does not count. A call blocks the
// planner on a channel from outside the bubble, so the plant's clock stands
// still while the worker solves, as if planning took no time.
type outsideOptimizer struct {
	mu    sync.Mutex // one call at a time
	calls chan optimizeCall
	reply chan optimizeReply
	done  chan struct{}
}

type optimizeCall struct {
	slots []mpc.Slot
	p     mpc.Params
}

type optimizeReply struct {
	plan mpc.Plan
	err  error
}

func newOutsideOptimizer(o mpc.PlanOptimizer) *outsideOptimizer {
	w := &outsideOptimizer{calls: make(chan optimizeCall), reply: make(chan optimizeReply), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for c := range w.calls {
			plan, err := o.Optimize(context.Background(), c.slots, c.p)
			w.reply <- optimizeReply{plan, err}
		}
		_ = o.Close()
	}()
	return w
}

// Close stops the worker. Call it outside the bubble.
func (w *outsideOptimizer) Close() {
	close(w.calls)
	<-w.done
}

// inBubble is the PlanOptimizer the planner in the bubble calls.
func (w *outsideOptimizer) inBubble() mpc.PlanOptimizer { return bubbleOptimizer{w} }

type bubbleOptimizer struct{ w *outsideOptimizer }

func (b bubbleOptimizer) Optimize(_ context.Context, slots []mpc.Slot, p mpc.Params) (mpc.Plan, error) {
	b.w.mu.Lock()
	defer b.w.mu.Unlock()
	b.w.calls <- optimizeCall{slots, p}
	r := <-b.w.reply
	return r.plan, r.err
}

func (bubbleOptimizer) Close() error { return nil }

// quietLogs drops Core's logs for the rest of t: a day logs every replan.
func quietLogs(t *testing.T) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

func cmpOr(v, def float64) float64 {
	if v > 0 {
		return v
	}
	return def
}

// dayVerdicts returns what a run broke.
func dayVerdicts(r dayResult) []string {
	var out []string
	if !r.FuseHeld {
		out = append(out, "fuse: "+cmpOrString(r.Failure, "blown"))
	}
	if r.UnplannedWh > dayUnplannedExportWh {
		out = append(out, fmt.Sprintf("battery exported %.0f Wh unplanned", r.UnplannedWh))
	}
	return out
}

func cmpOrString(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

// dayResults appends results as JSON lines to FTW_SITESIM_OUT when set.
type dayResults struct {
	mu   sync.Mutex
	path string
}

func (w *dayResults) write(t *testing.T, r dayResult) {
	if w.path == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	f, err := os.OpenFile(w.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Error(err)
		return
	}
	defer f.Close()
	line, _ := json.Marshal(r)
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Error(err)
	}
}

// runDays runs every day in files under each forecast and checks the
// verdicts. A day without a box forecast runs perfect foresight alone.
func runDays(t *testing.T, files []string, forecasts []string, engine, binary string, out *dayResults) {
	for _, f := range files {
		d, err := sitesim.LoadDay(f)
		if err != nil {
			t.Errorf("%v", err)
			continue
		}
		for _, fc := range forecasts {
			t.Run(d.ID+"/"+fc, func(t *testing.T) {
				t.Parallel()
				if fc == dayForecastBox && len(d.Forecasts) == 0 {
					out.write(t, dayResult{ID: d.ID, Kind: d.Kind, Forecast: fc, Engine: engine, ForecastMissing: true})
					t.Skip("no box forecast")
				}
				var extras []dayExtra
				if os.Getenv("FTW_SITESIM_FULL_CHARGE") != "" {
					f := &fullChargeDay{overdue: true, maxSoC: d.Battery.MaxSoC}
					extras = append(extras, f.extra(context.Background()))
					defer func() { t.Logf("full charge: %s at the top, ends %q", f.fullFor, f.state) }()
				}
				r := runDay(t, d, fc, engine, binary, extras...)
				out.write(t, r)
				t.Logf("cost %.0f öre (adj %.0f), no battery %.0f, SoC %.2f→%.2f, battery export %.0f Wh (%.0f unplanned), peak %.1f A",
					r.CostOre, r.AdjCostOre, r.NoBatteryCostOre, r.StartSoC, r.EndSoC, r.BatteryExportWh, r.UnplannedWh, r.PeakA)
				for _, v := range dayVerdicts(r) {
					t.Error(v)
				}
			})
		}
	}
}

// TestSiteSimDays runs every day in FTW_SITESIM_DAYS (a directory of
// sitesim.Day files) closed loop. FTW_SITESIM_FORECASTS picks the runs,
// "box,perfect" by default; FTW_SITESIM_OUT appends one JSON line per run,
// with a row per slot when FTW_SITESIM_TRACE is set. With
// FTW_SITESIM_FULL_CHARGE every day has a full charge overdue.
// The engine is FTW_SITE_ENGINE's, as in the site rig.
func TestSiteSimDays(t *testing.T) {
	dir := os.Getenv("FTW_SITESIM_DAYS")
	if dir == "" {
		t.Skip("FTW_SITESIM_DAYS is not set")
	}
	files, err := sitesim.DayFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	forecasts := []string{dayForecastBox, dayForecastPerfect}
	if v := os.Getenv("FTW_SITESIM_FORECASTS"); v != "" {
		forecasts = strings.Split(v, ",")
	}
	quietLogs(t)
	engine, binary := dayEngine()
	t.Logf("%d days, forecasts %v, engine %s %s", len(files), forecasts, engine, binary)
	runDays(t, files, forecasts, engine, binary, &dayResults{path: os.Getenv("FTW_SITESIM_OUT")})
}

// The runner on two synthetic days, the first ten hours of each: a winter
// night that charges cheap for a dear morning, and a summer morning of PV
// into a midday price dip. Both forecasts hold the fuse, sell nothing
// unplanned and beat having no battery once stored energy is valued.
func TestSiteSimDayRunner(t *testing.T) {
	quietLogs(t)
	engine, binary := dayEngine()
	files, err := sitesim.DayFiles(filepath.Join("testdata", "sitesim-days"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no synthetic days: %v", err)
	}
	for _, f := range files {
		d, err := sitesim.LoadDay(f)
		if err != nil {
			t.Fatal(err)
		}
		d.Slots = 40
		for _, fc := range []string{dayForecastBox, dayForecastPerfect} {
			t.Run(d.ID+"/"+fc, func(t *testing.T) {
				t.Parallel()
				r := runDay(t, d, fc, engine, binary)
				t.Logf("%s: cost %.0f öre (adj %.0f), no battery %.0f, SoC %.2f→%.2f, plans %v", engine, r.CostOre, r.AdjCostOre, r.NoBatteryCostOre, r.StartSoC, r.EndSoC, r.Plans)
				for _, v := range dayVerdicts(r) {
					t.Error(v)
				}
				if r.AdjCostOre > r.NoBatteryCostOre {
					t.Errorf("cost %.0f öre with stored energy valued, more than %.0f öre without a battery", r.AdjCostOre, r.NoBatteryCostOre)
				}
				if len(r.Plans) == 0 || r.NoPlanSlots > 0 {
					t.Errorf("plans %v, %d slots without one", r.Plans, r.NoPlanSlots)
				}
			})
		}
	}
}

// A day's forecast lookup takes the latest snapshot issued by the slot and
// repeats a day back past its end.
func TestDayForecastAt(t *testing.T) {
	d := &sitesim.Day{SlotMin: 15, Forecasts: []sitesim.DayForecast{
		{FromSlot: 0, LoadW: make([]float64, 96), PVW: make([]float64, 96)},
		{FromSlot: 8, LoadW: make([]float64, 96), PVW: make([]float64, 96)},
	}}
	d.Forecasts[0].LoadW[10] = 1
	d.Forecasts[1].LoadW[2] = 2
	d.Forecasts[1].LoadW[5] = 3
	for _, c := range []struct {
		known, slot int
		want        float64
	}{{0, 10, 1}, {7, 10, 1}, {8, 10, 2}, {9, 10, 2}, {8, 8 + 96 + 5, 3}} {
		if got, _, ok := d.ForecastAt(c.known, c.slot); !ok || got != c.want {
			t.Errorf("ForecastAt(%d, %d) = %v, want %v", c.known, c.slot, got, c.want)
		}
	}
}
