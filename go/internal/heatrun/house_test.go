package heatrun

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/heatplan"
	"github.com/srcfl/ftw/go/internal/heattwin"
)

// modelled is the test house with its room planned by the house model.
func modelled() (*house, *[]heattwin.Zone, *time.Time) {
	h := newHouse()
	z := &h.cfg.Zones[0]
	z.Model, z.Sensor, z.Boundary = config.HeatModelHouse, "wiser_7/room_temp_c", "wiser_7/hall_c"
	z.TargetC, z.MinC, z.MaxC = 21, 19, 24
	at := h.now
	zones := []heattwin.Zone{
		{ID: "r:wiser_7", Kind: heattwin.KindAir, Sensor: "wiser_7/room_temp_c", Power: "wiser_7/hp_power_w", HorizonH: 3, Now: 21,
			Challenger: heattwin.Variant{Status: "trusted"}, Response: &heattwin.Response{Now: 21, Off: 20.4, Full: 22, Keep: .85, KW: .6}},
		{ID: "power3", Kind: heattwin.KindPower, HorizonH: 3, Challenger: heattwin.Variant{Status: "trusted", Ahead: fp(1.4), Off: fp(.9)}},
		{ID: "hw3", Kind: heattwin.KindHot, HorizonH: 3, Challenger: heattwin.Variant{Status: "trusted", Off: fp(53), MAE: 1}},
		{ID: "l1", Kind: heattwin.KindLoop, Sensor: "g/zone_1_temp_c", HorizonH: 12, Now: 21.5, Challenger: heattwin.Variant{Status: "trusted", Off: fp(21), MAE: .2}},
	}
	return h, &zones, &at
}

func houseService(h *house, zones *[]heattwin.Zone, at *time.Time) *Service {
	s := h.service()
	latest := s.in.Latest
	s.in.Latest = func(driver, metric string) (float64, time.Time, bool) {
		if metric == "hall_c" {
			return 20, h.now, true
		}
		return latest(driver, metric)
	}
	s.in.House = func() ([]heattwin.Zone, time.Time) { return *zones, *at }
	s.in.Outdoor = func(_ time.Time, n int) ([]float64, bool) { return constant(n, 2), true }
	return s
}

func TestZoneIsPlannedByTheHouseModel(t *testing.T) {
	h, zones, at := modelled()
	s := houseService(h, zones, at)
	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if !z.Planned || z.Twin != "trusted" {
		t.Fatalf("not planned: %q", z.Reason)
	}

	*at = h.now.Add(-2 * time.Hour)
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; z.Planned || !strings.Contains(z.Reason, "house model") {
		t.Fatalf("an old model was used: %+v", z)
	}
	if len(s.held) != 0 {
		t.Fatal("the control is still held on an old model")
	}
}

// An unproven house model plans in shadow and is never written from.
func TestUnprovenHouseModelWritesNothing(t *testing.T) {
	h, zones, at := modelled()
	(*zones)[0].Challenger.Status = "unproven"
	s := houseService(h, zones, at)
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; !z.Planned || len(h.w.sent) != 0 || z.Written {
		t.Fatalf("%+v, sent %v", z, h.w.sent)
	}
}

// With the heater off the planner's zone ends where the model said it would,
// also when the day's usual drift is another.
func TestHouseDriftGivesTheModelsOwnThreeHours(t *testing.T) {
	_, zones, _ := modelled()
	zone := (*zones)[0]
	twin, restC, ok := houseTwin(zone)
	if !ok {
		t.Fatal("refused")
	}
	s := New(Inputs{})
	zc := config.HeatZone{Model: config.HeatModelHouse, Sensor: zone.Sensor, Boundary: "a/b"}
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	z := heatplan.Zone{TauH: *twin.Params.TauH, BoundaryC: constant(48, 20)}
	for k := 8; k > 0; k-- {
		s.houseDrift(zc, &z, restC-3, 3, now.Add(-time.Duration(k)*slot))
	}
	s.houseDrift(zc, &z, restC, 3, now)
	c := zone.Now
	for k := 0; k < 12; k++ {
		c += (-(c-z.BoundaryC[k])/z.TauH+z.OtherGainKPerH)*SlotH + z.DisturbanceK[k]
	}
	if math.Abs(c-zone.Response.Off) > .05 {
		t.Fatalf("ends at %.2f, the model said %.2f", c, zone.Response.Off)
	}
	if z.DisturbanceK[11] == 0 || z.DisturbanceK[12] != 0 {
		t.Fatal("the drift seen now must last the model's horizon and no longer")
	}
}

func TestRulesRunInShadow(t *testing.T) {
	h, zones, at := modelled()
	h.cfg.Write = true
	var c config.Heat
	if err := yaml.Unmarshal([]byte(`
rules:
  pump:
    outdoor: hp/out
    hot_water_top: hp/hw
    every_minutes: 5
    rooms: [{ name: hall, sensor: g/zone_1_temp_c, setpoint: g/set, decides: true, home_c: 21 }]
    min_c: 20
    min_forecast_c: 19.8
    room_fall_k_per_h: 0.1
    limits: [{ min_outdoor_c: -5, max_minutes: 180 }]
    pause_offset: -3
    min_minutes: 30
    max_minutes_per_day: 360
    rest_h: 3
    payback_h: 3
    min_saving: 80
    min_price_gap: 75
    max_shift_kw: 1
    pause_share: 0.4
    peak: { min_price: 200, factor: 1.5, min_diff: 100, window_h: 12 }
    hot_water: { min_c: 45, margin_c: 2, dear_factor: 1.1, comfort_h: 2.5, cheap_factor: 0.9, peak_factor: 1.2, peak_diff: 80, peak_within_h: 18 }
    loops: { setback_c: 20, open_below_c: 20.1, close_at_c: 20.3, step_minutes: 20 }
`), &c); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	h.cfg = &c
	*zones = append(*zones,
		heattwin.Zone{ID: "flow8", Kind: heattwin.KindFlow, Challenger: heattwin.Variant{Status: "trusted"}},
		heattwin.Zone{ID: "power8", Kind: heattwin.KindPower, Challenger: heattwin.Variant{Status: "trusted", Ahead: fp(1.4), Off: fp(1.3)}})
	dir := t.TempDir()
	s := houseService(h, zones, at)
	s.in.Latest = func(driver, metric string) (float64, time.Time, bool) {
		v, ok := map[string]float64{"out": 2, "hw": 53, "zone_1_temp_c": 21.5, "set": 21}[metric]
		return v, h.now, ok
	}
	s.in.RulesDir = dir
	paused := func() *RulesNow {
		*at = h.now
		s.Refresh(context.Background())
		r := s.Snapshot().Rules
		if r == nil || r.Pump == nil {
			t.Fatalf("no rules: %+v", r)
		}
		return r
	}
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	if paused().Pump.Pause {
		t.Fatal("paused before the peak")
	}
	h.now = time.Date(2026, 11, 17, 17, 30, 0, 0, time.Local)
	r := paused()
	if !r.Pump.Pause || r.Pump.CurveOffset != -3 || r.Pump.HotWater != "economy" || len(r.Pump.Loops) != 1 {
		t.Fatalf("in the peak: %+v", r.Pump)
	}
	if len(h.w.sent) != 0 {
		t.Fatalf("shadow rules wrote %v", h.w.sent)
	}

	// A restart in the pause carries on with it: the loops and the day's
	// limit are remembered.
	end := r.Pump.Windows[0].To
	again := houseService(h, zones, at)
	again.in.Latest, again.in.RulesDir = s.in.Latest, dir
	h.now = h.now.Add(10 * time.Minute)
	*at = h.now
	again.Refresh(context.Background())
	p := again.Snapshot().Rules.Pump
	if !p.Pause || p.Windows[0].To != end || len(again.rules.state.Pump.Windows) != 1 {
		t.Fatalf("after a restart: %+v", p)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "heat-rules.jsonl")); err != nil || !strings.Contains(string(b), `"pause":true`) {
		t.Fatalf("log: %v %s", err, b)
	}
}
