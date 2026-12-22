package control

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestJoinedEVWaitsForMeasuredBatteryBackoffThenResumes(t *testing.T) {
	for _, desiredEVW := range []float64{4140, 10350} {
		t.Run(fmt.Sprintf("%.0fW", desiredEVW), func(t *testing.T) {
			now := time.Now().Truncate(time.Second)
			const houseW = 5000.0
			actualBattery, actualEV := 8000.0, 0.0
			config := loadpoint.Config{ID: "garage", DriverName: "charger", MinChargeW: 4140, MaxChargeW: desiredEVW,
				PhaseMode: "3p", AllowedStepsW: []float64{0, 4140, 4830, 5520, 6210, 6900, 7590, 8280, 8970, 9660, 10350}}
			mgr := loadpoint.NewManager()
			mgr.Load([]loadpoint.Config{config})
			store := telemetry.NewStore()
			dir := SlotDirective{SlotStart: now, SlotEnd: now.Add(15 * time.Minute), BatteryEnergyWh: 2500, Strategy: "arbitrage"}
			st := newStateWithEnergyDispatch(dir, "meter")
			st.clock = func() time.Time { return now }
			st.SiteFuseAmps, st.SiteFuseVoltage, st.SiteFusePhases, st.SiteFuseSafetyA = 25, 230, 3, 1
			st.SlewEnabled = false
			st.DriverLimits = map[string]PowerLimits{"pixii": {MaxChargeW: 10000, MaxDischargeW: 10000}}
			var sampledPhaseA float64
			controller := loadpoint.NewController(mgr,
				func(time.Time) (loadpoint.Directive, bool) { return loadpoint.Directive{}, false },
				func(string) (loadpoint.EVSample, bool) {
					return loadpoint.EVSample{Connected: true, RequestActive: true, PowerW: actualEV, PowerAt: now, SessionWhUnavailable: true}, true
				},
				func(_ context.Context, _ string, payload []byte) error {
					var cmd struct {
						Action string  `json:"action"`
						PowerW float64 `json:"power_w"`
					}
					if err := json.Unmarshal(payload, &cmd); err != nil {
						return err
					}
					if cmd.Action == "ev_set_current" {
						actualEV = cmd.PowerW
						// The physical battery may ignore a reduction. Check this at
						// the EV send, before a later battery command can conceal it.
						if phase := (houseW + actualBattery + actualEV) / 690; phase > 24.001 {
							t.Fatalf("EV spent unmeasured battery relief: %.1f A", phase)
						}
					}
					return nil
				})
			controller.SetSiteFuse(loadpoint.SiteFuse{MaxAmps: 25, Voltage: 230, PhaseCnt: 3})
			controller.SetManualHold(config.ID, loadpoint.ManualHold{PowerW: desiredEVW, PhaseMode: "3p", Persistent: true})
			controller.SetFuseEVMax(func() (float64, bool) { return EVFuseBudget(store, st, mgr.States(), controller.FuseConfigs(), 17250) })
			controller.SetFusePhaseRoomA(func() (float64, bool) { return EVFusePhaseRoomA(st) })
			emit := func(driver string, kind telemetry.DerType, watts float64) {
				d := map[string]any{"control_power_available": true, "control_power_observed_at": now.Format(time.RFC3339Nano)}
				if kind == telemetry.DerMeter {
					d["l1_a"], d["l2_a"], d["l3_a"] = sampledPhaseA, sampledPhaseA, sampledPhaseA
				}
				if kind == telemetry.DerEV {
					d["power_max_age_s"] = 5 // A local charger that answers within seconds.
				}
				data, _ := json.Marshal(d)
				soc := .5
				store.Update(driver, kind, watts, &soc, data)
				store.Get(driver, kind).UpdatedAt = now
				store.RecordDriverSuccess(driver)
			}
			var obeyedAt, resumedAt time.Time
			for tick := 0; tick < 30; tick++ {
				now = now.Add(5 * time.Second)
				if tick == 3 {
					actualBattery, obeyedAt = 0, now // Only now does the battery obey.
				}
				sampledPhaseA = (houseW + actualBattery + actualEV) / 690
				emit("pixii", telemetry.DerBattery, actualBattery)
				emit(config.DriverName, telemetry.DerEV, actualEV)
				emit("meter", telemetry.DerMeter, houseW+actualBattery+actualEV)
				controller.TickWithDispatch(context.Background(), now, true)
				st.SetEVCommanded(mgr.States())
				st.SetEVFuseDemands(controller.FuseDemands())
				targets := ComputeDispatch(store, st, caps(map[string]float64{"pixii": 15000}), 17250)
				if len(targets) != 1 || targets[0].TargetW > 16560-houseW-desiredEVW+.001 {
					t.Fatalf("tick %d: battery did not yield to the EV: %+v", tick, targets)
				}
				if actualEV > 0 && resumedAt.IsZero() {
					resumedAt = now
				}
				if !obeyedAt.IsZero() {
					actualBattery = math.Max(0, targets[0].TargetW)
				}
				if (houseW+actualBattery+actualEV)/690 > 24.001 {
					t.Fatalf("tick %d: battery took the EV's headroom: EV %.0f battery %.0f W", tick, actualEV, actualBattery)
				}
			}
			if resumedAt.IsZero() || resumedAt.Sub(obeyedAt) < evRestartDwell {
				t.Fatalf("EV resumed at %v, battery obeyed at %v: want a %v dwell on measured room", resumedAt, obeyedAt, evRestartDwell)
			}
			if actualEV < desiredEVW {
				t.Fatalf("EV stuck at %.0f W after recovery", actualEV)
			}
		})
	}
}

// Whatever the EV guard may still allow, our battery orders keep the total
// inside 24 A, in either order of arrival.
func TestEVBatteryCommandOrdersStayWithinMeasuredHeadroom(t *testing.T) {
	rng := rand.New(rand.NewSource(1667))
	for sample := 0; sample < 300; sample++ {
		house := rng.Float64() * 5000
		first, second := rng.Float64()*4000, rng.Float64()*4000
		ev := rng.Float64() * 3000
		grid := house + first + second + ev
		requestedEV := rng.Float64() * 11040
		actualEV := math.Max(ev, math.Min(requestedEV, ev+16560-grid))
		amps := grid / 690
		store, state := evSplitFixture(t, grid, []float64{amps, amps, amps}, requestedEV, "3p")
		sent(state, "ev", ev)
		sent(state, "first", first)
		sent(state, "second", second)
		out := clampEVBatteryHeadroom([]DispatchTarget{{Driver: "first", TargetW: rng.Float64() * 10000}, {Driver: "second", TargetW: rng.Float64() * 10000}}, store, state, 17250)
		for _, order := range [][2]int{{0, 1}, {1, 0}} {
			batteries := [2]float64{first, second}
			for _, i := range order {
				// A battery may ignore a reduction while its sibling obeys.
				batteries[i] = math.Max(batteries[i], out[i].TargetW)
				if total := house + actualEV + batteries[0] + batteries[1]; total > 16560.001 {
					t.Fatalf("sample %d order %v: grid %.1f W exceeds 24 A; before %.1f W targets %+v", sample, order, total, grid, out)
				}
			}
		}
	}
}

// Battery orders the meter may not show yet, the EV cap and new battery
// orders share one physical budget.
func TestEVBatteryPendingAndNewOrdersShareOnePhysicalBudget(t *testing.T) {
	rng := rand.New(rand.NewSource(1668))
	for sample := 0; sample < 300; sample++ {
		house, first, second, ev := rng.Float64()*3000, rng.Float64()*2000, rng.Float64()*2000, rng.Float64()*2000
		grid := house + first + second + ev
		pendingFirst := first + rng.Float64()*(16560-grid)
		pendingSecond := second + rng.Float64()*(16560-grid-(pendingFirst-first))
		requestedEV := rng.Float64() * 11040
		amps := grid / 690
		store, state := evSplitFixture(t, grid, []float64{amps, amps, amps}, requestedEV, "3p")
		sent(state, "ev", ev)
		sent(state, "first", first, pendingFirst)
		sent(state, "second", second, pendingSecond)
		points := []loadpoint.State{{ID: "car", DriverName: "car", PluggedIn: true, CommandedKnown: true, CommandedW: ev}}
		capW, _ := EVFuseBudget(store, state, points, []loadpoint.Config{{ID: "car", DriverName: "car", PhaseMode: "3p"}}, 17250)
		actualEV := math.Max(ev, math.Min(requestedEV, capW))
		out := clampEVBatteryHeadroom([]DispatchTarget{{Driver: "first", TargetW: rng.Float64() * 10000}, {Driver: "second", TargetW: rng.Float64() * 10000}}, store, state, 17250)
		worst := house + actualEV + math.Max(pendingFirst, out[0].TargetW) + math.Max(pendingSecond, out[1].TargetW)
		if worst > 16560.001 {
			t.Fatalf("sample %d: old/new battery orders and EV reach %.1f W; pending %.1f/%.1f EV %.1f targets %+v", sample, worst, pendingFirst, pendingSecond, actualEV, out)
		}
	}
}

// evBatterySite runs the EV guard and battery dispatch together, as main.go
// does: charger tick first, then battery dispatch, then the next reading.
type evBatterySite struct {
	t                *testing.T
	now              time.Time
	store            *telemetry.Store
	state            *State
	mgr              *loadpoint.Manager
	ctrl             *loadpoint.Controller
	houseW, batteryW float64
	evW              float64
	commands, offers []evTimed
	maxGridW         float64
	chargerDelay     time.Duration
	carMaxW          float64       // 0: the car takes its whole offer
	batteryDelay     time.Duration // 0: the battery follows within a tick
	batteryCommands  []evTimed
	meterW, targetW  []evTimed // every site reading and battery target
	batteryOffline   bool      // the battery reports nothing and gets no target
}

func newEVBatterySite(t *testing.T, houseW float64) *evBatterySite {
	t.Helper()
	return newEVBatterySiteAt(t, houseW, time.Now().Truncate(time.Second))
}

func newEVBatterySiteAt(t *testing.T, houseW float64, start time.Time) *evBatterySite {
	t.Helper()
	s := &evBatterySite{t: t, now: start, store: telemetry.NewStore(), houseW: houseW, chargerDelay: 5 * time.Second}
	config := loadpoint.Config{ID: "garage", DriverName: "charger", MinChargeW: 4140, MaxChargeW: 10350,
		PhaseMode: "3p", AllowedStepsW: []float64{0, 4140, 4830, 5520, 6210, 6900, 7590, 8280, 8970, 9660, 10350}}
	s.mgr = loadpoint.NewManager()
	s.mgr.Load([]loadpoint.Config{config})
	dir := SlotDirective{SlotStart: s.now, SlotEnd: s.now.Add(time.Hour), BatteryEnergyWh: 10000, Strategy: "arbitrage"}
	s.state = newStateWithEnergyDispatch(dir, "meter")
	s.state.clock = func() time.Time { return s.now }
	s.state.SiteFuseAmps, s.state.SiteFuseVoltage, s.state.SiteFusePhases, s.state.SiteFuseSafetyA = 25, 230, 3, 1
	s.state.SlewEnabled = false
	s.state.DriverLimits = map[string]PowerLimits{"pixii": {MaxChargeW: 10000, MaxDischargeW: 10000}}
	s.state.batteryPhase = threePhase("pixii")
	s.ctrl = loadpoint.NewController(s.mgr,
		func(time.Time) (loadpoint.Directive, bool) { return loadpoint.Directive{}, false },
		func(string) (loadpoint.EVSample, bool) {
			return loadpoint.EVSample{Connected: true, RequestActive: true, PowerW: s.evW, PowerAt: s.now, SessionWhUnavailable: true}, true
		},
		func(_ context.Context, _ string, payload []byte) error {
			var cmd struct {
				Action string  `json:"action"`
				PowerW float64 `json:"power_w"`
			}
			if err := json.Unmarshal(payload, &cmd); err != nil {
				return err
			}
			if cmd.Action == "ev_set_current" {
				s.offers = append(s.offers, evTimed{s.now, cmd.PowerW})
				s.commands = append(s.commands, evTimed{s.now.Add(s.chargerDelay), cmd.PowerW})
			}
			return nil
		})
	s.ctrl.SetSiteFuse(loadpoint.SiteFuse{MaxAmps: 25, Voltage: 230, PhaseCnt: 3})
	s.ctrl.SetManualHold(config.ID, loadpoint.ManualHold{PowerW: 10350, PhaseMode: "3p", Persistent: true})
	s.ctrl.SetFuseEVMax(func() (float64, bool) {
		return EVFuseBudget(s.store, s.state, s.mgr.States(), s.ctrl.FuseConfigs(), 17250)
	})
	s.ctrl.SetFusePhaseRoomA(func() (float64, bool) { return EVFusePhaseRoomA(s.state) })
	return s
}

func (s *evBatterySite) gridW() float64 { return s.houseW + s.batteryW + s.evW }

func (s *evBatterySite) emit(driver string, kind telemetry.DerType, watts float64) {
	d := map[string]any{"control_power_available": true, "control_power_observed_at": s.now.Format(time.RFC3339Nano)}
	if kind == telemetry.DerMeter {
		a := watts / 690
		d["l1_a"], d["l2_a"], d["l3_a"] = a, a, a
	}
	data, _ := json.Marshal(d)
	soc := .5
	s.store.Update(driver, kind, watts, &soc, data)
	s.store.Get(driver, kind).UpdatedAt = s.now
	s.store.RecordDriverSuccess(driver)
}

func (s *evBatterySite) step() {
	s.now = s.now.Add(time.Second)
	for len(s.commands) > 0 && !s.commands[0].at.After(s.now) {
		s.evW, s.commands = s.commands[0].w, s.commands[1:]
		if s.carMaxW > 0 {
			s.evW = math.Min(s.evW, s.carMaxW)
		}
	}
	for len(s.batteryCommands) > 0 && !s.batteryCommands[0].at.After(s.now) {
		s.batteryW, s.batteryCommands = s.batteryCommands[0].w, s.batteryCommands[1:]
	}
	s.maxGridW = math.Max(s.maxGridW, s.gridW())
	s.meterW = append(s.meterW, evTimed{s.now, s.gridW()})
	if !s.batteryOffline {
		s.emit("pixii", telemetry.DerBattery, s.batteryW)
	}
	s.emit("charger", telemetry.DerEV, s.evW)
	s.emit("meter", telemetry.DerMeter, s.gridW())
	s.state.ObserveSiteImport(s.store)
	s.ctrl.TickWithDispatch(context.Background(), s.now, true)
	s.state.SetEVCommanded(s.mgr.States())
	s.state.SetEVFuseDemands(s.ctrl.FuseDemands())
	targets := ComputeDispatch(s.store, s.state, caps(map[string]float64{"pixii": 15000}), 17250)
	if s.batteryOffline {
		if len(targets) != 0 {
			s.t.Fatalf("offline battery got targets %+v", targets)
		}
		return
	}
	if len(targets) != 1 {
		s.t.Fatalf("targets %+v", targets)
	}
	s.targetW = append(s.targetW, evTimed{s.now, targets[0].TargetW})
	if s.batteryDelay <= 0 {
		s.batteryW = targets[0].TargetW // A local battery follows within a tick.
		return
	}
	s.batteryCommands = append(s.batteryCommands, evTimed{s.now.Add(s.batteryDelay), targets[0].TargetW})
}

func (s *evBatterySite) run(d time.Duration) {
	for end := s.now.Add(d); s.now.Before(end); {
		s.step()
	}
}

func (s *evBatterySite) offer() float64 {
	if len(s.offers) == 0 {
		return 0
	}
	return s.offers[len(s.offers)-1].w
}

func (s *evBatterySite) hourLimitW() float64 {
	limitW, _, _ := s.state.importHourLimitsW()
	return limitW
}

func since(log []evTimed, at time.Time) []evTimed {
	for i, e := range log {
		if !e.at.Before(at) {
			return log[i:]
		}
	}
	return nil
}

// A 2 kW house step lands while the battery and the car both charge. EV
// first: the car must not stop and the battery must yield. The battery
// answers within a tick, inside the fuse's heat budget, so the car keeps its
// offer; a car that is cut must get back to it within a minute.
func TestEVFirstHouseStepWhileBatteryAndEVCharge(t *testing.T) {
	s := newEVBatterySite(t, 3000)
	s.run(3*time.Minute + 30*time.Second)
	low, high := math.Inf(1), math.Inf(-1)
	for range 30 {
		s.step()
		low, high = math.Min(low, s.batteryW), math.Max(high, s.batteryW)
	}
	if high-low > 1 {
		t.Fatalf("battery hunts under a steady load: %.0f..%.0f W", low, high)
	}
	evBefore, batteryBefore := s.offer(), s.batteryW
	if evBefore != 10350 || batteryBefore <= 0 {
		t.Fatalf("setup: EV %.0f W battery %.0f W", evBefore, batteryBefore)
	}
	stepAt := s.now
	s.houseW += 2000
	var lowest float64 = evBefore
	var backAt time.Time
	for s.now.Sub(stepAt) < 3*time.Minute {
		s.step()
		lowest = math.Min(lowest, s.offer())
		if backAt.IsZero() && lowest < evBefore && s.offer() == evBefore {
			backAt = s.now
		}
	}
	back := "never cut"
	if !backAt.IsZero() {
		back = "back after " + backAt.Sub(stepAt).String()
	}
	t.Logf("EV %.0f -> lowest %.0f W, %s; battery %.0f -> %.0f W", evBefore, lowest, back, batteryBefore, s.batteryW)
	if lowest <= 0 {
		t.Fatal("the house step stopped the car")
	}
	if s.batteryW > batteryBefore-2000+.01 {
		t.Fatalf("battery %.0f -> %.0f W did not yield the step", batteryBefore, s.batteryW)
	}
	if lowest < evBefore && (backAt.IsZero() || backAt.Sub(stepAt) > time.Minute) {
		t.Fatalf("EV not back at %.0f W within a minute (now %.0f W)", evBefore, s.offer())
	}
	if s.gridW() > 16560.01 {
		t.Fatalf("grid %.0f W above 24 A after the step", s.gridW())
	}
}

// newIdleBatteryEVSite starts at a clock hour with the battery planned idle,
// so only the fuse guard moves it.
func newIdleBatteryEVSite(t *testing.T, houseW, ceilingW float64) *evBatterySite {
	t.Helper()
	start := time.Date(2026, 10, 17, 16, 0, 0, 0, time.Local)
	s := newEVBatterySiteAt(t, houseW, start)
	s.state.PeakImportCeilingW = ceilingW
	idle := SlotDirective{SlotStart: start, SlotEnd: start.Add(time.Hour), Strategy: "arbitrage"}
	s.state.SlotDirective = func(time.Time) (SlotDirective, bool) { return idle, true }
	return s
}

// A sunny afternoon under a 7.5 kW import ceiling: PV covers the house and
// 3 kW of the car, so the car draws 9,660 W, more than the ceiling.
func newCeilingEVSite(t *testing.T) *evBatterySite {
	t.Helper()
	s := newIdleBatteryEVSite(t, -3000, 7500)
	s.run(5 * time.Minute)
	if s.offer() != 9660 || s.evW != 9660 || s.batteryW != 0 {
		t.Fatalf("setup: offer %.0f W draw %.0f W battery %.0f W", s.offer(), s.evW, s.batteryW)
	}
	return s
}

// #1674, Göran (segran2: Easee Cloud, Pixii, 25 A), 17 Oct 2026 14:22:38
// UTC. An overage of the import ceiling stopped the car, and in the same
// tick the battery's fuse guard discharged for the same watts. When the stop
// reached the meter the battery was still discharging, and the site exported
// about 4 kW for ~10 s. The hour's budget waits for the stop we commanded,
// so the battery leaves those watts alone and nothing swings into export.
func TestCeilingOverageLeftToCommandedEVCutDoesNotExport(t *testing.T) {
	s := newCeilingEVSite(t)
	s.chargerDelay, s.batteryDelay = 10*time.Second, 3*time.Second
	stepAt := s.now
	s.houseW += 7000 // The sun goes and the sauna starts: 13,660 W.
	s.run(40 * time.Second)
	lowestMeter, lowestBattery := math.Inf(1), math.Inf(1)
	for _, m := range since(s.meterW, stepAt) {
		lowestMeter = math.Min(lowestMeter, m.w)
	}
	for _, b := range since(s.targetW, stepAt) {
		lowestBattery = math.Min(lowestBattery, b.w)
	}
	t.Logf("offer %.0f W; lowest meter %.0f W, lowest battery target %.0f W", s.offer(), lowestMeter, lowestBattery)
	if s.offer() != 0 || s.evW != 0 {
		t.Fatalf("the car did not stop: offer %.0f W draw %.0f W", s.offer(), s.evW)
	}
	if lowestMeter < 0 {
		t.Fatalf("the site exported %.0f W when the car's stop landed", -lowestMeter)
	}
	if lowestBattery < 0 {
		t.Fatalf("the battery discharged %.0f W for watts the car's stop removes", -lowestBattery)
	}
	if s.maxGridW > 16560 {
		t.Fatalf("grid %.0f W over the fuse while waiting for the car", s.maxGridW)
	}
	// The stop went out on the first reading over the ceiling.
	for _, m := range since(s.meterW, stepAt.Add(time.Second+s.chargerDelay)) {
		if m.w > 7500 {
			t.Fatalf("%v: meter %.0f W after the car's stop landed", m.at.Sub(stepAt), m.w)
		}
	}
}

// A cut may hold the hour's overage for evSettle and no longer. A charger
// that has not followed by then leaves the overage to the battery until the
// cut shows.
func TestCeilingOverageGetsBatteryReliefWhenEVCutIsLate(t *testing.T) {
	s := newCeilingEVSite(t)
	s.chargerDelay = time.Minute
	stepAt := s.now
	s.houseW += 7000
	s.run(time.Minute) // The stop lands one second later.
	reliefBy := stepAt.Add(time.Second + evSettle)
	t.Logf("battery %.0f W from %v; meter %.0f W", since(s.targetW, reliefBy)[0].w, reliefBy.Sub(stepAt), s.gridW())
	for _, b := range since(s.targetW, reliefBy) {
		if b.w >= 0 {
			t.Fatalf("%v: no battery relief %v after the stop was sent (target %.0f W)", b.at.Sub(stepAt), b.at.Sub(stepAt.Add(time.Second)), b.w)
		}
	}
	for _, m := range since(s.meterW, reliefBy.Add(time.Second)) {
		if m.w > s.hourLimitW()+50 {
			t.Fatalf("%v: meter %.0f W, the battery did not hold the hour's limit of %.0f W", m.at.Sub(stepAt), m.w, s.hourLimitW())
		}
	}
}

// A cut that has reached the meter removes nothing more. A new overage
// after it gets battery relief as soon as the smoothed reading shows it.
func TestCeilingOverageAfterTheCutShowsGetsBatteryRelief(t *testing.T) {
	s := newCeilingEVSite(t)
	s.houseW += 7000
	s.run(15 * time.Second) // The stop landed after 5 s.
	if s.evW != 0 || s.gridW() > 7500 {
		t.Fatalf("setup: draw %.0f W meter %.0f W", s.evW, s.gridW())
	}
	stepAt := s.now
	s.houseW += 4500 // 8,500 W, over the hour's limit with the car off.
	s.run(6 * time.Second)
	t.Logf("battery %.0f W after 2 s; meter %.0f W, limit %.0f W", since(s.targetW, stepAt.Add(2*time.Second))[0].w, s.gridW(), s.hourLimitW())
	for _, b := range since(s.targetW, stepAt.Add(2*time.Second)) {
		if b.w >= 0 {
			t.Fatalf("%v: no battery relief for an overage no cut removes (target %.0f W)", b.at.Sub(stepAt), b.w)
		}
	}
	if s.gridW() > s.hourLimitW()+50 {
		t.Fatalf("meter %.0f W over the hour's limit of %.0f W", s.gridW(), s.hourLimitW())
	}
}

// The car takes 2 kW of a 10,350 W offer, so a cut only lowers the offer.
// The overage may wait evSettle for the first cut, not again for the stop
// that follows it.
func TestCeilingOverageWaitsOnceWhenTheCarDrawsLessThanItsOffer(t *testing.T) {
	s := newIdleBatteryEVSite(t, -3000, 7500)
	s.carMaxW = 2000
	s.run(5 * time.Minute)
	if s.offer() != 10350 || s.evW != 2000 {
		t.Fatalf("setup: offer %.0f W draw %.0f W", s.offer(), s.evW)
	}
	stepAt := s.now
	s.houseW += 12600 // 11,600 W, a cut's worth over the hour's limit.
	s.run(time.Minute)
	reliefBy := stepAt.Add(time.Second + evSettle)
	t.Logf("offer %.0f W; battery %.0f W from %v", s.offer(), since(s.targetW, reliefBy)[0].w, reliefBy.Sub(stepAt))
	for _, b := range since(s.targetW, reliefBy) {
		if b.w >= 0 {
			t.Fatalf("%v: no battery relief after the overage waited %v (target %.0f W)", b.at.Sub(stepAt), evSettle, b.w)
		}
	}
	for _, m := range since(s.meterW, reliefBy.Add(time.Second)) {
		if m.w > s.hourLimitW()+50 {
			t.Fatalf("%v: meter %.0f W, the battery did not hold the hour's limit of %.0f W", m.at.Sub(stepAt), m.w, s.hourLimitW())
		}
	}
}

// The fuse never waits for a car. A house step past the heat budget's
// instant limit (31 A on the 25 A fuse) cuts the car at once and gets
// battery relief on the first reading, which it keeps until the car's cut
// shows on the meter. Then the battery lets go, and nothing exports. What it
// lets go is our own raise, counted as on its way for evSettle, so the last
// part goes once the first has had that time to show.
func TestFuseOverageGetsBatteryReliefUntilEVCutShows(t *testing.T) {
	s := newIdleBatteryEVSite(t, 3000, 0)
	s.run(5 * time.Minute)
	if s.offer() != 10350 || s.batteryW != 0 {
		t.Fatalf("setup: offer %.0f W battery %.0f W", s.offer(), s.batteryW)
	}
	stepAt := s.now
	s.houseW += 8000 // 21,350 W, 31 A on each phase.
	s.run(time.Second + s.chargerDelay + evSettle + 5*time.Second)
	cutShows := stepAt.Add(time.Second + s.chargerDelay)
	t.Logf("first battery target %.0f W; offer %.0f W", since(s.targetW, stepAt.Add(time.Second))[0].w, s.offer())
	for _, b := range since(s.targetW, stepAt.Add(time.Second)) {
		if b.at.Before(cutShows) && b.w >= 0 {
			t.Fatalf("%v: no battery relief before the car's cut shows (target %.0f W)", b.at.Sub(stepAt), b.w)
		}
	}
	for _, m := range since(s.meterW, stepAt.Add(2*time.Second)) {
		if m.w > 17250 || m.w < 0 {
			t.Fatalf("%v: meter %.0f W, want within the 25 A breaker and no export", m.at.Sub(stepAt), m.w)
		}
	}
	if s.offer() >= 10350 || s.batteryW != 0 {
		t.Fatalf("after the cut: offer %.0f W battery %.0f W, want a cut car and an idle battery", s.offer(), s.batteryW)
	}
	// The car's rise never counts the battery's relief as room. A car that
	// rose into it kept the battery feeding it 650 W at the 24 A line for
	// as long as the house load stayed.
	for range 10 {
		s.run(time.Minute)
		if s.batteryW != 0 || s.gridW()/690 > 24+1e-6 {
			t.Fatalf("%v: offer %.0f W battery %.0f W, %.2f A on each phase; want an idle battery under the 24 A line",
				s.now.Sub(stepAt), s.offer(), s.batteryW, s.gridW()/690)
		}
	}
	if s.offer() != 5520 {
		t.Fatalf("offer %.0f W, want 5,520 W: 8 A beside 16 A of house under the 24 A line", s.offer())
	}
}

// The only battery goes offline in the middle of fuse relief and drops to
// 0 W; then the house load falls. Its relief counts whole until the default
// mode Core sent it can have reached the meter, and then it ends: the car
// gets back up to the 24 A line instead of being held below it for as long
// as the battery stays offline.
func TestOfflineBatteryReliefEndsAfterSettle(t *testing.T) {
	s := newIdleBatteryEVSite(t, 3000, 0)
	s.run(5 * time.Minute)
	stepAt := s.now
	s.houseW += 8000
	s.run(3 * time.Second)
	reliefW := -s.batteryW
	if reliefW <= 0 || s.state.batteryFuseRelief["pixii"] <= 0 {
		t.Fatalf("setup: battery %.0f W relief %v", s.batteryW, s.state.batteryFuseRelief)
	}
	s.store.DriverHealthMut("pixii").SetOffline()
	s.batteryOffline, s.batteryW = true, 0
	offlineAt := s.now
	for s.now.Sub(offlineAt) < evSettle-time.Second {
		s.step()
		if got := s.state.evFuseReliefW(s.store); math.Abs(got-reliefW) > 1e-6 {
			t.Fatalf("%v after offline: relief %.0f W, want the whole %.0f W", s.now.Sub(offlineAt), got, reliefW)
		}
	}
	s.run(time.Minute - s.now.Sub(stepAt))
	s.houseW -= 4000 // 7,000 W of house.
	s.run(9 * time.Minute)
	t.Logf("offer %.0f W, %.2f A on each phase, relief %v", s.offer(), s.gridW()/690, s.state.batteryFuseRelief)
	if got := s.state.evFuseReliefW(s.store); got != 0 {
		t.Fatalf("relief %.0f W still counted %v after offline", got, s.now.Sub(offlineAt))
	}
	if s.offer() != 8970 || s.gridW()/690 > 24+1e-6 {
		t.Fatalf("offer %.0f W at %.2f A, want 8,970 W: 13 A beside 10.1 A of house under the 24 A line", s.offer(), s.gridW()/690)
	}
}

// Two batteries: "b2" goes offline holding 1500 W of fuse relief while
// "bat" stays online. Its relief counts whole for evSettle and then ends,
// whether dispatch sits in the deadband and sends nothing or sends "bat" a
// command every tick. Before, a quiet dispatch kept it for as long as the site
// stayed quiet, and a command dropped it on the first tick.
func TestOfflineBatteryReliefEndsBesideAnOnlineBattery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		gridW float64
	}{
		{"deadband", 0},
		{"commanded", 3000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, state, caps := setupPerPhase(tc.gridW, 6, 6, 6, 0.6, 10000)
			soc := 0.6
			store.Update("b2", telemetry.DerBattery, -1500, &soc, nil)
			caps["b2"] = 15200
			state.DriverLimits["b2"] = PowerLimits{MaxChargeW: 10000, MaxDischargeW: 10000}
			state.Mode = ModeSelfConsumption
			now := time.Now()
			state.clock = func() time.Time { return now }
			state.batteryFuseRelief = map[string]float64{"b2": 1500}
			store.DriverHealthMut("b2").SetOffline()
			commands := 0
			for start := now; now.Sub(start) < 2*time.Minute; {
				now = now.Add(time.Second)
				store.Update("meter", telemetry.DerMeter, tc.gridW, nil, []byte(`{"l1_a":6,"l2_a":6,"l3_a":6}`))
				store.Get("meter", telemetry.DerMeter).UpdatedAt = now
				store.DriverHealthMut("meter").RecordSuccess()
				store.Update("bat", telemetry.DerBattery, 0, &soc, nil)
				store.Get("bat", telemetry.DerBattery).UpdatedAt = now
				store.DriverHealthMut("bat").RecordSuccess()
				if len(ComputeDispatch(store, state, caps, 11040)) > 0 {
					commands++
				}
				// The first dispatch, a second in, finds b2 offline.
				want := 0.0
				if now.Sub(start) <= evSettle {
					want = 1500
				}
				if got := state.evFuseReliefW(store); got != want {
					t.Fatalf("%v offline, %d commands: relief %.0f W, want %.0f W (%v)", now.Sub(start), commands, got, want, state.batteryFuseRelief)
				}
			}
			if (commands > 0) != (tc.gridW != 0) {
				t.Fatalf("setup: %d dispatches with a command", commands)
			}
		})
	}
}

// The battery goes offline while it holds fuse relief. Its relief counts whole
// for evSettle and then ends, whatever the mode is then: Idle and Charge
// answer before the rest of the dispatch, and so does the holdoff. The mode
// may also change while the clock runs. Core kept the relief for good in that
// case, and the car stayed 5 A below a line it could reach; in Idle and
// Charge from the start it dropped the relief at once (srcfl/ftw#1935).
func TestOfflineBatteryReliefEndsInEveryMode(t *testing.T) {
	plan := ModePlannerArbitrage
	for _, tc := range []struct {
		name          string
		before, after Mode
		holdoffS      int
	}{
		{"plan", plan, plan, 0},
		{"plan, five seconds between dispatches", plan, plan, 5},
		{"idle", ModeIdle, ModeIdle, 0},
		{"charge", ModeCharge, ModeCharge, 0},
		{"to idle", plan, ModeIdle, 0},
		{"to charge", plan, ModeCharge, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdleBatteryEVSite(t, 3000, 0)
			s.run(5 * time.Minute)
			s.state.Mode = tc.before
			s.houseW += 8000
			s.run(3 * time.Second)
			reliefW := s.state.batteryFuseRelief["pixii"]
			if reliefW <= 0 {
				t.Fatalf("setup: battery %.0f W, relief %v", s.batteryW, s.state.batteryFuseRelief)
			}
			s.store.DriverHealthMut("pixii").SetOffline()
			s.batteryOffline = true
			s.state.MinDispatchIntervalS, s.state.ControlIntervalS = tc.holdoffS, 1
			for since := time.Second; since < time.Minute; since += time.Second {
				s.step()
				if since == 5*time.Second {
					s.state.Mode = tc.after
				}
				// The first dispatch, a second in, finds it offline.
				want := 0.0
				if since <= evSettle {
					want = reliefW
				}
				if got := s.state.evFuseReliefW(s.store); math.Abs(got-want) > 1e-6 {
					t.Fatalf("%v offline: relief %.0f W, want %.0f W", since, got, want)
				}
			}
		})
	}
}

// The battery goes offline in relief, its relief ends, it comes back and
// takes new relief, and it goes offline again. The second offline period
// counts the new relief whole for evSettle: Core ordered that discharge a
// second ago, and the old offline clock must not end it at once.
func TestReturningBatteryReliefCountsWholeAgain(t *testing.T) {
	s := newIdleBatteryEVSite(t, 3000, 0)
	s.run(5 * time.Minute)
	s.houseW += 8000
	s.run(3 * time.Second)
	if s.state.batteryFuseRelief["pixii"] <= 0 {
		t.Fatalf("setup: no relief %v", s.state.batteryFuseRelief)
	}
	s.store.DriverHealthMut("pixii").SetOffline()
	s.batteryOffline, s.batteryW = true, 0
	s.run(2 * time.Minute)
	if got := s.state.evFuseReliefW(s.store); got != 0 {
		t.Fatalf("first offline period: relief %.0f W still counted", got)
	}
	s.batteryOffline = false
	s.run(2 * time.Minute)
	s.houseW += 2000
	s.run(3 * time.Second)
	reliefW := s.state.batteryFuseRelief["pixii"]
	if reliefW <= 0 {
		t.Fatalf("setup: no new relief, battery %.0f W relief %v", s.batteryW, s.state.batteryFuseRelief)
	}
	s.store.DriverHealthMut("pixii").SetOffline()
	s.batteryOffline = true
	offlineAt := s.now
	for s.now.Sub(offlineAt) < evSettle-time.Second {
		s.step()
		if got := s.state.evFuseReliefW(s.store); math.Abs(got-reliefW) > 1e-6 {
			t.Fatalf("%v into the second offline period: relief %.0f W, want the whole %.0f W", s.now.Sub(offlineAt), got, reliefW)
		}
	}
}

// Relief is only the discharge the fuse guard added: a cancelled charge or
// the planner's own discharge stays out of it. Whether the planner's
// discharge is room for the car is evBatteryDischargeW's call.
func TestFuseReliefIsOnlyAddedDischarge(t *testing.T) {
	s := &State{}
	s.recordFuseRelief(
		[]DispatchTarget{{Driver: "idle", TargetW: 0}, {Driver: "planned", TargetW: -1000}, {Driver: "charge", TargetW: 2000}, {Driver: "flip", TargetW: 300}},
		[]DispatchTarget{{Driver: "idle", TargetW: -650}, {Driver: "planned", TargetW: -1650}, {Driver: "charge", TargetW: 500}, {Driver: "flip", TargetW: -200}},
	)
	want := map[string]float64{"idle": 650, "planned": 650, "flip": 200}
	if len(s.batteryFuseRelief) != len(want) {
		t.Fatalf("relief %v, want %v", s.batteryFuseRelief, want)
	}
	for d, w := range want {
		if got := s.batteryFuseRelief[d]; math.Abs(got-w) > 1e-9 {
			t.Fatalf("relief %v, want %v", s.batteryFuseRelief, want)
		}
	}
}

// The car's room counts a battery's relief only as far as a live reading
// shows it. An offline battery's cached discharge is no reading: its whole
// relief counts, since Core can no longer hold that discharge.
func TestEVFuseReliefReadsOnlyLiveBatteries(t *testing.T) {
	store := telemetry.NewStore()
	store.Update("live", telemetry.DerBattery, -500, nil, nil)
	store.DriverHealthMut("live").RecordSuccess()
	store.Update("offline", telemetry.DerBattery, -500, nil, nil)
	store.DriverHealthMut("offline").RecordSuccess()
	store.DriverHealthMut("offline").SetOffline()
	s := &State{batteryFuseRelief: map[string]float64{"live": 2000, "offline": 2000, "unread": 300}}
	// live: min(2000, 500); offline and unread: the whole relief.
	if got := s.evFuseReliefW(store); math.Abs(got-(500+2000+300)) > 1e-9 {
		t.Fatalf("relief %.0f W, want 2,800 W", got)
	}
}

// Only the hour's import limit leaves watts to an EV cut, only those the cut
// removes, and only during the first evSettle of the overage it was sent
// for. The fuse acts on every reading, on each phase too.
func TestFuseReliefLeavesOnlyCeilingWattsToCommandedEVCut(t *testing.T) {
	now := time.Date(2026, 10, 17, 16, 30, 0, 0, time.Local)
	hotPhase := json.RawMessage(`{"l1_a":25,"l2_a":18,"l3_a":18}`)
	cases := []struct {
		name              string
		gridW, commandedW float64
		overFor           time.Duration // 0: the meter shows no run over the limit
		data              json.RawMessage
		wantW             float64
	}{
		{"ceiling overage the stop removes", 13660, 0, 5 * time.Second, nil, 0},
		{"fuse overage", 18000, 0, 5 * time.Second, nil, 18000 - 16560},
		{"phase over the fuse", 13660, 0, 5 * time.Second, hotPhase, (25 - 24) * 230 * 3},
		{"ceiling overage beyond the cut", 13660, 4140, 5 * time.Second, nil, 13660 - 7500 - (9660 - 4140)},
		{"no cut", 13660, 9660, 5 * time.Second, nil, 13660 - 7500},
		{"overage older than evSettle", 13660, 0, evSettle, nil, 13660 - 7500},
		{"cut sent before this overage", 13660, 0, 0, nil, 13660 - 7500},
	}
	for _, tc := range cases {
		st := NewState(0, 0, "meter")
		st.clock = func() time.Time { return now }
		st.SiteFuseAmps, st.SiteFuseVoltage, st.SiteFusePhases, st.SiteFuseSafetyA = 25, 230, 3, 1
		st.PeakImportCeilingW = 7500
		if tc.overFor > 0 {
			st.evLimit.overSince, st.evLimit.overOffers = now.Add(-tc.overFor), map[string]float64{"easee": 9660}
		}
		st.SetEVCommanded([]loadpoint.State{{ID: "car", DriverName: "easee", PluggedIn: true, CommandedKnown: true, CommandedW: tc.commandedW}})
		targets := []DispatchTarget{{Driver: "pixii"}}
		store := telemetry.NewStore()
		soc := 0.5
		store.Update("pixii", telemetry.DerBattery, 0, &soc, nil)
		store.DriverHealthMut("pixii").RecordSuccess()
		batteries := map[string]*telemetry.DerReading{"pixii": store.Get("pixii", telemetry.DerBattery)}
		meter := &telemetry.DerReading{SmoothedW: tc.gridW, Data: tc.data}
		got := fuseReliefFromSnapshot(targets, batteries, meter, phaseSample{meter: meter, totalW: meter.RawW, store: store}, st, 17250)
		if math.Abs(math.Max(0, got)-tc.wantW) > 1e-6 {
			t.Errorf("%s: relief %.0f W, want %.0f W", tc.name, got, tc.wantW)
		}
	}
}

// Two managed cars charge under the hour's ceiling, and one is unplugged
// during an overage. Its offer leaves the pool, but no cut of ours removed
// it, and the meter may already show it. The battery must not wait for it,
// though it still waits for a cut sent to the car that stays.
func TestUnpluggedCarIsNoCutTheBatteryWaitsFor(t *testing.T) {
	now := time.Date(2026, 10, 17, 16, 30, 0, 0, time.Local)
	st := NewState(0, 0, "meter")
	st.clock = func() time.Time { return now }
	st.SiteFuseAmps, st.SiteFuseVoltage, st.SiteFusePhases, st.SiteFuseSafetyA = 25, 230, 3, 1
	st.PeakImportCeilingW = 7500
	store := telemetry.NewStore()
	configs := []loadpoint.Config{
		{ID: "a", DriverName: "easee-a", PhaseMode: "3p", MinChargeW: 4140},
		{ID: "b", DriverName: "easee-b", PhaseMode: "3p", MinChargeW: 4140},
	}
	// One control tick: the meter reads gridW, the guard steps on the cars'
	// offers, the controller leaves car a at aAfterW, then the battery asks
	// for relief.
	tick := func(gridW float64, bPlugged bool, aAfterW float64) float64 {
		now = now.Add(time.Second)
		a := gridW / 690
		data, _ := json.Marshal(map[string]any{"l1_a": a, "l2_a": a, "l3_a": a})
		store.Update("meter", telemetry.DerMeter, gridW, nil, data)
		store.Get("meter", telemetry.DerMeter).UpdatedAt = now
		store.RecordDriverSuccess("meter")
		points := []loadpoint.State{
			{ID: "a", DriverName: "easee-a", PluggedIn: true, CommandedKnown: true, CommandedW: 5520},
			{ID: "b", DriverName: "easee-b", PluggedIn: bPlugged, CommandedKnown: true, CommandedW: 5520},
		}
		EVFuseBudget(store, st, points, configs, 17250)
		points[0].CommandedW = aAfterW
		st.SetEVCommanded(points)
		targets := []DispatchTarget{{Driver: "pixii"}}
		batteries := map[string]*telemetry.DerReading{"pixii": {}}
		return math.Max(0, fuseReliefFromSnapshot(targets, batteries, &telemetry.DerReading{SmoothedW: gridW}, phaseSample{}, st, 17250))
	}
	// 400 W over the ceiling, less than a step: the guard waits.
	if got := tick(7900, true, 5520); math.Abs(got-400) > 1e-6 {
		t.Fatalf("first overage: relief %.0f W, want 400 W", got)
	}
	// Car b is unplugged and the house adds 6 kW: 880 W over, no cut sent.
	if got := tick(7900-5520+6000, false, 5520); math.Abs(got-880) > 1e-6 {
		t.Fatalf("after car b left: relief %.0f W, want 880 W; pending cut %.0f W", got, st.pendingEVCutW())
	}
	// 2,000 W over, and car a is stopped: that cut may still wait.
	if got := tick(9500, false, 0); got != 0 {
		t.Fatalf("after car a's stop: relief %.0f W, want 0 W", got)
	}
}

// Core stops car a during an overage of the hour's ceiling, and car b is
// unplugged 5 s later, before a's stop reaches the meter. b leaving is no
// cut of ours, but a's stop still is: the battery keeps waiting for it, and
// the site does not export when it lands.
func TestCutOnStayingCarStillWaitsWhenAnotherLeaves(t *testing.T) {
	start := time.Date(2026, 10, 17, 16, 30, 0, 0, time.Local)
	now := start
	st := NewState(0, 0, "meter")
	st.clock = func() time.Time { return now }
	st.SiteFuseAmps, st.SiteFuseVoltage, st.SiteFusePhases, st.SiteFuseSafetyA = 25, 230, 3, 1
	st.PeakImportCeilingW = 7500
	store := telemetry.NewStore()
	configs := []loadpoint.Config{
		{ID: "a", DriverName: "easee-a", PhaseMode: "3p", MinChargeW: 4140},
		{ID: "b", DriverName: "easee-b", PhaseMode: "3p", MinChargeW: 4140},
	}
	const houseW = 2000
	batteryW, lowestMeter := 0.0, math.Inf(1)
	for tick := 0; tick < 15; tick++ {
		now = start.Add(time.Duration(tick) * time.Second)
		bPlugged := tick < 5
		aDrawW, bDrawW := 10350.0, 4140.0
		if tick >= 10 {
			aDrawW = 0 // a's stop, sent on the first tick, lands 10 s later.
		}
		if !bPlugged {
			bDrawW = 0
		}
		gridW := houseW + aDrawW + bDrawW + batteryW
		lowestMeter = math.Min(lowestMeter, gridW)
		a := gridW / 690
		data, _ := json.Marshal(map[string]any{"l1_a": a, "l2_a": a, "l3_a": a})
		store.Update("meter", telemetry.DerMeter, gridW, nil, data)
		store.Get("meter", telemetry.DerMeter).UpdatedAt = now
		store.RecordDriverSuccess("meter")
		aOfferW := 10350.0 // a's offer before this tick
		if tick > 0 {
			aOfferW = 0
		}
		points := []loadpoint.State{
			{ID: "a", DriverName: "easee-a", PluggedIn: true, CommandedKnown: true, CommandedW: aOfferW},
			{ID: "b", DriverName: "easee-b", PluggedIn: bPlugged, CommandedKnown: true, CommandedW: 4140},
		}
		EVFuseBudget(store, st, points, configs, 17250)
		points[0].CommandedW = 0 // Core stops car a on the first tick.
		st.SetEVCommanded(points)
		targets := []DispatchTarget{{Driver: "pixii"}}
		batteries := map[string]*telemetry.DerReading{"pixii": {SmoothedW: batteryW}}
		relief := fuseReliefFromSnapshot(targets, batteries, &telemetry.DerReading{SmoothedW: gridW}, phaseSample{}, st, 17250)
		batteryW = -math.Max(0, relief) // The battery follows within a tick.
		if batteryW < 0 && tick < 10 {
			t.Fatalf("%ds: battery %.0f W for watts a's stop removes; pending cut %.0f W", tick, batteryW, st.pendingEVCutW())
		}
	}
	if lowestMeter < 0 {
		t.Fatalf("the site exported %.0f W when a's stop landed", -lowestMeter)
	}
}
