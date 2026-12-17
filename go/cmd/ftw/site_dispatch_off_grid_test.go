package main

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The latch closes the gate with its own reason. A gate already shut by a
// stale meter or a setup block keeps the reason that shut it (#2125).
func TestTheGateClosesOffGrid(t *testing.T) {
	if d := (siteDispatchDecision{}).offGrid(true); d.Allowed() || d.Reason != siteDispatchOffGrid {
		t.Fatalf("off grid: %+v", d)
	}
	if d := (siteDispatchDecision{}).offGrid(false); !d.Allowed() {
		t.Fatalf("on grid closed the gate: %+v", d)
	}
	for _, reason := range []string{siteDispatchMeterStale, siteDispatchPhaseCurrentsStale, "setup_measurement_only"} {
		if d := (siteDispatchDecision{Reason: reason}).offGrid(true); d.Reason != reason {
			t.Fatalf("%s off grid: %+v", reason, d)
		}
	}
}

// Off grid FTW sends no entry default: the house is left to the inverter's
// own backup logic. Not for the island, and not for a meter that goes stale
// during it. A meter still stale when the grid is back gets its defaults
// then, once, as on any other day.
func TestOffGridSendsNoEntryDefault(t *testing.T) {
	var tr staleSiteDefaultTracker
	names := []string{"fox", "easee"}
	for _, d := range []siteDispatchDecision{{}, {Reason: siteDispatchMeterStale}} {
		gate := d.offGrid(true)
		if pending, entered, _ := tr.update(gate.owesDefaults(true), "meter", names); entered || len(pending) != 0 {
			t.Fatalf("%q off grid: entered=%v pending=%v", gate.Reason, entered, pending)
		}
	}
	stale := siteDispatchDecision{Reason: siteDispatchMeterStale}.offGrid(false)
	pending, entered, _ := tr.update(stale.owesDefaults(false), "meter", names)
	if !entered || len(pending) != 2 {
		t.Fatalf("stale meter after the grid's return: entered=%v pending=%v", entered, pending)
	}
	if pending, _, _ = tr.update(stale.owesDefaults(false), "meter", names); len(pending) != 0 {
		t.Fatalf("defaulted twice: %v", pending)
	}
}

type fakeV2XForces struct{ forced map[string]bool }

func (f *fakeV2XForces) OffGridForcedDrivers() []string {
	var out []string
	for name := range f.forced {
		out = append(out, name)
	}
	return out
}

func (f *fakeV2XForces) EndOffGridForce(name string) { delete(f.forced, name) }

// A forced V2X charge lasts its session: an unplug ends it, a missing or
// silent reading does not.
func TestForcedV2XEndsWhenTheCarIsUnplugged(t *testing.T) {
	tel := telemetry.NewStore()
	forces := &fakeV2XForces{forced: map[string]bool{"v2x": true, "quiet": true}}
	tel.Update("v2x", telemetry.DerV2X, 3000, nil, []byte(`{"connected":true}`))
	tel.Update("quiet", telemetry.DerV2X, 0, nil, []byte(`{}`))
	endUnpluggedV2XForces(forces, tel)
	if !forces.forced["v2x"] || !forces.forced["quiet"] {
		t.Fatalf("a plugged car lost its force: %v", forces.forced)
	}
	tel.Update("v2x", telemetry.DerV2X, 0, nil, []byte(`{"plug_connected":false}`))
	endUnpluggedV2XForces(forces, tel)
	if forces.forced["v2x"] || !forces.forced["quiet"] {
		t.Fatalf("unplug: %v", forces.forced)
	}
}
