package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/sitelogic"
)

// fakeSiteConfig runs testdata/fake_site.lua as the site meter and the only
// battery. The control interval is long so that only the test ticks.
func fakeSiteConfig(meterLive bool) string {
	return fmt.Sprintf(`
site:
  name: test
  control_interval_s: 3600
  watchdog_timeout_s: 5
fuse:
  max_amps: 25
  phases: 3
  voltage: 230
drivers:
  - name: site
    lua: testdata/fake_site.lua
    is_site_meter: true
    battery_capacity_wh: 10000
    capabilities:
      standalone: true
    config:
      load_w: 600
      meter_live: %t
`, meterLive)
}

func startFakeSite(t *testing.T, meterLive bool, mode string) *Core {
	t.Helper()
	c, err := NewCore(Options{Config: fakeSiteConfig(meterLive), BaseDir: ".", Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	c.Start(context.Background())
	t.Cleanup(c.Stop)
	return c
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func metric(c *Core, name string) (float64, bool) {
	v, _, ok := c.tel.LatestMetric("site", name)
	return v, ok
}

func TestSelfConsumptionCommandsTheBattery(t *testing.T) {
	c := startFakeSite(t, true, "self_consumption")
	waitFor(t, "a meter reading", func() bool { return c.Status().Grid != nil })

	c.Tick(context.Background(), time.Now())
	st := c.Status()
	if st.Dispatch != "ok" {
		t.Fatalf("dispatch = %q, want ok", st.Dispatch)
	}
	if len(st.Targets) != 1 || st.Targets[0].Driver != "site" || st.Targets[0].TargetW >= 0 {
		t.Fatalf("targets = %+v, want one discharge target for site", st.Targets)
	}
	// The command reached the Lua driver through the registry.
	waitFor(t, "the commanded power", func() bool {
		w, ok := metric(c, "commanded_w")
		return ok && w < 0
	})
}

func TestStaleSiteMeterBlocksDispatchAndDefaultsOnce(t *testing.T) {
	c := startFakeSite(t, false, "charge")
	waitFor(t, "a battery reading", func() bool { return c.Status().Battery != nil })
	before, _ := metric(c, "defaults")

	for range 3 {
		c.Tick(context.Background(), time.Now())
	}
	st := c.Status()
	if st.Dispatch != sitelogic.GateMeterStale {
		t.Fatalf("dispatch = %q, want %q", st.Dispatch, sitelogic.GateMeterStale)
	}
	if len(st.Targets) != 0 {
		t.Fatalf("targets = %+v with a stale meter", st.Targets)
	}
	if st.Grid != nil {
		t.Fatalf("grid = %+v, want no reading", st.Grid)
	}
	// One default on entering the closed gate, not one per tick.
	waitFor(t, "the default", func() bool {
		v, ok := metric(c, "defaults")
		return ok && v == before+1
	})
	time.Sleep(300 * time.Millisecond)
	if v, _ := metric(c, "defaults"); v != before+1 {
		t.Fatalf("defaults = %v, want %v", v, before+1)
	}
	if w, _ := metric(c, "commanded_w"); w != 0 {
		t.Fatalf("battery commanded %v W with a stale meter", w)
	}
}

func TestPlannerModesAreRefused(t *testing.T) {
	c, err := NewCore(Options{Config: fakeSiteConfig(true), BaseDir: "."})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"planner_arbitrage", "planner_self", "bogus"} {
		if err := c.SetMode(m); !errors.Is(err, ErrModeUnavailable) {
			t.Errorf("SetMode(%q) = %v, want ErrModeUnavailable", m, err)
		}
	}
	if err := c.SetMode("peak_shaving"); err != nil {
		t.Fatalf("SetMode(peak_shaving) = %v", err)
	}
	if got := c.Status().Mode; got != "peak_shaving" {
		t.Fatalf("mode = %q", got)
	}
}

func TestBadConfigIsRefused(t *testing.T) {
	if _, err := NewCore(Options{Config: "drivers: [{name: x}]"}); err == nil {
		t.Fatal("NewCore accepted a driver without lua")
	}
}
