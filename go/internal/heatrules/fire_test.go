package heatrules

import (
	"testing"
	"time"
)

// A long fire on a dear day: the heat pump is paused on its heat in stretches
// with a rest between, up to the day's limit, and let go before the room is
// back at its level. Without Act the same is said and nothing is paused.
func TestFirePausesInStretchesUpToTheDaysLimit(t *testing.T) {
	for _, act := range []bool{true, false} {
		third := 2
		p := &Pump{EveryMinutes: 5, MinC: 20, MinForecastC: 19, RoomFallKPerH: .1, PauseOffset: -3,
			Rooms:      []Room{{Name: "a", Decides: true}, {Name: "b", Decides: true}, {Name: "c"}},
			Limits:     []Limit{{MinOutdoorC: 50, MaxMinutes: 30}}, // never an ordinary pause
			MinMinutes: 30, MaxMinutesPerDay: 360, PaybackH: 4, MinSaving: 1e9, MaxShiftKW: 1,
			Peak: Peak{MinPrice: 1e9, Factor: 2, WindowH: 12},
			Fire: &FireRule{Act: act, Beside: 1, Third: &third, RiseK: 1.5, BesideShare: .4, MinAfterH: 12, MaxAfterH: 16, PriceFactor: 1.1,
				MarginK: 1.5, MarginMinK: .8, MarginStepK: .35, MarginLowK: .5, TooLowK: .3, MaxMinutes: 90, RestMinutes: 60, MaxMinutesPerDay: 180}}
		start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
		var slots []Slot
		for q := 0; q < 3*96; q++ {
			v := 100.0
			if h := q / 4 % 24; h >= 6 {
				v = 300 // dear from six to midnight
			}
			if q >= 48*4 {
				v = 10
			}
			slots = append(slots, Slot{float64(start.Unix() + int64(q)*900), 900, v})
		}
		st, paused, longest, run, said := &PumpState{}, 0, 0, 0, 0
		for i := 0; i < 24*12; i++ {
			now := start.Add(24*time.Hour + time.Duration(i)*5*time.Minute)
			stove := 21.0
			if burn := i - 6*12; burn > 0 {
				stove = min(26, 21+float64(burn)*.2)
				if cool := i - 20*12; cool > 0 {
					stove = max(21, 26-float64(cool)*.15)
				}
			}
			b, c := 21.0, 21.0
			in := PumpIn{Now: float64(now.Unix()), Slots: slots, Rooms: []RoomIn{{TempC: &stove, Fresh: true}, {TempC: &b, Fresh: true}, {TempC: &c, Fresh: true}}}
			out := p.Decide(in, st, time.UTC)
			for _, why := range out.Reasons {
				if why == "fire: would pause" {
					said++
				}
			}
			if !out.Pause {
				run = 0
				continue
			}
			paused, run = paused+1, run+1
			longest = max(longest, run)
			if stove < 21+1.5 {
				t.Fatalf("still paused at %.1f °C, within the margin", stove)
			}
		}
		if !act {
			if paused != 0 || said == 0 {
				t.Fatalf("without act: paused %d, said %d", paused, said)
			}
			continue
		}
		if paused*5 != 180 || longest*5 != 90 {
			t.Fatalf("paused %d minutes, %d at most in one go; want 180 and 90", paused*5, longest*5)
		}
	}
}
