package loadpoint

import (
	"context"
	"testing"
	"time"
)

func TestOffGridHoldObservesAndSendsNothing(t *testing.T) {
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
