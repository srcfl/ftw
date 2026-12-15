package sitelogic

import (
	"testing"
	"time"
)

func TestGate(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	fresh := func(name string) Metric { return Metric{Name: name, Value: 10, UpdatedAt: now} }
	phases := []Metric{fresh("meter_l1_a"), fresh("meter_l2_a"), fresh("meter_l3_a")}
	base := GateInput{Meter: "meter", MeterSeen: true, MeterUpdatedAt: now, FuseAmps: 16, Phases: 3, PhaseMetrics: phases, Timeout: time.Minute, Now: now}

	cases := []struct {
		name string
		edit func(*GateInput)
		want string
	}{
		{"fresh", func(*GateInput) {}, GateReady},
		{"no meter configured", func(in *GateInput) { in.Meter, in.MeterSeen = "", false }, GateReady},
		{"meter never seen", func(in *GateInput) { in.MeterSeen = false }, GateMeterStale},
		{"meter past timeout", func(in *GateInput) { in.MeterUpdatedAt = now.Add(-61 * time.Second) }, GateMeterStale},
		{"meter at timeout", func(in *GateInput) { in.MeterUpdatedAt = now.Add(-time.Minute) }, GateReady},
		{"phase currents never sent", func(in *GateInput) { in.PhaseMetrics = nil }, GateReady},
		{"one phase missing", func(in *GateInput) { in.PhaseMetrics = phases[:2] }, GatePhaseCurrentsStale},
		{"one phase stale", func(in *GateInput) {
			in.PhaseMetrics = []Metric{phases[0], phases[1], {Name: "meter_l3_a", UpdatedAt: now.Add(-2 * time.Minute)}}
		}, GatePhaseCurrentsStale},
		{"no fuse, phases ignored", func(in *GateInput) { in.FuseAmps, in.PhaseMetrics = 0, phases[:1] }, GateReady},
		{"single-phase fuse", func(in *GateInput) { in.Phases, in.PhaseMetrics = 1, phases[:1] }, GateReady},
	}
	for _, c := range cases {
		in := base
		c.edit(&in)
		if got := EvaluateGate(in).Reason; got != c.want {
			t.Errorf("%s: reason %q, want %q", c.name, got, c.want)
		}
	}
}

func TestGateDecisionModifiers(t *testing.T) {
	open := GateDecision{}
	if got := open.OffGrid(true).Reason; got != GateOffGrid {
		t.Errorf("off grid: %q", got)
	}
	if got := open.FrozenMeter(true).Reason; got != GateMeterStale {
		t.Errorf("frozen: %q", got)
	}
	phase := GateDecision{Reason: GatePhaseCurrentsStale}
	if got := phase.OffGrid(true).FrozenMeter(true).Reason; got != GatePhaseCurrentsStale {
		t.Errorf("a closed gate kept its reason: %q", got)
	}
	if phase.OwesDefaults(true) || !phase.OwesDefaults(false) || open.OwesDefaults(false) {
		t.Error("defaults are owed only by a closed gate off the off-grid latch")
	}
}

func TestDefaultTrackerDefaultsOncePerSpell(t *testing.T) {
	var tr DefaultTracker
	if p, entered, _ := tr.Update(true, "meter", []string{"a", "b"}); !entered || len(p) != 2 {
		t.Fatalf("entry: pending %v entered %v", p, entered)
	}
	if p, _, _ := tr.Update(true, "meter", []string{"a", "b", "c"}); len(p) != 1 || p[0] != "c" {
		t.Fatalf("a driver added while closed: %v", p)
	}
	if _, _, recovered := tr.Update(false, "meter", nil); !recovered {
		t.Fatal("recovery not reported")
	}
	if p, entered, _ := tr.Update(true, "meter", []string{"a"}); !entered || len(p) != 1 {
		t.Fatalf("a new spell defaults again: %v %v", p, entered)
	}
	if p, entered, _ := tr.Update(true, "other", []string{"a"}); !entered || len(p) != 1 {
		t.Fatalf("a new site meter starts a new spell: %v %v", p, entered)
	}
}

func TestBatteryPowerLimits(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	l, w := BatteryPowerLimits(0, 3000, nil, nil)
	if l.ChargeCap() != MaxCommandW || l.DischargeCap() != 3000 || len(w) != 0 {
		t.Errorf("driver limits: %+v %v", l, w)
	}
	l, w = BatteryPowerLimits(4000, 4000, f(0), f(2000))
	if l.ChargeCap() != 0 || l.DischargeCap() != 2000 || len(w) != 0 {
		t.Errorf("0 W override closes charge: %+v %v", l, w)
	}
	l, w = BatteryPowerLimits(4000, 4000, f(0), f(0))
	if l.ChargeCap() != 4000 || l.DischargeCap() != 4000 || len(w) != 1 || !w[0].BothZero {
		t.Errorf("both-zero ignored: %+v %v", l, w)
	}
	l, w = BatteryPowerLimits(4000, 0, f(-1), nil)
	if l.ChargeCap() != 4000 || len(w) != 1 || w[0].Field != "max_charge_w" || w[0].RetainedW != 4000 {
		t.Errorf("negative ignored: %+v %v", l, w)
	}
}

// Moved from cmd/ftw (TestEvaluateSiteDispatchFreshnessRejectsStalePhaseCurrents).
func TestPhaseCurrentsRejectsAStalePhase(t *testing.T) {
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	metrics := []Metric{
		{Name: "meter_l1_a", Value: 8, UpdatedAt: now},
		{Name: "meter_l2_a", Value: 9, UpdatedAt: now.Add(-2 * time.Minute)},
		{Name: "meter_l3_a", Value: 7, UpdatedAt: now},
	}
	amps, available, fresh := PhaseCurrents(metrics, 3, time.Minute, now)
	if !available {
		t.Fatal("phase telemetry should be available")
	}
	if fresh {
		t.Fatalf("phase telemetry unexpectedly fresh: %v", amps)
	}
}
