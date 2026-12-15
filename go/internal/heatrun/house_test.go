package heatrun

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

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

func pausing() *config.HeatPause {
	return &config.HeatPause{
		PauseRules: heatplan.PauseRules{MinSaving: 80, MinPriceGap: 75, MinMinutes: 30, MaxMinutesPerDay: 360, RestH: 3, PaybackH: 3,
			Limits: []heatplan.PauseLimit{{MinOutdoorC: -5, MaxMinutes: 180}}},
		Rooms: []config.HeatPauseRoom{{Sensor: "g/zone_1_temp_c", MinC: 20}},
	}
}

// The pause starts with the peak, keeps its end, and writes nothing though
// heat.write is on.
func TestPauseRunsThroughThePeakInShadow(t *testing.T) {
	h, zones, at := modelled()
	h.cfg = &config.Heat{Write: true, Pause: pausing(), Zones: h.cfg.Zones}
	h.cfg.Zones[0].Control = ""
	h.cfg.Write = false
	s := houseService(h, zones, at)
	active := 0
	for h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local); h.now.Hour() < 22; h.now = h.now.Add(slot) {
		*at = h.now
		s.Tick(context.Background())
		p := s.Snapshot().Pause
		if want := h.now.Hour() >= 17 && h.now.Hour() < 20; p.Active != want {
			t.Fatalf("%s: active %v (%s) %+v", h.now.Format("15:04"), p.Active, p.Reason, p.Windows)
		}
		if p.Active {
			active++
		}
	}
	if active != 12 || len(h.w.sent) != 0 {
		t.Fatalf("active %d quarters, sent %v", active, h.w.sent)
	}
}

func TestPauseStopsWhenWhatItStandsOnFails(t *testing.T) {
	for name, change := range map[string]func([]heattwin.Zone){
		"room":            func(z []heattwin.Zone) { z[3].Challenger.Off = fp(20.1) },
		"room untrusted":  func(z []heattwin.Zone) { z[3].Challenger.Status = "drifting" },
		"hot water":       func(z []heattwin.Zone) { z[2].Challenger.Off = fp(50.5) },
		"power untrusted": func(z []heattwin.Zone) { z[1].Challenger.Status = "unproven" },
		"power unknown":   func(z []heattwin.Zone) { z[1].ID = "other" },
	} {
		h, zones, at := modelled()
		h.cfg = &config.Heat{Pause: pausing()}
		s := houseService(h, zones, at)
		h.now = time.Date(2026, 11, 17, 17, 0, 0, 0, time.Local)
		*at = h.now
		s.Tick(context.Background())
		if p := s.Snapshot().Pause; p == nil || !p.Active {
			t.Fatalf("%s: setup: %+v", name, p)
		}
		change(*zones)
		h.now = h.now.Add(slot)
		*at = h.now
		s.Tick(context.Background())
		if p := s.Snapshot().Pause; p.Active || p.Reason == "" {
			t.Errorf("%s: %+v", name, p)
		}
	}
}
