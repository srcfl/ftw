package loadpoint

import (
	"context"
	"testing"
	"time"
)

// An OCPP limit in amps is per phase, and only a charger that can switch
// drops to one phase when a profile names one. A charger that cannot keeps
// 6 A on all three phases of a three-phase car: 4140 W where Core counted
// 1380 W on one phase. Core runs such a charger on the phases it is wired
// on, whatever Charge now or the loadpoint's auto mode asked for.
func TestChargerThatCannotSwitchPhasesGetsNoOnePhaseOrder(t *testing.T) {
	now := time.Date(2026, 1, 10, 19, 0, 0, 0, time.UTC)
	holds := map[string]ManualHold{
		"charge now 1p":      {PowerW: 1380, PhaseMode: "1p"},
		"charge now auto":    {PowerW: 1380, PhaseMode: "auto"},
		"charge now bare":    {PowerW: 2000},
		"charge now 1p 32 A": {PowerW: 7360, PhaseMode: "1p"},
	}
	for name, hold := range holds {
		for _, fixed := range []bool{true, false} {
			cfg := Config{ID: "garage", DriverName: "cp", MinChargeW: 1380, MaxChargeW: 11040, PhaseMode: "auto"}
			samples := map[string]EVSample{cfg.DriverName: {Connected: true, RequestActive: true}}
			sender := &fakeSender{}
			c := newTestController(t, []Config{cfg}, nil, samples, sender)
			c.SetSiteFuse(SiteFuse{MaxAmps: 25, Voltage: 230, PhaseCnt: 3})
			c.SetPhasesFixed(func(driver string) bool { return fixed && driver == "cp" })
			hold.Persistent, hold.StartedAt, hold.UpdatedAt = true, now, now
			c.SetManualHold(cfg.ID, hold)
			c.Tick(context.Background(), now)
			command, ok := lastSetCurrent(sender.calls)
			if !ok {
				t.Fatalf("%s, fixed %v: no command", name, fixed)
			}
			counted := c.FuseConfigs()[0].PhaseMode
			if fixed {
				if command.phaseMode != "3p" || counted != "3p" {
					t.Errorf("%s on a charger that cannot switch: sent %q, counted %q; want 3p for both",
						name, command.phaseMode, counted)
				}
				// Below 6 A on three phases the order cannot run: a selection
				// is a ceiling, never raised.
				if want := map[bool]float64{true: 7360, false: 0}[hold.PowerW >= 4140]; command.power != want {
					t.Errorf("%s on a charger that cannot switch: %.0f W, want %.0f", name, command.power, want)
				}
				continue
			}
			if command.phaseMode == "3p" {
				t.Errorf("%s on a charger that switches: sent 3p, want its own phases", name)
			}
		}
	}
}

// A charger wired on one phase stays on one: its maximum cannot reach 6 A
// on three, so Core already runs it as a one-phase charger.
func TestFixPhasesKeepsTheWiredPhases(t *testing.T) {
	site := SiteFuse{MaxAmps: 25, Voltage: 230, PhaseCnt: 3}
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{MaxChargeW: 11040}, "3p"},
		{Config{MaxChargeW: 11040, PhaseMode: "auto"}, "3p"},
		{Config{MaxChargeW: 11040, PhaseMode: "1p"}, "1p"},
		{Config{MaxChargeW: 3680}, "1p"},
		{Config{MaxChargeW: 3680, PhaseMode: "auto"}, "1p"},
	} {
		got := FixPhases(tc.cfg, site)
		if got.PhaseMode != tc.want || !got.PhasesFixed {
			t.Errorf("FixPhases(%+v) = %q (fixed %v), want %q", tc.cfg, got.PhaseMode, got.PhasesFixed, tc.want)
		}
		if PhaseFor(got.PhaseMode, 1380, defaultPhaseSplitW) != map[string]int{"1p": 1, "3p": 3}[tc.want] {
			t.Errorf("FixPhases(%+v): a 1380 W order counts %d phases", tc.cfg, PhaseFor(got.PhaseMode, 1380, defaultPhaseSplitW))
		}
	}
	if got := FixPhases(Config{MaxChargeW: 7360, PhaseMode: "auto"}, SiteFuse{MaxAmps: 32, Voltage: 230, PhaseCnt: 1}); got.PhaseMode != "auto" {
		t.Errorf("one-phase site: mode %q, want it left alone", got.PhaseMode)
	}
}
