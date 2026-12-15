package heatrules

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
	"time"
	_ "time/tzdata"
)

// The files in testdata are made-up weeks and what the scripts this package
// grew from did in them. No reading in them is from a house.

func recorded(t *testing.T, name, env string, v any) {
	t.Helper()
	path := "testdata/" + name
	if p := os.Getenv(env); p != "" {
		path = p
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(z).Decode(v); err != nil {
		t.Fatal(err)
	}
}

func stockholm(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// knownSlots is the prices known at now: to midnight, and from 13 tomorrow's.
func knownSlots(t0 int64, prices []float64, now float64, loc *time.Location) []Slot {
	day := (int64(now) - t0) / 86400
	n := (day + 1) * 96
	if time.Unix(int64(now), 0).In(loc).Hour() >= 13 {
		n += 96
	}
	var out []Slot
	for i := max(0, (day-1)*96); i < n && i < int64(len(prices)); i++ {
		out = append(out, Slot{float64(t0 + i*900), 900, prices[i]})
	}
	return out
}

// reborn is the state as a restart would read it back.
func reborn[T any](t *testing.T, st *T) *T {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	out := new(T)
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPumpDoesWhatTheScriptDid(t *testing.T) {
	var weeks []struct {
		Config  Pump
		T0      int64
		Prices  []float64
		Outdoor []float64
		Steps   []struct {
			In   PumpIn
			Want struct {
				SG  int
				Off *float64
				DHW *int
				LK  [][3]float64
			}
		}
	}
	recorded(t, "pump.json.gz", "HEATRULES_PUMP", &weeks)
	loc := stockholm(t)
	steps, wrong, pauses := 0, 0, 0
	for w, week := range weeks {
		if err := (&Config{Pump: &week.Config}).Validate(); err != nil {
			t.Fatal(err)
		}
		outdoor := map[int64]float64{}
		for h, v := range week.Outdoor {
			outdoor[week.T0+int64(h)*3600] = v
		}
		st := &PumpState{}
		for i, s := range week.Steps {
			in := s.In
			in.Slots, in.Outdoor = knownSlots(week.T0, week.Prices, in.Now, loc), outdoor
			if i%50 == 0 {
				st = reborn(t, st)
			}
			got := week.Config.Decide(in, st, loc)
			steps++
			mode := ""
			if s.Want.DHW != nil {
				mode = []string{HotWaterEconomy, HotWaterNormal, HotWaterComfort}[*s.Want.DHW]
			}
			off := 0.0
			if s.Want.Off != nil {
				off = *s.Want.Off
			}
			var loops []LoopSet
			for _, l := range s.Want.LK {
				loops = append(loops, LoopSet{int(l[0]), l[1], int(l[2])})
			}
			if s.Want.SG == 3 {
				pauses++
			}
			if got.Pause != (s.Want.SG == 3) || got.CurveOffset != off || got.HotWater != mode || fmt.Sprint(got.Loops) != fmt.Sprint(loops) {
				if wrong++; wrong <= 5 {
					t.Errorf("week %d step %d %s: got %+v, the script: pause %v offset %v hot water %q loops %v", w, i,
						time.Unix(int64(in.Now), 0).In(loc).Format("Mon 15:04"), got, s.Want.SG == 3, off, mode, loops)
				}
			}
		}
	}
	if pauses == 0 {
		t.Fatal("the script never paused: nothing was tested")
	}
	t.Logf("%d of %d decisions alike, %d in a pause", steps-wrong, steps, pauses)
}

func near(a, b, by float64) bool { return math.Abs(a-b) <= by }
