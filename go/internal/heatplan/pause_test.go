package heatplan

import "testing"

func pauseRules() PauseRules {
	return PauseRules{MinSaving: 80, MinPriceGap: 75, MinMinutes: 30, MaxMinutesPerDay: 360, RestH: 3, PaybackH: 4,
		Limits: []PauseLimit{{MinOutdoorC: -5, MaxMinutes: 180}, {MinOutdoorC: -15, MaxMinutes: 90}}}
}

// peaks is a day and a half of quarters at 100 with the given hours dear.
func peaks(hours map[int]float64) []float64 {
	out := make([]float64, 144)
	for i := range out {
		out[i] = 100
		if v, ok := hours[i/4]; ok {
			out[i] = v
		}
	}
	return out
}

func TestPauseSitsOutThePeak(t *testing.T) {
	got := pauseRules().Plan(.25, .5, peaks(map[int]float64{17: 400, 18: 400, 19: 400}), flat(144, 2), nil)
	if len(got) != 1 || got[0].Span != (Span{68, 80}) || got[0].Saving != 450 {
		t.Fatalf("got %+v", got)
	}
}

func TestPauseIsShorterInTheColdAndNoneBelowEveryLimit(t *testing.T) {
	price := peaks(map[int]float64{17: 400, 18: 400, 19: 400})
	got := pauseRules().Plan(.25, .5, price, flat(144, -10), nil)
	if len(got) == 0 {
		t.Fatal("no pause at -10")
	}
	for _, p := range got {
		if p.To-p.From > 6 {
			t.Fatalf("%+v is longer than 90 minutes", p)
		}
	}
	if got := pauseRules().Plan(.25, .5, price, flat(144, -20), nil); got != nil {
		t.Fatalf("paused at -20: %+v", got)
	}
}

// Letting the house cool is no saving: at one price there is nothing to win.
func TestPauseNeedsACheaperTimeAfter(t *testing.T) {
	if got := pauseRules().Plan(.25, 5, flat(144, 400), flat(144, 2), nil); got != nil {
		t.Fatalf("got %+v", got)
	}
	// The peak runs to the end of the known prices.
	price := flat(144, 100)
	for i := 130; i < len(price); i++ {
		price[i] = 400
	}
	if got := pauseRules().Plan(.25, .5, price, flat(144, 2), nil); got != nil {
		t.Fatalf("paused with the payback unknown: %+v", got)
	}
}

func TestPauseKeepsItsRestAndDailyLimit(t *testing.T) {
	two := peaks(map[int]float64{7: 400, 8: 400, 9: 400, 17: 400, 18: 400, 19: 400})
	if got := pauseRules().Plan(.25, .5, two, flat(144, 2), nil); len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	r := pauseRules()
	r.MaxMinutesPerDay = 180
	if got := r.Plan(.25, .5, two, flat(144, 2), nil); len(got) != 1 {
		t.Fatalf("daily limit: %+v", got)
	}
	// One that ended an hour before the peak keeps the next three hours free.
	for _, p := range pauseRules().Plan(.25, .5, peaks(map[int]float64{1: 400, 2: 400}), flat(144, 2), []Span{{-8, 0}}) {
		if p.From < 12 {
			t.Fatalf("no rest: %+v", p)
		}
	}
}

func TestPauseRulesAreRefusedWhenUnclear(t *testing.T) {
	if err := pauseRules().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*PauseRules){
		"no limits":     func(r *PauseRules) { r.Limits = nil },
		"too long":      func(r *PauseRules) { r.Limits[0].MaxMinutes = 240 },
		"no payback":    func(r *PauseRules) { r.PaybackH = 0 },
		"no length":     func(r *PauseRules) { r.MinMinutes = 0 },
		"negative rest": func(r *PauseRules) { r.RestH = -1 },
	} {
		r := pauseRules()
		change(&r)
		if r.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
