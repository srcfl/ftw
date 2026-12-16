package loadpoint

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
)

func TestOwnBalancingChargerWaitsAsAccepted(t *testing.T) {
	now := time.Now()
	hold := ManualHold{PowerW: 11040, StartedAt: now.Add(-10 * time.Minute), UpdatedAt: now.Add(-10 * time.Minute)}
	st := State{Phases: 3, VoltageV: 230, CommandedKnown: true, CommandedW: 11040, CommandedReason: "manual_hold",
		ManualCommandUpdatedAt: hold.UpdatedAt, OwnBalancing: true}
	ch := ChargerReading{Known: true, UpdatedAt: now, LimitA: 16, LimitKnown: true}
	if m := ManualStatusFrom(hold, true, st, ch, now); m.State != ManualAccepted {
		t.Fatalf("after 10 min at 0 W: %s", m.State)
	}
	ch.NoPowerSince, ch.NoPowerAt = now.Add(-20*time.Minute), now
	if m := ManualStatusFrom(hold, true, st, ch, now); m.State != ManualNotDrawing {
		t.Fatalf("after 20 min at 0 W: %s", m.State)
	}
	ch.NoPowerSince, ch.NoPowerAt, st.OwnBalancing = time.Time{}, time.Time{}, false
	if m := ManualStatusFrom(hold, true, st, ch, now); m.State != ManualNotDrawing {
		t.Fatalf("an ordinary charger after 10 min at 0 W: %s", m.State)
	}
}

// A charger that balances its own load stops by itself when the house leaves
// it too little. That is no interruption until it has lasted 15 minutes.
func TestOwnBalancingPauseIsNoInterruption(t *testing.T) {
	for _, tc := range []struct {
		own   bool
		after time.Duration
		want  int
	}{{true, 10 * time.Minute, 0}, {true, 20 * time.Minute, 1}, {false, 10 * time.Minute, 1}} {
		r := newSessionRig(t)
		r.mgr.Load([]Config{{ID: "garage", VehicleCapacityWh: 60_000, MinChargeW: 11040, MaxChargeW: 11040, OwnBalancing: tc.own}})
		for _, part := range []struct {
			w float64
			d time.Duration
		}{{8000, 15 * time.Minute}, {0, tc.after}} {
			for end := r.now.Add(part.d); r.now.Before(end); {
				r.mgr.SetCommanded("garage", 11040, "plan")
				r.tick(10*time.Second, true, part.w, 0, true)
			}
		}
		if _, got := r.log.counts(); got != tc.want {
			t.Errorf("own balancing %v, %v at 0 W: %d interruptions, want %d", tc.own, tc.after, got, tc.want)
		}
	}
}

// The order stays the whole step, with the fuse's room beside it; under 6 A
// per phase the order is 0 W. A second charger gets what is left over 6 A.
func TestOwnBalancingOrderUnderTheFuseCap(t *testing.T) {
	for _, tc := range []struct {
		capW, wantW, wantOther float64
	}{{4139, 0, 0}, {4140, 11040, 0}, {9000, 11040, 4830}, {20000, 11040, 11040}} {
		m := NewManager()
		m.Load([]Config{
			{ID: "a", DriverName: "zappi", PhaseMode: "3p", MinChargeW: 11040, MaxChargeW: 11040, AllowedStepsW: []float64{0, 11040}, OwnBalancing: true, FuseStartW: 4140},
			{ID: "b", DriverName: "easee", PhaseMode: "3p", MinChargeW: 4830, MaxChargeW: 11040},
		})
		sent := map[string]map[string]any{}
		c := NewController(m, func(time.Time) (Directive, bool) { return Directive{}, false },
			func(string) (EVSample, bool) { return EVSample{Connected: true, RequestActive: true}, true },
			func(_ context.Context, driver string, payload []byte) error {
				var cmd map[string]any
				if err := json.Unmarshal(payload, &cmd); err != nil {
					return err
				}
				if cmd["action"] == "ev_set_current" {
					sent[driver] = cmd
				}
				return nil
			})
		c.SetSiteFuse(SiteFuse{MaxAmps: 25, Voltage: 230, PhaseCnt: 3})
		c.SetFuseEVMax(func() (float64, bool) { return tc.capW, true })
		for _, id := range []string{"a", "b"} {
			c.SetManualHold(id, ManualHold{PowerW: 11040, PhaseMode: "3p", Persistent: true})
		}
		c.Tick(context.Background(), time.Now())
		if got := sent["zappi"]["power_w"]; got != tc.wantW {
			t.Errorf("cap %.0f W: order %v W, want %.0f", tc.capW, got, tc.wantW)
		}
		if capA, ok := sent["zappi"]["cap_amps_per_phase"].(float64); ok != (tc.wantW > 0) || ok && capA < 6 {
			t.Errorf("cap %.0f W: cap_amps_per_phase %v", tc.capW, sent["zappi"]["cap_amps_per_phase"])
		}
		if got, _ := sent["easee"]["power_w"].(float64); tc.wantOther == 0 && got != 0 || tc.wantOther > 0 && (got < 4830 || got > tc.capW-4140) {
			t.Errorf("cap %.0f W: the other charger got %.0f W", tc.capW, got)
		}
		var demand float64
		for _, d := range c.FuseDemands() {
			if d.DriverName == "zappi" {
				demand = d.PowerW
			}
		}
		if demand != 4140 {
			t.Errorf("fuse demand %.0f W, want 4140", demand)
		}
	}
}

// While an import limit is set the whole step counts, in every view of the
// loadpoint the fuse limit reads, and the charger still balances its load.
func TestImportLimitCountsTheWholeStep(t *testing.T) {
	m := NewManager()
	m.Load([]Config{{ID: "a", DriverName: "zappi", PhaseMode: "3p", MinChargeW: 11040, MaxChargeW: 11040,
		AllowedStepsW: []float64{0, 11040}, OwnBalancing: true, FuseStartW: 4140}})
	limited := true
	var order any
	c := NewController(m, func(time.Time) (Directive, bool) { return Directive{}, false },
		func(string) (EVSample, bool) { return EVSample{Connected: true, RequestActive: true}, true },
		func(_ context.Context, _ string, payload []byte) error {
			var cmd map[string]any
			err := json.Unmarshal(payload, &cmd)
			if cmd["action"] == "ev_set_current" {
				order = cmd["power_w"]
			}
			return err
		})
	c.SetSiteFuse(SiteFuse{MaxAmps: 25, Voltage: 230, PhaseCnt: 3})
	c.SetFuseEVMax(func() (float64, bool) { return 9000, true })
	c.SetImportLimited(func() bool { return limited })
	c.SetManualHold("a", ManualHold{PowerW: 11040, PhaseMode: "3p", Persistent: true})
	for _, tc := range []struct {
		limited       bool
		startW, order float64
	}{{true, 0, 0}, {false, 4140, 11040}, {true, 0, 0}} {
		limited = tc.limited
		c.Tick(context.Background(), time.Now())
		st, _ := m.State("a")
		if cfg := m.Configs()[0]; cfg.FuseStartW != tc.startW || st.FuseStartW != tc.startW || m.States()[0].FuseStartW != tc.startW || !cfg.OwnBalancing || !st.OwnBalancing {
			t.Fatalf("import limit %v: config %+v, state starts on %.0f W", tc.limited, cfg, st.FuseStartW)
		}
		if order != tc.order {
			t.Fatalf("import limit %v: order %v W, want %.0f", tc.limited, order, tc.order)
		}
	}
}

// The step of a charger rated at the main fuse or over it fits the site's
// own limit at any voltage, so Charge now runs it.
func TestOwnBalancingStepFitsTheSiteLimit(t *testing.T) {
	for _, fuseA := range []float64{16, 20, 25, 35} {
		for dv := 2200; dv <= 2500; dv++ {
			v := float64(dv) / 10
			c := config.Config{Fuse: config.Fuse{MaxAmps: fuseA, Voltage: v, Phases: 3}, Drivers: []config.Driver{{Name: "a",
				Lua: "home_assistant_charger.lua", Config: map[string]any{"on_off": true, "max_a": 40, "own_load_balancing": true}}}}
			f := c.FixedChargers()["a"]
			lp := config.Loadpoint{DriverName: "a", PhaseMode: "3p", MinChargeW: f.StepW, MaxChargeW: f.StepW, AllowedStepsW: []float64{0, f.StepW}}
			cfg := Config{PhaseMode: "3p", MinChargeW: f.StepW, MaxChargeW: f.StepW, AllowedStepsW: lp.AllowedStepsW, OwnBalancing: true, FuseStartW: f.FuseStartW(lp)}
			w, why := clampManualPowerOn(cfg, ManualHold{PowerW: f.StepW, PhaseMode: "3p"}, SiteFuse{MaxAmps: fuseA, Voltage: v, PhaseCnt: 3}, "3p")
			if w != f.StepW || cfg.FuseStartW == 0 {
				t.Fatalf("%.0f A at %.1f V: step %v W starts on %v W, Charge now orders %v W (%s)", fuseA, v, f.StepW, cfg.FuseStartW, w, why)
			}
		}
	}
}
