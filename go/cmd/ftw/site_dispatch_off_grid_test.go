package main

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/gridstate"
)

// Islanded, the gate closes with its own reason: every driver then gets its
// autonomous default once and the chargers stand down, as for a stale
// meter. A gate already shut keeps the reason that shut it (#2125).
func TestTheGateClosesOffGrid(t *testing.T) {
	off := gridstate.Status{State: gridstate.OffGrid}
	if d := (siteDispatchDecision{}).offGrid(off); d.Allowed() || d.Reason != siteDispatchOffGrid {
		t.Fatalf("off grid: %+v", d)
	}
	stale := siteDispatchDecision{Reason: siteDispatchMeterStale}
	if d := stale.offGrid(off); d.Reason != siteDispatchMeterStale {
		t.Fatalf("a stale meter off grid: %+v", d)
	}
	for _, st := range []gridstate.State{gridstate.OnGrid, gridstate.Unknown} {
		if d := (siteDispatchDecision{}).offGrid(gridstate.Status{State: st}); !d.Allowed() {
			t.Fatalf("%s closed the gate: %+v", st, d)
		}
	}
}

// Entering off grid defaults every driver once, and the grid's return
// clears the latch for the next outage.
func TestOffGridDefaultsEachDriverOnce(t *testing.T) {
	var tr staleSiteDefaultTracker
	names := []string{"fox", "easee"}
	pending, entered, _ := tr.update(true, "meter", names)
	if !entered || len(pending) != 2 {
		t.Fatalf("entered=%v pending=%v", entered, pending)
	}
	if pending, _, _ = tr.update(true, "meter", names); len(pending) != 0 {
		t.Fatalf("defaulted again while off grid: %v", pending)
	}
	if _, _, recovered := tr.update(false, "meter", names); !recovered {
		t.Fatal("the grid's return did not clear the latch")
	}
}
