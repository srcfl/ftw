package control

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// newOwnBalancingSite is a 25 A site with a zappi that has its own grid
// clamp: any order above 0 W runs it, and it then takes what its own grid
// limit leaves, 6-16 A per phase, a second behind the house.
func newOwnBalancingSite(t *testing.T, houseA, ownLimitA, startW float64) *evMeterSite {
	const stepW = 11040
	s := newEVMeterSite(t, 0, houseA*690)
	s.chargerMaxAgeS, s.telemetryDelay = 180, 60*time.Second
	s.mgr.Load([]loadpoint.Config{{ID: "garage", DriverName: "easee", MinChargeW: stepW, MaxChargeW: stepW,
		PhaseMode: "3p", AllowedStepsW: []float64{0, stepW}, OwnBalancing: startW > 0, FuseStartW: startW}})
	s.ctrl.SetImportLimited(func() bool { return s.state.PeakImportCeilingW > 0 })
	s.ctrl.SetManualHold("garage", loadpoint.ManualHold{PowerW: stepW, PhaseMode: "3p", Persistent: true})
	s.beforeTick = func() {
		if s.appliedW > 0 {
			s.appliedW = 1e6
		}
		for i := range s.commands {
			if s.commands[i].w > 0 {
				s.commands[i].w = 1e6
			}
		}
		free := math.Min(16, ownLimitA-s.housePhaseA[0])
		if free < 6 {
			free = 0
		}
		s.carMaxW = free * 690
	}
	return s
}

func stopsIn(offers []float64) (stops int) {
	prev := 1.0
	for _, w := range offers {
		if w == 0 && prev > 0 {
			stops++
		}
		prev = w
	}
	return stops
}

// A charger that balances its own load starts where 6 A per phase fits and
// keeps its order while it sets its own current under the fuse. FTW stops it
// only when the house leaves less than 6 A, or when its own limit is wrong.
func TestOwnBalancingChargerStartsAtSixAmps(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		startW, limitA         float64
		house1, house2         float64
		runsFirst, runsLast    bool
		minStops, maxStops     int
		lastCarMinW, lastCarMx float64
	}{
		{"ordinary start/stop charger waits for its whole step", 0, 23, 10, 10, false, false, 0, 0, 0, 1},
		{"starts with 13 A left", 4140, 23, 10, 10, true, true, 0, 0, 8900, 9000},
		{"takes its full current when the house drops", 4140, 23, 10, 5, true, true, 0, 0, 11000, 11100},
		{"lowers itself when the house rises", 4140, 23, 10, 14, true, true, 0, 0, 6200, 6300},
		{"the same limit as the fuse's working limit", 4140, 24.5, 10, 14, true, true, 0, 0, 7200, 7300},
		{"too little left", 4140, 23, 10, 20, true, false, 1, 1, 0, 1},
		{"its own limit at the fuse, over the working limit", 4140, 25, 5, 14, true, false, 2, 100, 0, 12000},
		{"its own limit over the main fuse", 4140, 32, 5, 14, true, false, 2, 100, 0, 12000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newOwnBalancingSite(t, tc.house1, tc.limitA, tc.startW)
			s.run(5 * time.Minute)
			if got := s.offer() > 0; got != tc.runsFirst {
				t.Fatalf("after 5 min the order is %.0f W, running %v, want %v", s.offer(), got, tc.runsFirst)
			}
			if tc.runsFirst && s.offer() != 11040 {
				t.Fatalf("the order is %.0f W, want the whole step", s.offer())
			}
			s.setHouse(tc.house2 * 690)
			at := s.now
			s.run(15 * time.Minute)
			var offers []float64
			for _, o := range s.offersSince(at) {
				offers = append(offers, o.w)
			}
			stops := stopsIn(offers)
			t.Logf("stops %d, car %.0f W, highest grid %.1f A per phase", stops, s.evW, s.maxGridW/690)
			if stops < tc.minStops || stops > tc.maxStops && tc.runsFirst {
				t.Fatalf("FTW stopped the charger %d times, want %d-%d", stops, tc.minStops, tc.maxStops)
			}
			if tc.limitA < 25 && (s.offer() > 0) != tc.runsLast {
				t.Fatalf("after 20 min the order is %.0f W, running want %v", s.offer(), tc.runsLast)
			}
			if s.evW < tc.lastCarMinW || s.evW > tc.lastCarMx {
				t.Fatalf("the car draws %.0f W, want %.0f-%.0f", s.evW, tc.lastCarMinW, tc.lastCarMx)
			}
		})
	}
}

// The charger does not know the hour's import limit, so a start under it
// still needs room for all the charger can draw.
func TestOwnBalancingStartNeedsTheWholeStepUnderTheImportLimit(t *testing.T) {
	for _, tc := range []struct {
		ceilingW float64
		runs     bool
	}{{0, true}, {9000, false}, {20000, true}} {
		s := newOwnBalancingSite(t, 3, 23, 4140)
		s.state.PeakImportCeilingW = tc.ceilingW
		s.run(6 * time.Minute)
		if got := s.offer() > 0; got != tc.runs {
			t.Fatalf("import limit %.0f W: order %.0f W, running want %v", tc.ceilingW, s.offer(), tc.runs)
		}
		if !tc.runs && EVLimitReason(s.state) != "import_limit" {
			t.Fatalf("import limit %.0f W: reason %q", tc.ceilingW, EVLimitReason(s.state))
		}
	}
}

// The pool counts a balancing charger's order as 6 A, and any other whole.
func TestPoolCountsABalancingChargerAtSixAmps(t *testing.T) {
	points := []loadpoint.State{{ID: "a", DriverName: "a", PluggedIn: true, CommandedKnown: true, CommandedW: 8000}}
	pool, _ := evPoolFor(&State{SiteFusePhases: 3}, points, []loadpoint.Config{{ID: "a", MinChargeW: 4140}})
	if pool.minW != 4140 || pool.offerW != 8000 {
		t.Fatalf("%+v", pool)
	}
	points[0].FuseStartW = 4140
	pool, _ = evPoolFor(&State{SiteFusePhases: 3}, points, []loadpoint.Config{{ID: "a", MinChargeW: 11040, FuseStartW: 4140}})
	if pool.minW != 4140 || pool.offerW != 4140 || pool.offers["a"] != 8000 {
		t.Fatalf("%+v", pool)
	}
}

// lateChargerSite is a house, a battery that follows its order, and a car on a
// charger that balances its own load. The charger's reading is lagged behind
// the site meter by lag ticks of 5 s.
type lateChargerSite struct {
	st          *State
	store       *telemetry.Store
	now         time.Time
	lag         int
	house, car  func(i int) float64
	balancing   bool
	bat, lowest float64
	// reportTicks is how often the charger reports; its driver hands on the
	// last report every tick. undated leaves out the report's time.
	reportTicks int
	undated     bool
	boosted     bool
	other       loadpoint.State // a second charger, with a live reading
	order       func(i int) float64
}

func newLateChargerSite(mode Mode) *lateChargerSite {
	s := &lateChargerSite{now: time.Now().Truncate(time.Second), balancing: true}
	s.store = seedStore(500, []struct {
		name          string
		currentW, soc float64
	}{{"ferroamp", 0, 0.6}})
	s.st = NewState(0, 50, "ferroamp")
	s.st.Mode, s.st.SlewRateW, s.st.MinDispatchIntervalS = mode, 100000, 0
	s.st.SiteFuseAmps, s.st.SiteFuseVoltage, s.st.SiteFusePhases = 25, 230, 3
	s.st.PeakLimitW = 3000
	s.st.clock = func() time.Time { return s.now }
	s.house = func(int) float64 { return 500 }
	return s
}

func (s *lateChargerSite) run(n int) {
	s.lowest = 0
	for i := 0; i < n; i++ {
		s.now = s.now.Add(5 * time.Second)
		orderW := 11040.0
		if s.order != nil {
			orderW = s.order(i)
		}
		states := []loadpoint.State{{ID: "garage", DriverName: "zappi", PluggedIn: true, CommandedKnown: true,
			CommandedW: orderW, CommandedPhases: 3, OwnBalancing: s.balancing, BatteryBoosted: s.boosted}}
		if s.other.ID != "" {
			states = append(states, s.other)
			s.store.Update(s.other.DriverName, telemetry.DerEV, s.other.CommandedW, nil, nil)
			s.store.DriverHealthMut(s.other.DriverName).RecordSuccess()
			s.store.Get(s.other.DriverName, telemetry.DerEV).UpdatedAt = s.now
		}
		s.st.SetEVCommanded(states)
		late := s.lag
		if s.reportTicks > 0 {
			late = i % s.reportTicks
		}
		at := s.now.Add(-time.Duration(late) * 5 * time.Second)
		data := []byte(`{"power_observed_at":"` + at.UTC().Format(time.RFC3339Nano) + `","power_max_age_s":180}`)
		if s.undated {
			data = nil
		}
		s.store.Update("zappi", telemetry.DerEV, s.car(max(0, i-late)), nil, data)
		s.store.DriverHealthMut("zappi").RecordSuccess()
		s.store.Update("ferroamp", telemetry.DerBattery, s.bat, ptrF64(0.6), nil)
		s.store.Update("ferroamp", telemetry.DerMeter, s.house(i)+s.car(i)+s.other.CommandedW+s.bat, nil, nil)
		s.store.DriverHealthMut("ferroamp").RecordSuccess()
		// Receipt on the simulated clock.
		s.store.Get("zappi", telemetry.DerEV).UpdatedAt = s.now
		s.store.Get("ferroamp", telemetry.DerBattery).UpdatedAt = s.now
		s.store.Get("ferroamp", telemetry.DerMeter).UpdatedAt = s.now
		if tg := ComputeDispatch(s.store, s.st, caps(map[string]float64{"ferroamp": 15200}), 3*25*230); len(tg) == 1 {
			s.bat = tg[0].TargetW
		}
		s.lowest = math.Min(s.lowest, s.bat)
	}
}

// The battery keeps to the house while a car's own charger moves its power
// and has not reported it yet.
func TestBatteryHoldsUntilABalancingChargerReports(t *testing.T) {
	ramp := func(i int) float64 {
		switch {
		case i < 12:
			return 0
		case i < 40:
			return 4140
		}
		return 11040
	}
	for _, mode := range []Mode{ModePlannerPassiveArbitrage, ModePeakShaving} {
		for _, lag := range []int{0, 4, 12} {
			s := newLateChargerSite(mode)
			s.car, s.lag = ramp, lag
			s.run(90)
			t.Logf("%s lag %d s: deepest discharge %.0f W, last %.0f W", mode, lag*5, s.lowest, s.bat)
			if s.lowest < -900 {
				t.Errorf("%s, reading %d s late: the battery discharged %.0f W with a 500 W house", mode, lag*5, -s.lowest)
			}
			if mode == ModePlannerPassiveArbitrage && s.bat > -300 {
				t.Errorf("%s, reading %d s late: the battery gives %.0f W, want the house's 500 W", mode, lag*5, -s.bat)
			}
		}
	}
	// The planner's energy slots: idle, a discharge for the house and a
	// charge from solar, in both arbitrage modes.
	for _, mode := range []Mode{ModePlannerPassiveArbitrage, ModePlannerArbitrage} {
		for _, slot := range []struct {
			name         string
			wh, plannedW float64
		}{{"idle", 0, 4640}, {"discharge for the house", -125, 4140}, {"charge from solar", 125, 0}} {
			s := newLateChargerSite(mode)
			s.car, s.lag = ramp, 12
			dir := SlotDirective{SlotStart: s.now, SlotEnd: s.now.Add(15 * time.Minute), BatteryEnergyWh: slot.wh,
				Strategy: "arbitrage", HasPlannedGridW: true, PlannedGridW: slot.plannedW}
			s.st.UseEnergyDispatch = true
			s.st.SlotDirective = func(time.Time) (SlotDirective, bool) { return dir, true }
			s.run(90)
			t.Logf("%s, %s: deepest discharge %.0f W", mode, slot.name, s.lowest)
			if s.lowest < -900 {
				t.Errorf("%s, %s: the battery discharged %.0f W with a 500 W house", mode, slot.name, -s.lowest)
			}
		}
	}
	// The same late reading from an ordinary charger, for comparison.
	s := newLateChargerSite(ModePlannerPassiveArbitrage)
	s.car, s.lag, s.balancing = ramp, 12, false
	s.run(90)
	if s.lowest > -2000 {
		t.Fatalf("deepest discharge %.0f W: this test no longer shows the late reading", s.lowest)
	}
}

// A house load that starts while the car charges is covered once the charger
// has reported again, and at once when the charger already draws all it can.
func TestBatteryCoversTheHouseAfterTheNextReading(t *testing.T) {
	for _, tc := range []struct {
		name  string
		carW  float64
		ticks int
	}{{"car below its full current", 8000, 16}, {"car at its full current", 11040, 8}, {"car that does not charge", 0, 16}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newLateChargerSite(ModePlannerPassiveArbitrage)
			s.car = func(int) float64 { return tc.carW }
			s.run(40)
			s.house = func(int) float64 { return 2500 }
			s.run(tc.ticks)
			if s.bat > -2200 {
				t.Fatalf("after %d s the battery gives %.0f W, want the house's 2500 W", tc.ticks*5, -s.bat)
			}
		})
	}
}

// A boost and the site-wide setting let the battery cover the car.
func TestUnreportedDrawStaysOutOfACoveredCar(t *testing.T) {
	s := newLateChargerSite(ModePlannerPassiveArbitrage)
	s.car = func(i int) float64 {
		if i < 12 {
			return 4140
		}
		return 11040
	}
	s.lag = 12
	s.st.BatteryCoversEV = true
	s.run(30)
	if s.st.evUnreportedW != 0 || s.lowest > -4000 {
		t.Fatalf("held %.0f W, deepest discharge %.0f W", s.st.evUnreportedW, s.lowest)
	}
}

func stepAt(at int, w float64) func(int) float64 {
	return func(i int) float64 {
		if i < at {
			return 0
		}
		return w
	}
}

// A driver that polls a cloud hands on the last report on each poll. Without
// the report's own time the old value must not pass for a new one.
func TestBatteryHoldsThroughRepeatedReports(t *testing.T) {
	for _, undated := range []bool{false, true} {
		for _, ticks := range []int{3, 6, 12, 24} {
			s := newLateChargerSite(ModePlannerPassiveArbitrage)
			s.car, s.reportTicks, s.undated = stepAt(25, 8000), ticks, undated
			s.run(120)
			if s.lowest < -900 || s.bat > -300 {
				t.Errorf("report every %d s, undated %v: deepest discharge %.0f W, last %.0f W, want the house's 500 W", ticks*5, undated, s.lowest, s.bat)
			}
		}
	}
	// A rise waits evUseMaxAge for a value that never changes, so a house
	// load is not held for good.
	s := newLateChargerSite(ModePlannerPassiveArbitrage)
	s.car, s.undated = stepAt(0, 0), true
	s.run(10)
	s.house = func(int) float64 { return 2500 }
	s.run(int(evUseMaxAge/(5*time.Second)) + 12)
	if s.bat > -2200 {
		t.Errorf("the battery still gives %.0f W of the house's 2500 W after %v", -s.bat, evUseMaxAge)
	}
}

// The car draws until Core's stop lands; the battery holds until then.
func TestBatteryHoldsWhileAStopLands(t *testing.T) {
	s := newLateChargerSite(ModePlannerPassiveArbitrage)
	s.reportTicks = 12
	s.car = func(i int) float64 {
		switch {
		case i < 13:
			return 4140
		case i < 27: // Core stops it at 23.
			return 11040
		}
		return 0
	}
	s.order = func(i int) float64 { return 11040 - stepAt(23, 11040)(i) }
	s.run(48)
	if s.lowest < -900 {
		t.Fatalf("the battery discharged %.0f W with a 500 W house", -s.lowest)
	}
	s.house = func(int) float64 { return 2500 }
	s.order = func(int) float64 { return 0 }
	s.car = s.order
	s.run(int(evUseMaxAge / (5 * time.Second)))
	if s.bat > -2200 || len(s.st.evOwnBalancing) != 0 {
		t.Fatalf("after the stop the battery gives %.0f W of 2500 W, %d chargers kept", -s.bat, len(s.st.evOwnBalancing))
	}
}

// A boost lets the battery cover the boosted car, and no other.
func TestBoostForOneCarKeepsTheHoldForAnother(t *testing.T) {
	s := newLateChargerSite(ModePlannerPassiveArbitrage)
	s.car, s.reportTicks = stepAt(13, 8000), 24
	s.other = loadpoint.State{ID: "other", DriverName: "easee", PluggedIn: true, CommandedKnown: true,
		CommandedW: 1400, CommandedPhases: 1, BatteryBoosted: true}
	s.st.BatteryBoostEVChargingW, s.st.BatteryBoostActive = 1400, true
	s.run(24)
	if s.lowest < -2300 || s.lowest > -1700 {
		t.Fatalf("deepest discharge %.0f W, want the house and the boosted car, 1900 W", s.lowest)
	}
	// The balancing charger's own boost ends its hold.
	s = newLateChargerSite(ModePlannerPassiveArbitrage)
	s.car, s.boosted = stepAt(13, 8000), true
	s.run(24)
	if len(s.st.evOwnBalancing) != 0 || s.st.evUnreportedW != 0 {
		t.Fatalf("a boosted car is held: %.0f W", s.st.evUnreportedW)
	}
}

// pairCharger is one of two chargers on a site, 5 s behind its orders.
type pairCharger struct {
	cfg     loadpoint.Config
	drawFn  func(orderW float64) float64
	cmds    []evTimed
	hist    []float64
	orderW  float64
	evW     float64
	applied float64
}

func balancingCharger(id string, on bool) *pairCharger {
	c := &pairCharger{cfg: loadpoint.Config{ID: id, DriverName: id, MinChargeW: 11040, MaxChargeW: 11040, PhaseMode: "3p", AllowedStepsW: []float64{0, 11040}}}
	if on {
		c.cfg.OwnBalancing, c.cfg.FuseStartW = true, 4140
	}
	return c
}

func ordinaryCharger(id string) *pairCharger {
	return &pairCharger{cfg: loadpoint.Config{ID: id, DriverName: id, MinChargeW: 4140, MaxChargeW: 11040, PhaseMode: "3p"}}
}

// pairSite runs two chargers under EVFuseBudget and the loadpoint controller.
type pairSite struct {
	now      time.Time
	store    *telemetry.Store
	st       *State
	ctrl     *loadpoint.Controller
	mgr      *loadpoint.Manager
	chargers []*pairCharger
	houseA   float64
	gridA    float64
	hourly   bool
}

func newPairSite(fuseA, ceilingW, houseA float64, hourly bool, chargers ...*pairCharger) *pairSite {
	s := &pairSite{now: time.Now().Truncate(time.Hour).Add(5 * time.Minute), store: telemetry.NewStore(), chargers: chargers, houseA: houseA, hourly: hourly}
	s.st = NewState(0, 0, "meter")
	s.st.SiteFuseAmps, s.st.SiteFuseVoltage, s.st.SiteFusePhases, s.st.SiteFuseSafetyA = fuseA, 230, 3, 0.5
	s.st.PeakImportCeilingW = ceilingW
	s.st.clock = func() time.Time { return s.now }
	byID := map[string]*pairCharger{}
	var cfgs []loadpoint.Config
	for _, c := range chargers {
		byID[c.cfg.ID] = c
		cfgs = append(cfgs, c.cfg)
	}
	s.mgr = loadpoint.NewManager()
	s.mgr.Load(cfgs)
	s.ctrl = loadpoint.NewController(s.mgr,
		func(time.Time) (loadpoint.Directive, bool) { return loadpoint.Directive{}, false },
		func(id string) (loadpoint.EVSample, bool) {
			return loadpoint.EVSample{Connected: true, RequestActive: true, PowerW: byID[id].evW, PowerAt: s.now, DeviceID: id}, true
		},
		func(_ context.Context, id string, payload []byte) error {
			var cmd struct {
				Action string  `json:"action"`
				PowerW float64 `json:"power_w"`
			}
			err := json.Unmarshal(payload, &cmd)
			if c := byID[id]; cmd.Action == "ev_set_current" && c.orderW != cmd.PowerW {
				c.orderW, c.hist = cmd.PowerW, append(c.hist, cmd.PowerW)
				c.cmds = append(c.cmds, evTimed{s.now.Add(5 * time.Second), cmd.PowerW})
			}
			return err
		})
	s.ctrl.SetSiteFuse(loadpoint.SiteFuse{MaxAmps: fuseA, Voltage: 230, PhaseCnt: 3})
	s.ctrl.SetImportLimited(func() bool { return s.st.PeakImportCeilingW > 0 })
	s.ctrl.SetFuseEVMax(func() (float64, bool) {
		return EVFuseBudget(s.store, s.st, s.mgr.States(), s.ctrl.FuseConfigs(), fuseA*690)
	})
	s.ctrl.SetFusePhaseRoomA(func() (float64, bool) { return EVFusePhaseRoomA(s.st) })
	for _, c := range chargers {
		s.want(c, 0)
	}
	return s
}

func (s *pairSite) want(c *pairCharger, w float64) {
	s.ctrl.SetManualHold(c.cfg.ID, loadpoint.ManualHold{PowerW: w, PhaseMode: "3p", Persistent: true})
}

// run steps the site a second at a time and returns the seconds a phase read
// over lineA.
func (s *pairSite) run(d time.Duration, lineA float64) (over int) {
	emit := func(driver string, kind telemetry.DerType, w float64, data []byte) {
		s.store.Update(driver, kind, w, nil, data)
		s.store.Get(driver, kind).UpdatedAt = s.now
		s.store.RecordDriverSuccess(driver)
	}
	for end := s.now.Add(d); s.now.Before(end); {
		s.now = s.now.Add(time.Second)
		s.gridA = s.houseA
		for _, c := range s.chargers {
			for len(c.cmds) > 0 && !c.cmds[0].at.After(s.now) {
				c.applied, c.cmds = c.cmds[0].w, c.cmds[1:]
			}
			if c.evW = c.applied; c.drawFn != nil {
				c.evW = c.drawFn(c.applied)
			}
			s.gridA += c.evW / 690
			emit(c.cfg.DriverName, telemetry.DerEV, c.evW, nil)
		}
		if s.gridA > lineA+0.01 {
			over++
		}
		data, _ := json.Marshal(map[string]float64{"l1_a": s.gridA, "l2_a": s.gridA, "l3_a": s.gridA})
		emit("meter", telemetry.DerMeter, s.gridA*690, data)
		if s.hourly {
			s.st.ObserveSiteImport(s.store)
		}
		s.ctrl.TickWithDispatch(context.Background(), s.now, true)
		s.st.SetEVCommanded(s.mgr.States())
		s.st.SetEVFuseDemands(s.ctrl.FuseDemands())
	}
	return over
}

// A balancing charger may have paused itself when Core cuts it, and then the
// cut takes nothing off the fuse. Core must not wait for it: the other
// charger is cut about as soon as beside an ordinary start/stop charger.
func TestCutOfAPausedBalancingChargerCoversNothing(t *testing.T) {
	for _, houseA := range []float64{10, 12, 14} {
		over := map[bool]int{}
		for _, on := range []bool{false, true} {
			ord, own := ordinaryCharger("a"), balancingCharger("b", on)
			s := newPairSite(25, 0, 1.5, false, ord, own)
			own.drawFn = func(orderW float64) float64 {
				free := math.Min(16, 24-s.houseA-ord.evW/690)
				if orderW <= 0 || free < 6 {
					return 0
				}
				return free * 690
			}
			s.want(ord, 11040)
			s.run(3*time.Minute, 24.5)
			s.want(own, 11040)
			s.run(5*time.Minute, 24.5)
			if on && own.evW == 0 {
				t.Fatal("the balancing charger never charged beside the other one")
			}
			s.houseA = houseA
			over[on] = s.run(10*time.Minute, 24.5)
		}
		t.Logf("house to %.0f A: over the line %d s, %d s with the setting off", houseA, over[true], over[false])
		if over[true] > over[false]+10 {
			t.Errorf("house to %.0f A: over the line for %d s, %d s with the setting off", houseA, over[true], over[false])
		}
	}
}

// Under an import limit every charger runs as with the setting off, in any
// order in the config, with the hour measured or not.
func TestImportLimitTreatsTwoChargersAsBefore(t *testing.T) {
	for _, tc := range []struct {
		name               string
		ceilingW           float64
		ownW, ordW, ordPre float64
	}{
		{"balancing charger wants to run beside an idle one", 9000, 11040, 0, 0},
		{"ordinary charger wants to run beside an idle balancing one", 9000, 0, 11040, 0},
		{"balancing charger joins a running one", 13000, 11040, 4140, 4140},
		{"both want to run", 13000, 11040, 11040, 0},
	} {
		for _, hourly := range []bool{false, true} {
			for _, ownFirst := range []bool{false, true} {
				var got [2][2][]float64
				for i, on := range []bool{false, true} {
					own, ord := balancingCharger("b", on), ordinaryCharger("a")
					chargers := []*pairCharger{ord, own}
					if ownFirst {
						own, ord = balancingCharger("a", on), ordinaryCharger("b")
						chargers = []*pairCharger{own, ord}
					}
					s := newPairSite(35, tc.ceilingW, 1000.0/690, hourly, chargers...)
					s.want(ord, tc.ordPre)
					s.run(3*time.Minute, 34.5)
					s.want(own, tc.ownW)
					s.want(ord, tc.ordW)
					s.run(30*time.Minute, 34.5)
					got[i] = [2][]float64{own.hist, ord.hist}
				}
				if !reflect.DeepEqual(got[0], got[1]) {
					t.Errorf("%s, hourly %v, balancing first %v: orders %v, with the setting off %v", tc.name, hourly, ownFirst, got[1], got[0])
				}
			}
		}
	}
}

// An owner may set and clear an import limit while the car charges. The
// whole step then counts: Core may stop the car once, and starts it again
// when the step fits.
func TestImportLimitSetDuringACharge(t *testing.T) {
	own := balancingCharger("a", true)
	s := newPairSite(25, 0, 8, false, own)
	own.drawFn = func(orderW float64) float64 {
		free := math.Min(16, 24-s.houseA)
		if orderW <= 0 || free < 6 {
			return 0
		}
		return free * 690
	}
	s.want(own, 11040)
	s.run(5*time.Minute, 24.5)
	if own.orderW != 11040 {
		t.Fatalf("order %.0f W before the limit", own.orderW)
	}
	own.hist = nil
	s.st.PeakImportCeilingW = 17000
	over := s.run(20*time.Minute, 24.5)
	set := own.hist
	own.hist = nil
	s.st.PeakImportCeilingW = 0
	over += s.run(20*time.Minute, 24.5)
	t.Logf("orders after the limit is set %v, after it is cleared %v", set, own.hist)
	if len(set) > 2 || len(own.hist) > 0 || own.orderW != 11040 || over > 0 {
		t.Fatalf("orders %v, then %v; %d s over the line", set, own.hist, over)
	}
}
