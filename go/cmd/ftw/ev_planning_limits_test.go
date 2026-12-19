package main

import (
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/configreload"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/mpc"
)

func TestConfiguredEVLimitsReachPlanner(t *testing.T) {
	cfg := &config.Config{Fuse: config.Fuse{MaxAmps: 16, Phases: 3, Voltage: 230}, Loadpoints: []config.Loadpoint{{ID: "garage", PhaseMode: "1p"}}}
	st := loadpoint.State{ID: "garage", MinChargeW: 1380, MaxChargeW: 3680}
	_, _, steps := planningLimitsForLoadpoint(st, &sync.RWMutex{}, cfg, nil)
	if len(steps) != 12 || steps[1] != 1380 || steps[len(steps)-1] != 3680 {
		t.Fatalf("1-phase limits lost on 3-phase site: %v", steps)
	}
	cfg.Loadpoints[0].PhaseMode = "3p"
	st.MinChargeW = 4140
	st.MaxChargeW = 11000
	_, _, steps = planningLimitsForLoadpoint(st, &sync.RWMutex{}, cfg, nil)
	if steps[1] != 4140 || steps[len(steps)-1] != 10350 {
		t.Fatalf("3-phase limits lost: %v", steps)
	}
}

// Device-simulator rig s14: once the car was marked one-phase the plan had
// no charging for it. With the limits main.go gives the planner, the plan
// charges the car in at least one slot at a level Core can order: one of
// the car's levels, three times which is within the charger's range.
func TestOnePhaseCarPlanChargesAtALevelCoreCanOrder(t *testing.T) {
	cfg := &config.Config{Fuse: config.Fuse{MaxAmps: 25, Phases: 3, Voltage: 230}, Loadpoints: []config.Loadpoint{{ID: "garage", PhaseMode: "auto"}}}
	st := loadpoint.State{ID: "garage", MinChargeW: 4140, MaxChargeW: 11000, CarPhases: 1}
	minW, maxW, steps := planningLimitsForLoadpoint(st, &sync.RWMutex{}, cfg, nil)
	start := time.Now().Truncate(15 * time.Minute)
	slots := make([]mpc.Slot, 8)
	for i := range slots {
		slots[i] = mpc.Slot{StartMs: start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli(), LenMin: 15, PriceOre: 100,
			Limits: mpc.PowerLimits{MaxImportW: 17250}}
	}
	p := mpc.Params{Mode: mpc.ModeArbitrage, CapacityWh: 10000, SoCMin: .1, SoCMax: .9, InitialSoC: .5, ChargeEfficiency: 1, DischargeEfficiency: 1,
		Loadpoint: &mpc.LoadpointSpec{ID: "garage", CapacityWh: 60000, Levels: 11, SoCMax: .55, InitialSoC: .5, TargetSoC: .55, TargetSlotIdx: 7,
			PluggedIn: true, ChargeEfficiency: 1, MinChargeW: minW, MaxChargeW: maxW, AllowedStepsW: steps}}
	orderable := func(w float64) bool {
		return w > 0 && slices.ContainsFunc(steps, func(s float64) bool { return math.Abs(s-w) < 1 }) &&
			3*w >= st.MinChargeW && 3*w <= st.MaxChargeW
	}
	if !slices.ContainsFunc(mpc.Optimize(slots, p).Actions, func(a mpc.Action) bool { return orderable(a.LoadpointW) }) {
		t.Fatalf("no slot charges the car at a level Core can order (limits %.0f-%.0f W, levels %v)", minW, maxW, steps)
	}
}

// The planner and the EV controller read the config from their own
// goroutines while a settings save replaces it in place. Run with -race.
func TestEVConfigReadsHoldTheLockDuringReload(t *testing.T) {
	mk := func(n int) *config.Config {
		c := &config.Config{Fuse: config.Fuse{MaxAmps: float64(16 + n%3), Phases: 3, Voltage: 230},
			Loadpoints: []config.Loadpoint{{ID: "garage", PhaseMode: "1p"}}}
		c.Drivers = []config.Driver{{Name: "a"}, {Name: "meter", IsSiteMeter: true}}
		c.Site.WatchdogTimeoutS = 60 + n%2
		return c
	}
	cfg := mk(0)
	cfgMu := &sync.RWMutex{}
	ctrlMu := &sync.Mutex{}
	ctrl := control.NewState(0, 42, "meter")
	st := loadpoint.State{ID: "garage", MinChargeW: 1380, MaxChargeW: 3680}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, read := range []func(){
		func() { planningLimitsForLoadpoint(st, cfgMu, cfg, nil) },
		func() { siteMeterWatchdog(cfgMu, cfg) },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					read()
				}
			}
		}()
	}
	for i := 1; i <= 500; i++ {
		configreload.Apply(cfgMu, cfg, ctrlMu, ctrl, mk(i), nil)
	}
	close(stop)
	wg.Wait()
	if meter, watchdog := siteMeterWatchdog(cfgMu, cfg); meter != "meter" || watchdog != 60*time.Second {
		t.Fatalf("siteMeterWatchdog = %q, %v", meter, watchdog)
	}
}
