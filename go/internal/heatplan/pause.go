package heatplan

import (
	"errors"
	"sort"
)

// PauseMaxMinutes is the longest pause that may be proposed: what the house
// model has judged a blocked heat pump over.
const PauseMaxMinutes = 180

// PauseRules is when a heat pump may stand still through dear hours. Every
// number is the owner's and none has a default.
//
// A pause moves heat, it does not save it: all of it is taken to be bought
// back right after, so letting the house cool never looks like a gain.
type PauseRules struct {
	// MinSaving is the least one pause must save, in the unit of the price
	// times kWh, and MinPriceGap the least the price in it must lie above the
	// price right after it.
	MinSaving   float64 `yaml:"min_saving" json:"min_saving"`
	MinPriceGap float64 `yaml:"min_price_gap" json:"min_price_gap"`
	// MinMinutes is the shortest pause worth a stop and a start, and
	// MaxMinutesPerDay the most in any 24 hours.
	MinMinutes       int `yaml:"min_minutes" json:"min_minutes"`
	MaxMinutesPerDay int `yaml:"max_minutes_per_day" json:"max_minutes_per_day"`
	// RestH is the least time between two pauses, and PaybackH the hours
	// after one in which its heat is bought back.
	RestH    float64 `yaml:"rest_h" json:"rest_h"`
	PaybackH float64 `yaml:"payback_h" json:"payback_h"`
	// Limits is how long a pause may be by the coldest hour in it. Colder
	// than every limit there is none.
	Limits []PauseLimit `yaml:"limits" json:"limits"`
}

// PauseLimit allows MaxMinutes while it is MinOutdoorC or warmer.
type PauseLimit struct {
	MinOutdoorC float64 `yaml:"min_outdoor_c" json:"min_outdoor_c"`
	MaxMinutes  int     `yaml:"max_minutes" json:"max_minutes"`
}

// Validate refuses rules that cannot be read one way.
func (r PauseRules) Validate() error {
	if !finite(r.MinSaving, r.MinPriceGap, r.RestH, r.PaybackH) || r.MinSaving < 0 || r.MinPriceGap < 0 {
		return errors.New("heatplan: min_saving and min_price_gap must be zero or more")
	}
	if r.MinMinutes < 15 || r.MinMinutes > PauseMaxMinutes || r.MaxMinutesPerDay < r.MinMinutes || r.MaxMinutesPerDay > 24*60 {
		return errors.New("heatplan: need 15 <= min_minutes <= 180 and min_minutes <= max_minutes_per_day <= 1440")
	}
	if r.RestH < 0 || r.RestH > 24 || r.PaybackH < 1 || r.PaybackH > 24 {
		return errors.New("heatplan: rest_h must be 0 to 24 and payback_h 1 to 24")
	}
	if len(r.Limits) == 0 {
		return errors.New("heatplan: a pause needs at least one outdoor limit")
	}
	for _, l := range r.Limits {
		if !finite(l.MinOutdoorC) || l.MaxMinutes < r.MinMinutes || l.MaxMinutes > PauseMaxMinutes {
			return errors.New("heatplan: a limit's max_minutes must be min_minutes to 180")
		}
	}
	return nil
}

// maxMinutes is the longest pause whose coldest hour is outdoorC.
func (r PauseRules) maxMinutes(outdoorC float64) int {
	best := 0
	for _, l := range r.Limits {
		if outdoorC >= l.MinOutdoorC {
			best = max(best, l.MaxMinutes)
		}
	}
	return best
}

// Span is slots From up to To, counted from now. A past one is negative.
type Span struct{ From, To int }

// Pause is one proposed pause.
type Pause struct {
	Span
	Saving float64
}

// Plan proposes pauses over the horizon, the best first until the rest and
// the daily limit are used up, sorted by start. shiftKW is the electricity a
// pause moves and done the pauses already made; one still running is kept as
// it is and not proposed again.
func (r PauseRules) Plan(slotH, shiftKW float64, price, outdoorC []float64, done []Span) []Pause {
	if r.Validate() != nil || !(slotH > 0) || !finite(slotH, shiftKW) || shiftKW <= 0 || len(outdoorC) < len(price) {
		return nil
	}
	minutes := func(slots int) float64 { return float64(slots) * slotH * 60 }
	day, rest, back := int(24/slotH+.5), int(r.RestH/slotH+.999), int(r.PaybackH/slotH+.5)
	var all []Pause
	for from := range price {
		coldest, in := outdoorC[from], 0.0
		for to := from + 1; to <= len(price); to++ {
			in += price[to-1]
			coldest = min(coldest, outdoorC[to-1])
			if minutes(to-from) > float64(r.maxMinutes(coldest))+1e-6 {
				break
			}
			if minutes(to-from) < float64(r.MinMinutes)-1e-6 {
				continue
			}
			if to+back > len(price) {
				break // what buying it back costs is not known yet
			}
			after := 0.0
			for _, p := range price[to : to+back] {
				after += p
			}
			gap := in/float64(to-from) - after/float64(back)
			saving := shiftKW * float64(to-from) * slotH * gap
			if finite(saving) && gap >= r.MinPriceGap && gap > 0 && saving >= r.MinSaving {
				all = append(all, Pause{Span{from, to}, saving})
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Saving > all[j].Saving })
	taken := append([]Span(nil), done...)
	var out []Pause
	for _, p := range all {
		used, free := p.To-p.From, true
		for _, t := range taken {
			if p.From < t.To+rest && t.From < p.To+rest {
				free = false
				break
			}
			if t.To > p.To-day && t.From < p.From+day {
				used += t.To - t.From
			}
		}
		if !free || minutes(used) > float64(r.MaxMinutesPerDay)+1e-6 {
			continue
		}
		taken = append(taken, p.Span)
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].From < out[j].From })
	return out
}
