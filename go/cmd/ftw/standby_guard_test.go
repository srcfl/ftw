package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/api"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/gridstate"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

type standbyClock struct{ t time.Time }

func (c *standbyClock) now() time.Time { return c.t }

func testStandby(ready bool) (*standbyGuard, *standbyClock) {
	clock := &standbyClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	g := newStandbyGuard("http://primary.test:8080", func() bool { return ready })
	g.now = clock.now
	return g, clock
}

func refusalReason(t *testing.T, err error) string {
	t.Helper()
	var refused *api.StandbyRefusal
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a standby refusal", err)
	}
	return refused.Reason
}

// Invariant 1: a standby boots held, and a restart is a new guard, which
// holds whatever the last one did.
func TestStandbyBootsHeldAndEveryStartHoldsAgain(t *testing.T) {
	g, clock := testStandby(true)
	if !g.Held() || g.Status().State != standbyHeld || g.Status().Reason != "primary_unknown" {
		t.Fatalf("boot: held=%v status=%+v", g.Held(), g.Status())
	}
	g.Observe(errors.New("down"))
	clock.t = clock.t.Add(standbyReadyAfter)
	g.Observe(errors.New("down"))
	if _, err := g.Set(true); err != nil || g.Held() {
		t.Fatalf("takeover: %v held=%v", err, g.Held())
	}
	restarted, _ := testStandby(true)
	if !restarted.Held() {
		t.Fatal("a restarted standby does not hold")
	}
}

// Invariant 3: the primary must have been down for standbyReadyAfter, and
// this box must read its own devices.
func TestStandbyTakeoverRefusals(t *testing.T) {
	g, clock := testStandby(false)
	if _, err := g.Set(true); refusalReason(t, err) != "primary_unknown" {
		t.Fatal("takeover before the first probe was not refused as primary_unknown")
	}
	g.Observe(nil)
	if _, err := g.Set(true); refusalReason(t, err) != "primary_healthy" {
		t.Fatal("takeover from a healthy primary was not refused")
	}
	g.Observe(errors.New("connection refused"))
	clock.t = clock.t.Add(standbyReadyAfter - time.Second)
	g.Observe(errors.New("connection refused"))
	if _, err := g.Set(true); refusalReason(t, err) != "primary_unknown" {
		t.Fatal("takeover before 3 minutes down was not refused")
	}
	if g.Status().State != standbyHeld {
		t.Fatalf("state before 3 minutes = %q", g.Status().State)
	}
	clock.t = clock.t.Add(time.Second)
	g.Observe(errors.New("connection refused"))
	if g.Status().State != standbyReady || !g.Held() {
		t.Fatalf("after 3 minutes: %+v held=%v", g.Status(), g.Held())
	}
	if _, err := g.Set(true); refusalReason(t, err) != "standby_devices_offline" {
		t.Fatal("takeover without own devices was not refused")
	}
	if !g.Held() {
		t.Fatal("a refused takeover released the hold")
	}
	g.ownReady = func() bool { return true }
	st, err := g.Set(true)
	if err != nil || g.Held() || st.State != standbyActive || st.Reason != "taken_over" {
		t.Fatalf("takeover: %+v %v held=%v", st, err, g.Held())
	}
}

// Invariant 4: an active standby holds again on the primary's first healthy
// answer, and the owner can always hold it.
func TestActiveStandbyHoldsOnFirstHealthyProbe(t *testing.T) {
	g, clock := testStandby(true)
	g.Observe(errors.New("down"))
	clock.t = clock.t.Add(standbyReadyAfter)
	g.Observe(errors.New("down"))
	if _, err := g.Set(true); err != nil {
		t.Fatal(err)
	}
	clock.t = clock.t.Add(standbyPoll)
	g.Observe(nil)
	if !g.Held() || g.Status().Reason != "primary_healthy" {
		t.Fatalf("after one healthy probe: held=%v %+v", g.Held(), g.Status())
	}
	if _, err := g.Set(true); refusalReason(t, err) != "primary_healthy" {
		t.Fatal("took over again from a healthy primary")
	}
	// A new outage starts its own 3 minutes.
	g.Observe(errors.New("down"))
	if _, err := g.Set(true); refusalReason(t, err) != "primary_unknown" {
		t.Fatal("a fresh outage reused the old one's time")
	}
	clock.t = clock.t.Add(standbyReadyAfter)
	g.Observe(errors.New("down"))
	if _, err := g.Set(true); err != nil {
		t.Fatal(err)
	}
	if st, err := g.Set(false); err != nil || !g.Held() || st.State != standbyHeld {
		t.Fatalf("hold: %+v %v", st, err)
	}
}

// Invariant 5: a box that is itself a standby that holds never counts as a
// primary, nor does one that reads no device or is starting.
func TestPrimaryProbe(t *testing.T) {
	for _, c := range []struct {
		body    string
		code    int
		healthy bool
	}{
		{`{"status":"ok","drivers_ok":2}`, 200, true},
		{`{"status":"ok","drivers_ok":2,"standby":{"state":"active","reason":"taken_over"}}`, 200, true},
		{`{"status":"ok","drivers_ok":2,"standby":{"state":"standby","reason":"primary_down"}}`, 200, false},
		{`{"status":"ok","drivers_ok":2,"standby":{"state":"ready","reason":"primary_down"}}`, 200, false},
		{`{"status":"degraded","drivers_ok":0,"drivers_offline":2}`, 200, false},
		{`{"status":"starting"}`, 200, false},
		{`{"status":"ok","drivers_ok":2}`, 503, false},
		{`not json`, 200, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/health" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(c.code)
			_, _ = w.Write([]byte(c.body))
		}))
		err := primaryHealthProbe(srv.URL+"/", time.Second)(context.Background())
		srv.Close()
		if (err == nil) != c.healthy {
			t.Errorf("%d %s: err = %v, want healthy %v", c.code, c.body, err, c.healthy)
		}
	}
	if err := primaryHealthProbe("http://127.0.0.1:1", time.Second)(context.Background()); err == nil {
		t.Error("an unreachable primary counted as healthy")
	}
}

// Invariant 2: held means no device write at all, through every way the
// registry has, including the 0 W charger hold the off-grid latch admits.
func TestHeldStandbyWritesToNoDevice(t *testing.T) {
	g, _ := testStandby(true)
	offGrid := newOffGridGuard()
	hold := newActuationHold(offGrid, func(string, []byte) bool { return true })
	hold.standby = g
	tel := telemetry.NewStore()
	reg := drivers.NewRegistry(tel)
	reg.ActuationHeld = hold.Held
	reg.HeldAllows = hold.HeldAllows
	path := filepath.Join(t.TempDir(), "dev.lua")
	if err := os.WriteFile(path, []byte(`
function driver_init() end
function driver_poll() return 60000 end
function driver_command() host.emit_metric("commands", 1) end
function driver_default_mode() host.emit_metric("defaults", 1) end
function driver_cleanup() host.emit_metric("cleanups", 1) end
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(context.Background(), config.Driver{Name: "dev", Lua: path}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, payload := range []string{
		`{"action":"battery","power_w":-1500}`,
		`{"action":"curtail","power_w":0}`,
		`{"action":"ev_set_current","power_w":0}`,
		`{"action":"ev_pause"}`,
	} {
		if !hold.Held() || hold.Allows("dev", []byte(payload)) {
			t.Fatalf("hold admits %s", payload)
		}
		if err := reg.Send(ctx, "dev", []byte(payload)); !errors.Is(err, drivers.ErrActuationHeld) {
			t.Fatalf("Send %s: %v", payload, err)
		}
		if err := reg.SendWithOutcome(ctx, "dev", []byte(payload), nil); !errors.Is(err, drivers.ErrActuationHeld) {
			t.Fatalf("SendWithOutcome %s: %v", payload, err)
		}
		if err := reg.SendEVContinuation(ctx, "dev", []byte(payload), 1); !errors.Is(err, drivers.ErrActuationHeld) {
			t.Fatalf("SendEVContinuation %s: %v", payload, err)
		}
	}
	if err := reg.SendDefault(ctx, "dev"); !errors.Is(err, drivers.ErrActuationHeld) {
		t.Fatalf("SendDefault: %v", err)
	}
	// Off the grid as well, the standby still admits nothing.
	offGrid.Observe(gridstate.Status{State: gridstate.OffGrid})
	if err := reg.Send(ctx, "dev", []byte(`{"action":"ev_set_current","power_w":0}`)); !errors.Is(err, drivers.ErrActuationHeld) {
		t.Fatalf("off-grid stand-down from a held standby: %v", err)
	}
	offGrid.Observe(gridstate.Status{State: gridstate.OnGrid, Reports: []gridstate.Report{{State: gridstate.OnGrid}}})
	reg.Remove("dev")
	got := map[string]int{}
	for _, s := range tel.FlushSamples() {
		got[s.Metric]++
	}
	if got["commands"] != 0 || got["defaults"] != 0 || got["cleanups"] != 0 {
		t.Fatalf("held standby wrote %v", got)
	}
	if !hold.StandbyHeld() {
		t.Fatal("the loadpoint tick would run")
	}
	if d := hold.Gate(siteDispatchDecision{}); d.Reason != siteDispatchStandby {
		t.Fatalf("gate = %q, want %q", d.Reason, siteDispatchStandby)
	}
	// An active standby follows the same gates as any box: a stale meter
	// keeps its own reason.
	g.state = standbyActive
	if hold.Held() || hold.Gate(siteDispatchDecision{}).Reason != "" {
		t.Fatal("an active standby still holds")
	}
	if d := hold.Gate(siteDispatchDecision{Reason: siteDispatchMeterStale}); d.Reason != siteDispatchMeterStale {
		t.Fatalf("active standby gate = %q", d.Reason)
	}
}
