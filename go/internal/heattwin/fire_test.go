package heattwin

import (
	"context"
	"fmt"
	"math"
	"os"
	"testing"
	"time"
)

func TestMarkFires(t *testing.T) {
	const n, at = 96 * 5, 200
	// bump is a rise of k over an hour from at, and a slow way back.
	bump := func(k float64) func(int) float64 {
		return func(i int) float64 {
			switch {
			case i <= at:
				return 0
			case i <= at+4:
				return k * float64(i-at) / 4
			}
			return k * math.Exp(-float64(i-at-4)/12)
		}
	}
	three := []Loop{{Zone: 1}, {Zone: 2}, {Zone: 3}}
	for name, c := range map[string]struct {
		spec  Spec
		rooms map[string]func(int) float64
		fire  bool
	}{
		"a stove in the first room":    {Spec{Loops: three}, map[string]func(int) float64{"l1": bump(3), "l3": bump(1)}, true},
		"a stove in the last room":     {Spec{Loops: three}, map[string]func(int) float64{"l3": bump(3)}, true},
		"the heating starts again":     {Spec{Loops: three}, map[string]func(int) float64{"l1": bump(2), "l2": bump(1.6), "l3": bump(1.8)}, false},
		"a little warmer":              {Spec{Loops: three}, map[string]func(int) float64{"l1": bump(1.2)}, false},
		"the sun is out":               {Spec{Loops: three}, map[string]func(int) float64{"l1": bump(3), "sun": func(i int) float64 { return max(0, 4*math.Sin(float64(i-at+24)*math.Pi/48)) }}, false},
		"one room has none to compare": {Spec{Loops: three[:1]}, map[string]func(int) float64{"l1": bump(3)}, false},
		"a kitchen that is not a room": {Spec{Loops: three[:1], Stove: "k/c"}, map[string]func(int) float64{"stove": bump(4), "l1": bump(.5)}, true},
		"a stove nobody named":         {Spec{Loops: three[:1]}, map[string]func(int) float64{"stove": bump(4), "l1": bump(.5)}, false},
	} {
		rows := make([]Row, n)
		for i := range rows {
			v := map[string]float64{}
			for _, z := range c.spec.Loops {
				v[fmt.Sprintf("l%d", z.Zone)] = 21
			}
			for s, f := range c.rooms {
				if s == "sun" {
					v[s] = f(i)
				} else {
					v[s] = 21 + f(i)
				}
			}
			rows[i] = Row{K: 2_000_000 + int64(i), V: v}
		}
		d := series(rows)
		d.markFires(c.spec)
		got := d.flagged("fire", 0, n)
		if got != c.fire {
			t.Errorf("%s: fire %v", name, got)
			continue
		}
		if c.fire && (d.flagged("fire", 0, at-4) || !d.flagged("fire", at+4, at+5) || !d.flagged("fire", at+4+fireMin-4, at+4+fireMin-3) || d.flagged("fire", at+9+fireMax, n)) {
			t.Errorf("%s: the wrong quarters", name)
		}
	}
}

// A gap in the readings is not a rise.
func TestFireNeedsReadings(t *testing.T) {
	rows := make([]Row, 200)
	for i := range rows {
		rows[i] = Row{K: int64(i), V: map[string]float64{"l1": 20, "l2": 20}}
		if i > 100 {
			rows[i].V["l1"] = 24
		}
		if i > 90 && i < 110 {
			delete(rows[i].V, "l2")
		}
	}
	d := series(rows)
	d.markFires(Spec{Loops: []Loop{{Zone: 1}, {Zone: 2}}})
	if d.flagged("fire", 0, 200) {
		t.Error("a fire without a room to compare with")
	}
}

func TestTheStoveIsSampled(t *testing.T) {
	s := &Service{Dir: t.TempDir(), Tele: fakeTele{"k/c": 27, "z/a": 21}, spec: Spec{Stove: "k/c", Loops: []Loop{{Zone: 1, Sensor: "z/a"}}}}
	s.model = newModel(s.spec)
	start := time.Now().Truncate(15 * time.Minute).Add(-30 * time.Minute)
	for m := 0; m <= 30; m++ {
		s.tick(context.Background(), start.Add(time.Duration(m)*time.Minute))
	}
	if len(s.rows) == 0 || s.rows[0].V["stove"] != 27 {
		t.Fatalf("%+v", s.rows)
	}
	if len(s.model.parts) != 1 {
		t.Errorf("%d parts: the stove's room must not be learned", len(s.model.parts))
	}
	if (Spec{Stove: "kitchen"}).validate() == nil {
		t.Error("accepted a stove without a metric")
	}
}

func TestReplayFires(t *testing.T) {
	path := os.Getenv("HEATTWIN_ROWS")
	if path == "" {
		t.Skip("set HEATTWIN_ROWS to replay a house")
	}
	d := series(readRows(t, path))
	d.markFires(Spec{Loops: []Loop{{Zone: 1}, {Zone: 2}, {Zone: 3}}})
	for i, on := range d.flag["fire"] {
		if on != (i > 0 && d.flag["fire"][i-1]) {
			fmt.Println(time.Unix((d.k0+int64(i))*slotS, 0).Format("01-02 15:04"), on)
		}
	}
}
