package heattwin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReplay(t *testing.T) {
	path := os.Getenv("HEATTWIN_ROWS")
	if path == "" {
		t.Skip("set HEATTWIN_ROWS to replay a house")
	}
	rows := readRows(t, path)
	var spec Spec
	js, err := os.ReadFile(os.Getenv("HEATTWIN_SPEC"))
	if err != nil || json.Unmarshal(js, &spec) != nil {
		t.Fatal("spec", err)
	}
	m := newModel(spec)
	at := time.Now()
	m.update(rows, Outlook{})
	fmt.Println("replay", len(rows), time.Since(at))
	for _, p := range m.parts {
		for v := range p.l {
			s, mae, n := p.l[v].share(false)
			b, _, bn := p.l[v].share(true)
			var ea, pa float64
			for _, x := range p.l[v].scores {
				ea += math.Abs(x.e)
				pa += math.Abs(x.p)
			}
			g := func(k int) float64 {
				if x := p.guess[v][k]; x != nil {
					return *x
				}
				return math.NaN()
			}
			fmt.Printf("%-18s %2dh %d %-9s week %3.0f%% (%.2f, n=%d) all %3.0f%% n=%d block/off %3.0f%% n=%d miss %.0f%% now %.2f -> %.2f / %.2f\n",
				p.name, p.h/4, v, p.status(v), 100*s, mae, n, 100*ea/pa, len(p.l[v].scores), 100*b, bn, 100*p.l[v].warmMiss(.75), p.now, g(0), g(1))
		}
	}
	for n := len(rows) - 96*6; n <= len(rows); n += 24 {
		m.update(rows[:n], Outlook{})
		for _, p := range m.parts {
			if r := p.resp; r != nil {
				fmt.Printf("RESP %s %s now %.2f off %+.2f full %+.2f keep %.2f\n", time.Unix((rows[n-1].K+1)*slotS, 0).Format("02 15:04"), p.name, r.Now, r.Off-r.Now, r.Full-r.Now, r.Keep)
			}
		}
	}
	at = time.Now()
	m.update(rows, Outlook{})
	fmt.Println("again", time.Since(at))
}

func readRows(t *testing.T, path string) []Row {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []Row
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var r Row
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}
	return rows
}

// A room that only follows its own heat: the model must find that, beat
// "nothing changes", and not look ahead while doing so.
func synthetic(n int) []Row {
	rows := make([]Row, n)
	temp := 21.0
	for i := range rows {
		p := 0.0
		if (i/10)%3 == 0 || (i/37)%2 == 0 {
			p = .6
		}
		rows[i] = Row{K: 2_000_000 + int64(i), V: map[string]float64{"r:b": temp, "f:b": temp + 1, "p:b": p, "out": 2 + 3*math.Sin(float64(i)/96)}}
		temp += .25*p - .02*(temp-18)
	}
	return rows
}

func TestLearnsOwnHeat(t *testing.T) {
	m := newModel(Spec{Floors: []Floor{{Driver: "b", Name: "Bath", KW: .6}}})
	rows := synthetic(96 * 14)
	m.update(rows, Outlook{})
	p := m.part("r:b")
	share, _, n := p.l[0].share(false)
	if n < minEvals || share > .3 {
		t.Fatalf("share %.2f over %d", share, n)
	}
	if got := p.status(0); got != "trusted" {
		t.Fatalf("status %s", got)
	}
	if r := p.resp; r == nil || r.Full <= r.Off+.5 || r.Keep < .5 || r.Keep > 1.1 {
		t.Fatalf("response %+v", r)
	}
	if on, off := *p.guess[0][0], *p.guess[0][1]; off >= on {
		t.Fatalf("heat off should end colder: %.2f >= %.2f", off, on)
	}
}

func TestNeverLooksAhead(t *testing.T) {
	spec := Spec{Floors: []Floor{{Driver: "b", Name: "Bath"}}}
	rows := synthetic(96 * 12)
	a := newModel(spec)
	a.update(rows[:96*10], Outlook{})
	b := newModel(spec)
	b.update(rows, Outlook{})
	for i, v := range a.part("r:b").l[0].pred {
		if w := b.part("r:b").l[0].pred[i]; math.Abs(v-w) > 1e-9 {
			t.Fatalf("slot %d: %.6f became %.6f once the future was known", i, v, w)
		}
	}
}

func TestStepwiseMatchesReplay(t *testing.T) {
	spec := Spec{Floors: []Floor{{Driver: "b", Name: "Bath"}}}
	rows := synthetic(96 * 12)
	a := newModel(spec)
	for n := 96 * 9; n <= len(rows); n += 2 {
		a.update(rows[:n], Outlook{})
	}
	b := newModel(spec)
	b.update(rows, Outlook{})
	for i, v := range b.part("f:b").l[0].pred {
		if w := a.part("f:b").l[0].pred[i]; math.Abs(v-w) > 1e-9 {
			t.Fatalf("slot %d: replay %.6f, live %.6f", i, v, w)
		}
	}
}

func TestEmptyHouse(t *testing.T) {
	m := newModel(Spec{Pump: "P", Gateway: "G", Loops: []Loop{{Zone: 1, Name: "x"}}, Floors: []Floor{{Driver: "b"}}})
	m.update(nil, nil)
	m.update(synthetic(150), nil)
	for _, p := range m.parts {
		if s := p.status(0); s != "learning" {
			t.Fatalf("%s is %s", p.id, s)
		}
	}
}

type fakeTele map[string]float64

func (f fakeTele) LatestMetric(d, m string) (float64, time.Time, bool) {
	v, ok := f[d+"/"+m]
	return v, time.Now(), ok
}

// A quarter is kept in the file and read back, and a cut line is skipped.
func TestRowsSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	s := &Service{Dir: dir, Tele: fakeTele{"b/room_temp_c": 21.5, "b/floor_temp_c": 24, "b/hp_power_w": 600, "P/hp_smartgrid_held": 3, "Y/door": 1, "S/pv_w": -1000, "P/hp_power_w": 0},
		Flow: func(d, k string) (float64, time.Time, bool) { return 2000, time.Now(), d == "Z" && k == "meter" },
		spec: Spec{Pump: "P", Meter: "Z/meter_w", PV: "S/pv_w", Door: "Y/door", Floors: []Floor{{Driver: "b", Name: "Bath", Door: true}}}}
	s.model = newModel(s.spec)
	start := time.Now().Truncate(15 * time.Minute)
	for q := 0; q < 3; q++ {
		for m := 0; m < 15; m++ {
			s.Tele.(fakeTele)["x"] = 0
			s.tick(context.Background(), start.Add(time.Duration(q*15+m)*time.Minute-40*time.Minute).Truncate(time.Minute))
		}
	}
	if len(s.rows) == 0 {
		t.Fatal("no rows")
	}
	r := s.rows[len(s.rows)-1]
	if r.V["r:b"] != 21.5 || r.V["p:b"] != .6 || r.V["block"] != 1 || r.V["sun"] != 1 || math.Abs(r.V["house"]-2.4) > 1e-9 || !has(r.Flag, "b") {
		t.Fatalf("row %+v", r)
	}
	f, _ := os.OpenFile(dir+"/"+rowsFile, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{\"k\":99")
	f.Close()
	if got := load(dir + "/" + rowsFile); len(got) != len(s.rows) || got[len(got)-1].K != r.K {
		t.Fatalf("read back %d rows of %d", len(got), len(s.rows))
	}
}

// The same room learned as an electric floor and as a radiator without a floor
// sensor: the second needs no pump, floor or gateway.
func TestLearnsARadiatorWithoutAFloorSensor(t *testing.T) {
	m := newModel(Spec{Rooms: []Room{{ID: "b", Name: "Study", Sensor: "t/temp_c", Power: "plug/power_w", KW: .6}}})
	rows := synthetic(96 * 14)
	for i := range rows {
		delete(rows[i].V, "f:b")
	}
	m.update(rows, Outlook{})
	if len(m.parts) != 1 {
		t.Fatalf("%d parts", len(m.parts))
	}
	p := m.part("r:b")
	if share, _, n := p.l[0].share(false); n < minEvals || share > .3 || p.status(0) != "trusted" {
		t.Fatalf("share %.2f over %d, %s", share, n, p.status(0))
	}
	if r := p.resp; r == nil || r.Full <= r.Off+.5 {
		t.Fatalf("response %+v", r)
	}
}

// A house on district heating: supply water from one driver, rooms from
// others, outdoors from the forecast, and no heat pump.
func TestReadsAHouseWithoutAPump(t *testing.T) {
	s := &Service{Dir: t.TempDir(), Tele: fakeTele{"dh/supply_c": 41, "z/a_c": 20.5, "t/temp_c": 21, "plug/power_w": 800, "Z/meter_w": 1500, "S/pv_w": 0},
		Outdoor: func(time.Time) (float64, bool) { return -3, true },
		spec: Spec{Signals: map[string]string{"flow": "dh/supply_c"}, Loops: []Loop{{Zone: 1, Name: "Hall", Sensor: "z/a_c"}},
			Rooms: []Room{{ID: "study", Name: "Study", Sensor: "t/temp_c", Power: "plug/power_w"}}, Meter: "Z/meter_w", PV: "S/pv_w"}}
	if err := s.spec.validate(); err != nil {
		t.Fatal(err)
	}
	s.model = newModel(s.spec)
	start := time.Now().Truncate(15 * time.Minute).Add(-30 * time.Minute)
	for m := 0; m <= 30; m++ {
		s.tick(context.Background(), start.Add(time.Duration(m)*time.Minute))
	}
	if len(s.rows) == 0 {
		t.Fatal("no rows")
	}
	v := s.rows[len(s.rows)-1].V
	for name, want := range map[string]float64{"flow": 41, "l1": 20.5, "r:study": 21, "p:study": .8, "out": -3, "wx3": -3, "house": .7} {
		if got, ok := v[name]; !ok || math.Abs(got-want) > 1e-9 {
			t.Errorf("%s = %v %v, want %v", name, got, ok, want)
		}
	}
	for _, name := range []string{"hw", "el", "vh", "o1", "f:study"} {
		if got, ok := v[name]; ok {
			t.Errorf("%s = %v in a house without it", name, got)
		}
	}
}

func TestSpecIsRefusedWhenUnclear(t *testing.T) {
	room := Room{ID: "a", Sensor: "t/x", Power: "p/x"}
	for name, s := range map[string]Spec{
		"unknown signal":     {Signals: map[string]string{"wind": "a/b"}},
		"not a key":          {Signals: map[string]string{"flow": "supply"}},
		"loop without place": {Loops: []Loop{{Zone: 1}}},
		"loop twice":         {Gateway: "G", Loops: []Loop{{Zone: 1}, {Zone: 1}}},
		"room twice":         {Rooms: []Room{room, room}},
		"room and floor":     {Floors: []Floor{{Driver: "a"}}, Rooms: []Room{room}},
		"reserved":           {Rooms: []Room{{ID: "fire", Sensor: "t/x", Power: "p/x"}}},
		"no power":           {Rooms: []Room{{ID: "a", Sensor: "t/x"}}},
	} {
		if s.validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := (Spec{Pump: "P", Gateway: "G", Loops: []Loop{{Zone: 1}}, Floors: []Floor{{Driver: "b"}}}).validate(); err != nil {
		t.Errorf("a pump house was refused: %v", err)
	}
}

// The physics gives back the three hours it was read from.
func TestPhysicsGivesBackTheResponse(t *testing.T) {
	r := Response{Now: 21.5, Off: 20.8, Full: 22, Keep: .9, KW: .9}
	tau, c, rest, ok := r.Physics(3)
	if !ok {
		t.Fatal("refused")
	}
	keep := math.Exp(-3 / tau)
	off := rest + (r.Now-rest)*keep
	full := off + r.KW/c*tau*(1-keep)
	if math.Abs(off-r.Off) > 1e-9 || math.Abs(full-r.Full) > 1e-9 {
		t.Fatalf("off %v full %v", off, full)
	}
	for name, bad := range map[string]Response{
		"no effect":  {Now: 21, Off: 20, Full: 20.1, Keep: .9, KW: 1},
		"leaps":      {Now: 21, Off: 15, Full: 22, Keep: .9, KW: 1},
		"not finite": {Now: 21, Off: 20, Full: 22, Keep: math.NaN(), KW: 1},
	} {
		if _, _, _, ok := bad.Physics(3); ok {
			t.Errorf("%s was accepted", name)
		}
	}
}

// The file keeps its newest lines as they are, whatever time they claim, and
// is left alone until the slack is used up.
func TestCompactKeepsTheNewestLines(t *testing.T) {
	path := t.TempDir() + "/" + rowsFile
	if err := compact(path, 3, 2); err != nil {
		t.Fatalf("no file: %v", err)
	}
	long := strings.Repeat("x", 10_000) // longer than the reader's buffer
	for _, c := range []struct{ have, want string }{
		{"1\n2\n3\n4\n5\n", "1\n2\n3\n4\n5\n"},
		{"1\n2\n3\n4\n5\n6\n", "4\n5\n6\n"},
		{"1\n2\n" + long + "\n4\n" + long + "\n6\ncut", long + "\n6\ncut"},
	} {
		if err := os.WriteFile(path, []byte(c.have), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := compact(path, 3, 2); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != c.want {
			t.Fatalf("%d bytes became %d, want %d", len(c.have), len(got), len(c.want))
		}
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if d, _ := os.ReadDir(path[:len(path)-len(rowsFile)]); len(d) != 1 {
		t.Fatalf("left %d files", len(d))
	}
}

// A service that never restarts drops its oldest rows too, and goes on
// learning from the ones that are left.
func TestRowsAreBoundedWhileRunning(t *testing.T) {
	spec := Spec{Floors: []Floor{{Driver: "b", Name: "Bath"}}}
	s := &Service{Dir: t.TempDir(), spec: spec, model: newModel(spec)}
	const first, full = 1_000_000, keepRows + slackRows
	var file strings.Builder
	for i := 0; i < full; i++ {
		s.rows = append(s.rows, Row{K: int64(first + i)})
		fmt.Fprintf(&file, "{\"k\":%d}\n", first+i)
	}
	if err := os.WriteFile(s.Dir+"/"+rowsFile, []byte(file.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	old := s.model
	s.append(Row{K: first + full})
	got := load(s.Dir + "/" + rowsFile)
	for _, rows := range [][]Row{s.rows, got} {
		if len(rows) != keepRows || rows[len(rows)-1].K != first+full {
			t.Fatalf("%d rows", len(rows))
		}
	}
	if s.model == old {
		t.Fatal("the model still counts from a row that is gone")
	}
}
