package telemetry

import (
	"encoding/json"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// The fixtures carry arbitrary minimums, never a value the code could have
// built in: a number that passes only when it is the one the test sent.

func floorsJSON(on, off any) string {
	return fmt.Sprintf(`{"min_soc_on_grid_fract":%v,"min_soc_off_grid_fract":%v}`, on, off)
}

func TestParseSoCFloors(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name    string
		data    string
		on, off *float64
	}{
		{"both", floorsJSON(0.25, 0.05), f(0.25), f(0.05)},
		{"other values", floorsJSON(0.41, 0.12), f(0.41), f(0.12)},
		{"zero is a setting", floorsJSON(0, 0), f(0), f(0)},
		{"only on grid", `{"min_soc_on_grid_fract":0.33}`, f(0.33), nil},
		{"only off grid", `{"min_soc_off_grid_fract":0.07}`, nil, f(0.07)},
		{"one is not a floor", floorsJSON(1, 0.2), nil, f(0.2)},
		{"percent is a misread", floorsJSON(30, 10), nil, nil},
		{"negative", floorsJSON(-0.1, -1), nil, nil},
		{"null", floorsJSON("null", "null"), nil, nil},
		{"absent", `{"soc":0.5}`, nil, nil},
		{"not json", `nope`, nil, nil},
		{"empty", ``, nil, nil},
	} {
		on, off := parseSoCFloors(json.RawMessage(tc.data))
		same := func(a, b *float64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
		if !same(on, tc.on) || !same(off, tc.off) {
			t.Errorf("%s: parseSoCFloors(%s) = %v, %v; want %v, %v", tc.name, tc.data, deref(on), deref(off), deref(tc.on), deref(tc.off))
		}
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func floorsNow(s *Store) (on, off float64, onOK, offOK bool) {
	r := s.Get("fox", DerBattery)
	now := time.Now()
	on, onOK = r.SoCFloorOnGridNow(now)
	off, offOK = r.SoCFloorOffGridNow(now)
	return
}

func updateFloors(s *Store, data string) {
	soc := .5
	s.Update("fox", DerBattery, 0, &soc, json.RawMessage(data))
}

func TestSoCFloorsFollowTheLatestReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewStore()
		updateFloors(s, floorsJSON(0.25, 0.05))
		if on, off, a, b := floorsNow(s); !a || !b || on != 0.25 || off != 0.05 {
			t.Fatalf("floors = %v %v (%v %v)", on, off, a, b)
		}
		// A change on the inverter shows in the next reading.
		time.Sleep(time.Second)
		updateFloors(s, floorsJSON(0.18, 0.04))
		if on, off, _, _ := floorsNow(s); on != 0.18 || off != 0.04 {
			t.Fatalf("after a change: %v %v", on, off)
		}
	})
}

func TestSoCFloorsHoldAcrossReadingsWithoutThemThenLetGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewStore()
		updateFloors(s, floorsJSON(0.41, 0.12))
		time.Sleep(BatterySoCFloorHold - time.Second)
		updateFloors(s, `{}`)
		if on, off, a, b := floorsNow(s); !a || !b || on != 0.41 || off != 0.12 {
			t.Fatalf("held floors = %v %v (%v %v)", on, off, a, b)
		}
		time.Sleep(2 * time.Second)
		updateFloors(s, `{}`)
		if _, _, a, b := floorsNow(s); a || b {
			t.Fatalf("floors outlived their hold: %v %v", a, b)
		}
	})
}

func TestSoCFloorsDropWithAStaleReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewStore()
		updateFloors(s, floorsJSON(0.25, 0.05))
		time.Sleep(BatterySoCMaxAge + time.Second)
		if _, _, a, b := floorsNow(s); a || b {
			t.Fatal("a stale reading still reports floors")
		}
	})
}

func TestSoCFloorsAreIndependent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewStore()
		updateFloors(s, floorsJSON(0.25, 0.05))
		time.Sleep(time.Minute)
		updateFloors(s, `{"min_soc_on_grid_fract":0.3}`)
		on, off, a, b := floorsNow(s)
		if !a || on != 0.3 || !b || off != 0.05 {
			t.Fatalf("floors = %v %v (%v %v); want the new on-grid and the held off-grid", on, off, a, b)
		}
	})
}

func TestNonBatteryReadingsCarryNoFloors(t *testing.T) {
	s := NewStore()
	s.Update("pv1", DerPV, -100, nil, json.RawMessage(floorsJSON(0.25, 0.05)))
	r := s.Get("pv1", DerPV)
	if r.SoCFloorOnGrid != nil || r.SoCFloorOffGrid != nil {
		t.Fatal("a PV reading carries battery floors")
	}
}

func TestLiveBatteryReadingsSkipsOfflineDriversAndNonBatteries(t *testing.T) {
	s := NewStore()
	soc := .4
	for _, name := range []string{"b", "a", "gone"} {
		s.Update(name, DerBattery, 0, &soc, json.RawMessage(`{}`))
		s.DriverHealthMut(name).RecordSuccess()
	}
	s.Update("pv1", DerPV, -100, nil, json.RawMessage(`{}`))
	s.DriverHealthMut("pv1").RecordSuccess()
	s.DriverHealthMut("gone").Status = StatusOffline
	got := s.LiveBatteryReadings()
	if len(got) != 2 || got[0].Driver != "a" || got[1].Driver != "b" {
		t.Fatalf("readings = %+v", got)
	}
}
