package main

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/gridstate"
)

func TestOffGridGuardHoldsThroughUnknownAndReload(t *testing.T) {
	g := newOffGridGuard()
	on := gridstate.Status{
		State:   gridstate.OnGrid,
		Reports: []gridstate.Report{{Driver: "fox", State: gridstate.OnGrid}},
	}
	if held, _ := g.Observe(on); held || g.Held() {
		t.Fatal("on grid suppressed actuation")
	}
	// The outage debounce has not flipped the site yet. A fresh off-grid
	// report still has to stop writes on this tick, not 30 s later.
	entering := gridstate.Status{
		State:   gridstate.OnGrid,
		Reports: []gridstate.Report{{Driver: "fox", State: gridstate.OffGrid}},
	}
	if held, changed := g.Observe(entering); !held || !changed || !g.Held() {
		t.Fatalf("entry held=%v changed=%v guard=%v", held, changed, g.Held())
	}
	// Config reload restarts the driver and drops its inverter reading.
	// gridstate then reports unknown with no reports. That must not open
	// the few-second window seen on 2026-12-03.
	reloaded := gridstate.Status{State: gridstate.Unknown}
	if held, changed := g.Observe(reloaded); !held || changed || !g.Held() {
		t.Fatalf("reload held=%v changed=%v guard=%v", held, changed, g.Held())
	}
	// A return that has not been confirmed by a fresh on-grid report stays shut.
	if held, _ := g.Observe(gridstate.Status{State: gridstate.OnGrid}); !held {
		t.Fatal("on-grid status with no report released the latch")
	}
	back := gridstate.Status{
		State:   gridstate.OnGrid,
		Reports: []gridstate.Report{{Driver: "fox", State: gridstate.OnGrid}},
	}
	if held, changed := g.Observe(back); held || !changed || g.Held() {
		t.Fatalf("return held=%v changed=%v guard=%v", held, changed, g.Held())
	}
}

func TestOffGridGuardUnknownAtBootDoesNotSuppress(t *testing.T) {
	g := newOffGridGuard()
	if held, changed := g.Observe(gridstate.Status{State: gridstate.Unknown}); held || changed || g.Held() {
		t.Fatalf("boot unknown held=%v changed=%v", held, changed)
	}
}

func TestOffGridClosesAnOpenDispatchGate(t *testing.T) {
	if d := (siteDispatchDecision{}).withOffGrid(true); d.Allowed() || d.Reason != siteDispatchOffGrid {
		t.Fatalf("open gate: %+v", d)
	}
	if d := (siteDispatchDecision{}).withOffGrid(false); !d.Allowed() {
		t.Fatalf("on grid closed the gate: %+v", d)
	}
	// A meter that is already stale keeps its own reason. Writes are still
	// refused by the latch, which the gate reason does not have to repeat.
	stale := siteDispatchDecision{Reason: siteDispatchMeterStale}
	if d := stale.withOffGrid(true); d.Reason != siteDispatchMeterStale {
		t.Fatalf("stale meter: %+v", d)
	}
}
