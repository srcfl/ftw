package heatrules

import (
	"testing"
	"time"
)

func TestFloorsDoWhatTheScriptDid(t *testing.T) {
	var weeks []struct {
		Config Floors
		T0     int64
		Prices []float64
		Steps  []struct {
			In   FloorsIn
			Want []*int
			Save []float64
			Gate bool
		}
	}
	recorded(t, "floors.json.gz", "HEATRULES_FLOORS", &weeks)
	loc := stockholm(t)
	decisions, wrong, lowered, raised := 0, 0, 0, 0
	for w, week := range weeks {
		if err := (&Config{Floors: &week.Config}).Validate(); err != nil {
			t.Fatal(err)
		}
		st := &FloorsState{}
		for i, s := range week.Steps {
			in := s.In
			in.Slots = knownSlots(week.T0, week.Prices, in.Now, loc)
			if i%50 == 0 {
				st = reborn(t, st)
			}
			got := week.Config.Decide(in, st, loc)
			for r, want := range s.Want {
				decisions++
				set, script := 0, 0
				if got[r].SetC != nil {
					set = tenths(*got[r].SetC)
				}
				if want != nil {
					script = *want
					if own := tenths(*in.Rooms[r].SetpointC); script < own {
						lowered++
					} else {
						raised++
					}
				}
				if set != script || !near(got[r].Saving, s.Save[r], .01) || st.Saving != s.Gate {
					if wrong++; wrong <= 5 {
						t.Errorf("week %d step %d %s room %d: got %d (saves %.3f, gate %v) %v, the script %d (%.3f, %v)", w, i,
							time.Unix(int64(in.Now), 0).In(loc).Format("Mon 15:04"), r, set, got[r].Saving, st.Saving, got[r].Reasons, script, s.Save[r], s.Gate)
					}
				}
			}
		}
	}
	if lowered == 0 || raised == 0 {
		t.Fatal("the script never lowered or never raised: too little was tested")
	}
	t.Logf("%d of %d decisions alike, %d lowered and %d raised", decisions-wrong, decisions, lowered, raised)
}
