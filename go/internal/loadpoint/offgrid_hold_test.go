package loadpoint

import (
	"context"
	"testing"
	"time"
)

func TestOffGridHoldStandsChargersDownAtZero(t *testing.T) {
	sender := &fakeSender{}
	cfg := reasonLoadpoint()
	samples := map[string]EVSample{cfg.DriverName: {Connected: true, PowerW: 7000, RequestActive: true}}
	c := newTestController(t, []Config{cfg}, nil, samples, sender)
	c.SetOffGridHold(true)

	c.TickWithDispatch(context.Background(), time.Now(), false)

	// The one admitted write: hold the charger at 0 W, with no phase change.
	if len(sender.calls) != 1 || sender.calls[0].action != "ev_set_current" || sender.calls[0].power != 0 || sender.calls[0].phaseMode != "" {
		t.Fatalf("off-grid stand-down: %+v", sender.calls)
	}
	st, ok := c.manager.State(cfg.ID)
	if !ok || !st.PluggedIn || st.CommandedReason != "off_grid" {
		t.Fatalf("observation did not keep the plugged-in car at off_grid: %+v", st)
	}

	// A closed gate without the hold still stands the charger down at 0 W,
	// and names the stale meter rather than the island.
	c.SetOffGridHold(false)
	c.TickWithDispatch(context.Background(), time.Now().Add(time.Second), false)
	last := sender.calls[len(sender.calls)-1]
	if last.action != "ev_set_current" || last.power != 0 || last.phaseMode != "" {
		t.Fatalf("stale-meter standdown: %+v", sender.calls)
	}
	st, _ = c.manager.State(cfg.ID)
	if st.CommandedReason != "site_meter_stale" {
		t.Fatalf("stale reason: %+v", st)
	}
}

// fakeForce is the registry's forced-charge set.
type fakeForce struct{ forced map[string]bool }

func (f *fakeForce) OffGridForced(driver string) bool { return f.forced[driver] }
func (f *fakeForce) EndOffGridForce(driver string)    { delete(f.forced, driver) }

func forcedSite(t *testing.T) (*Controller, *fakeSender, *fakeForce, Config, Config, map[string]EVSample) {
	t.Helper()
	sender := &fakeSender{}
	garage := reasonLoadpoint()
	carport := reasonLoadpoint()
	carport.ID, carport.DriverName = "carport", "zap"
	samples := map[string]EVSample{
		garage.DriverName:  {Connected: true, PowerW: 0, RequestActive: true},
		carport.DriverName: {Connected: true, PowerW: 0, RequestActive: true},
	}
	c := newTestController(t, []Config{garage, carport}, nil, samples, sender)
	force := &fakeForce{forced: map[string]bool{garage.DriverName: true}}
	c.SetOffGridForce(force)
	c.SetOffGridHold(true)
	c.SetStandDownReason("off_grid")
	c.SetManualHold(garage.ID, ManualHold{PowerW: 11000, Persistent: true})
	c.SetManualHold(carport.ID, ManualHold{PowerW: 11000, Persistent: true})
	return c, sender, force, garage, carport, samples
}

func callsTo(calls []sentCommand, driver string) []sentCommand {
	var out []sentCommand
	for _, call := range calls {
		if call.driver == driver {
			out = append(out, call)
		}
	}
	return out
}

// Off grid, the operator forced one charger: it takes its manual hold as an
// ordinary charge, without any phase field, and says why. Every other
// charger stays at the plain 0 W hold, its own manual hold or not.
func TestOffGridForcedChargerChargesAlone(t *testing.T) {
	c, sender, _, garage, carport, _ := forcedSite(t)
	c.TickWithDispatch(context.Background(), time.Now(), false)

	got := callsTo(sender.calls, garage.DriverName)
	if len(got) == 0 {
		t.Fatalf("forced charger got nothing: %+v", sender.calls)
	}
	for _, call := range got {
		if call.phaseMode != "" || call.phaseSplitW != 0 || call.minPhaseHoldS != 0 {
			t.Fatalf("forced charge carried a phase field: %+v", call)
		}
	}
	set, ok := lastSetCurrent(got)
	if !ok || set.power <= 0 {
		t.Fatalf("forced charge did not charge: %+v", got)
	}
	if w, r := commandedReason(t, c, garage.ID); w <= 0 || r != "off_grid_forced" {
		t.Fatalf("forced: want (>0, off_grid_forced), got (%.0f, %q)", w, r)
	}
	h, _ := c.GetManualHold(garage.ID, time.Now())
	st, _ := c.manager.State(garage.ID)
	if m := ManualStatusFrom(h, true, st, ChargerReading{}, time.Now()); !m.OffGridForced || m.CommandedW != st.CommandedW || m.LimitReason != "" {
		t.Fatalf("manual status of a forced charge: %+v", m)
	}
	other := callsTo(sender.calls, carport.DriverName)
	if len(other) != 1 || other[0].action != "ev_set_current" || other[0].power != 0 || other[0].phaseMode != "" {
		t.Fatalf("unforced charger: %+v", other)
	}
	if _, r := commandedReason(t, c, carport.ID); r != "off_grid" {
		t.Fatalf("unforced reason %q", r)
	}
}

// A stale meter during the island blinds the fuse clamps: the forced
// charger stands down with the rest, for the meter's reason.
func TestOffGridForceWaitsForAFreshMeter(t *testing.T) {
	c, sender, force, garage, _, _ := forcedSite(t)
	c.SetStandDownReason("site_meter_stale")
	c.TickWithDispatch(context.Background(), time.Now(), false)
	got := callsTo(sender.calls, garage.DriverName)
	if len(got) != 1 || got[0].power != 0 {
		t.Fatalf("forced charger under a stale meter: %+v", got)
	}
	if _, r := commandedReason(t, c, garage.ID); r != "site_meter_stale" {
		t.Fatalf("reason %q", r)
	}
	if !force.forced[garage.DriverName] {
		t.Fatal("a stale meter ended the force; only its session or the grid does")
	}
}

// The force ends with its session: Pause clears the hold, and so does an
// unplug. The charger is back at 0 W and stays there.
func TestOffGridForceEndsWithTheSession(t *testing.T) {
	now := time.Now()
	c, sender, force, garage, _, samples := forcedSite(t)
	c.ClearManualHold(garage.ID) // Pause
	c.TickWithDispatch(context.Background(), now, false)
	if force.forced[garage.DriverName] {
		t.Fatal("pause left the force in place")
	}
	if got := callsTo(sender.calls, garage.DriverName); len(got) != 1 || got[0].power != 0 {
		t.Fatalf("after pause: %+v", got)
	}

	c, _, force, garage, _, samples = forcedSite(t)
	samples[garage.DriverName] = EVSample{Connected: false}
	c.TickWithDispatch(context.Background(), now, false)
	c.TickWithDispatch(context.Background(), now.Add(UnplugGrace+time.Second), false)
	c.TickWithDispatch(context.Background(), now.Add(UnplugGrace+2*time.Second), false)
	if force.forced[garage.DriverName] {
		t.Fatal("unplug left the force in place")
	}
	_ = sender
}

// With the latch released the force counts for nothing here: the grid is
// back and ordinary dispatch runs.
func TestOffGridForceNeedsTheLatch(t *testing.T) {
	c, sender, _, garage, _, _ := forcedSite(t)
	c.SetOffGridHold(false)
	c.SetStandDownReason("site_meter_stale")
	c.TickWithDispatch(context.Background(), time.Now(), false)
	if got := callsTo(sender.calls, garage.DriverName); len(got) != 1 || got[0].power != 0 {
		t.Fatalf("forced without the latch: %+v", got)
	}
}

// The fuse clamp still holds a forced charge: the operator's flag waives the
// 0 W hold, not the main fuse.
func TestOffGridForcedChargeKeepsTheFuseClamp(t *testing.T) {
	c, sender, _, garage, _, _ := forcedSite(t)
	c.SetFuseEVMax(func() (float64, bool) { return 0, true })
	c.TickWithDispatch(context.Background(), time.Now(), false)
	if w, r := commandedReason(t, c, garage.ID); w != 0 || r != "fuse_limit" {
		t.Fatalf("forced vs fuse: want (0, fuse_limit), got (%.0f, %q)", w, r)
	}
	for _, call := range callsTo(sender.calls, garage.DriverName) {
		if call.power != 0 {
			t.Fatalf("fuse-clamped forced charge sent %+v", call)
		}
	}
}
