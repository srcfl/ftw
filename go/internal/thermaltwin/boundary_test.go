package thermaltwin

import (
	"math"
	"testing"
	"time"
)

var bathFloor = Zone{Key: "wiser/floor_temp_c", SensorDriver: "wiser", SensorMetric: "floor_temp_c",
	HeatInput: "wiser/hp_power_w", Boundary: "wiser/room_temp_c"}

// A thin floor at 0.4 kWh/K, losing heat to a room at 22 while it is freezing
// outdoors, is learned as that floor.
func TestServiceLearnsAFloorAgainstItsRoom(t *testing.T) {
	tele, store := fakeTele{}, fakeStore{}
	s := newTestService(tele, store, bathFloor)
	h := &house{a: 1.0 / 3, b: 1.0 / 0.4, tIn: 24}
	n := 0
	run(s, t0, 8*24*60, func(now time.Time) {
		kw := 0.0
		if n/120%3 == 0 {
			kw = 0.4
		}
		n++
		room := 22 + math.Sin(float64(n)/500)
		h.step(room, kw, 1.0/60)
		tele["wiser/floor_temp_c"] = metric{h.tIn, now}
		tele["wiser/room_temp_c"] = metric{room, now}
		tele["wiser/hp_power_w"] = metric{kw * 1000, now}
	})
	z := zoneStatus(t, s, bathFloor.Key)
	if c := z.Params.CapacityKWhPerK; c == nil || math.Abs(*c-0.4) > 0.1 {
		t.Errorf("capacity = %v kWh/K, want about 0.4", deref(c))
	}
	if z.Status != StatusTrusted {
		t.Errorf("status = %s, want trusted: %+v", z.Status, z)
	}

	// The same declaration keeps the twin across a restart; another does not.
	if got := zoneStatus(t, newTestService(tele, store, bathFloor), bathFloor.Key); got.Samples != z.Samples {
		t.Errorf("restart kept %d samples, want %d", got.Samples, z.Samples)
	}
	outdoors := bathFloor
	outdoors.Boundary = ""
	if got := zoneStatus(t, newTestService(tele, store, outdoors), bathFloor.Key); got.Samples != 0 {
		t.Errorf("a new boundary kept %d samples", got.Samples)
	}
	s.SetZones([]Zone{outdoors}, true)
	if got := zoneStatus(t, s, bathFloor.Key); got.Samples != 0 {
		t.Errorf("a boundary changed live kept %d samples", got.Samples)
	}
}

func TestServiceSkipsAWindowWithoutItsBoundary(t *testing.T) {
	tele := fakeTele{}
	s := newTestService(tele, fakeStore{}, bathFloor)
	run(s, t0, 31, func(now time.Time) {
		tele["wiser/floor_temp_c"] = metric{24, now}
		tele["wiser/hp_power_w"] = metric{0, now}
	})
	if got := zoneStatus(t, s, bathFloor.Key); got.Samples != 0 {
		t.Errorf("samples = %d without the room's temperature, want 0", got.Samples)
	}
}

// The outdoor source refuses a forecast fetched after the time asked for.
// One fetched late in a window must not cost the window, or a fetch every
// three hours keeps the twin from six windows in a row and from judgement.
func TestServiceKeepsAWindowAForecastWasFetchedIn(t *testing.T) {
	tele := fakeTele{}
	s := newTestService(tele, fakeStore{}, livingRoom)
	fetched := t0.Add(-time.Hour)
	s.Temp = func(at time.Time) (float64, bool) { return 0, !at.Before(fetched) }
	n := 0
	run(s, t0, 12*60+1, func(now time.Time) {
		if n%180 == 21 {
			fetched = now
		}
		n++
		tele["wiser/room_temp_c"] = metric{20, now}
		tele["heishamon/hp_power_w"] = metric{1500, now}
	})
	if z := zoneStatus(t, s, livingRoom.Key); z.Samples != 24 || z.Evaluations != 24-EvalHorizonWindows+1 {
		t.Errorf("%d samples, %d evaluations; want 24 and %d", z.Samples, z.Evaluations, 24-EvalHorizonWindows+1)
	}
}
