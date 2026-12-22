package control

import (
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Many batteries sit on one phase of a three-phase house. Their whole power
// lands on that phase, three times the current an even spread would give it,
// and none on the others. The site meter shows which: when the batteries go
// from one steady power to another while the house stands still, one phase
// moves by the whole change or every phase by a third of it.
//
// The meter must show the same twice in a row, since a load that switches with
// the battery can look like a phase once, and one other answer undoes it.
// Until then Core takes the worse case each way: a rise in charge may all land
// on one phase (batteryRiseA), and relief for a phase over its line may reach
// it by a third only (batteryPhaseA).

const (
	// batteryStillW is how far a battery that stands still may wander from
	// the first reading of that rest.
	batteryStillW = 100
	// phaseWatchFor is how far apart two rests may lie and still be compared:
	// the house changes too, given time.
	phaseWatchFor = 2 * time.Minute
	// readClose is how far apart two like readings may lie and still show
	// that a battery stood still between them.
	readClose = 15 * time.Second
	// meterLags is how late the meter may show what a battery does.
	meterLags = 5 * time.Second
)

// still reports whether every order in force since from lies within twice
// batteryStillW, in a log that goes back that far.
func (l commandLog) still(from time.Time) bool {
	if len(l) == 0 || l[0].at.After(from) {
		return false
	}
	low, high := math.Inf(1), math.Inf(-1)
	for i, c := range l {
		if i+1 < len(l) && !l[i+1].at.After(from) {
			continue // Replaced before from.
		}
		low, high = math.Min(low, c.w), math.Max(high, c.w)
	}
	return high-low <= 2*batteryStillW
}

// siteAtRest is one meter reading taken while every battery stood still.
type siteAtRest struct {
	at    time.Time
	amps  []float64          // the site meter's phases
	watts map[string]float64 // each battery's own reading
}

// batteryRest is a battery standing still: at w, in every reading from first
// to last.
type batteryRest struct {
	w           float64
	first, last time.Time
}

// watchBatteryPhases compares the site at two meter readings, each taken while
// every battery stood still. A battery stood still when it read the same
// before the meter did and after: one that moved in between would have the
// house load it answered taken for its phase. A battery read seldom can go
// somewhere and back unseen, so then Core's orders must have stood still too.
func (s *State) watchBatteryPhases(targets []DispatchTarget, store *telemetry.Store) {
	if s == nil || store == nil || s.SiteFusePhases != 3 || len(targets) == 0 {
		return
	}
	if s.batteryRests == nil {
		s.batteryRests = map[string]batteryRest{}
	}
	moved, waiting := false, false
	watts := make(map[string]float64, len(targets))
	for _, t := range targets {
		w, at, live := store.OnlineRawW(t.Driver, telemetry.DerBattery)
		if !live {
			s.siteWaiting = siteAtRest{}
			return
		}
		rest := s.batteryRests[t.Driver]
		if rest.first.IsZero() || math.Abs(w-rest.w) > batteryStillW {
			rest = batteryRest{w: w, first: at, last: at}
		}
		if at.Sub(rest.last) > readClose && !s.batteryCommands[t.Driver].still(s.siteWaiting.at.Add(-batteryLands)) {
			moved = true
		}
		rest.last = at
		s.batteryRests[t.Driver] = rest
		watts[t.Driver] = rest.w
		moved = moved || rest.first.After(s.siteWaiting.at.Add(-meterLags))
		waiting = waiting || at.Before(s.siteWaiting.at)
	}
	if !moved && waiting {
		return
	}
	if seen := s.siteWaiting; !moved {
		seen.watts = watts
		if last := s.siteRested; seen.at.Sub(last.at) <= phaseWatchFor && len(last.watts) == len(watts) {
			s.readBatteryPhases(last, seen)
		}
		s.siteRested = seen
	}
	s.siteWaiting = siteAtRest{}
	meter := store.Get(s.SiteMeterDriver, telemetry.DerMeter)
	if amps, ok := livePhaseSample(store, s.SiteMeterDriver, meter).signedPhasesA(s); ok {
		s.siteWaiting = siteAtRest{at: meter.UpdatedAt, amps: amps}
	}
}

// readBatteryPhases finds the one way to place the batteries that moved, each
// on a single phase or evenly on all three, that explains what the meter's
// phases did. A load that switched in the same time leaves none that fits,
// and two batteries that moved alike may leave more than one: then what Core
// knew stands.
func (s *State) readBatteryPhases(from, to siteAtRest) {
	var drivers []string
	var movedA []float64
	mostA := 0.0
	for driver, w := range to.watts {
		was, ok := from.watts[driver]
		if !ok {
			return
		}
		if a := (w - was) / s.SiteFuseVoltage; math.Abs(a) >= 1 {
			drivers, movedA, mostA = append(drivers, driver), append(movedA, a), math.Max(mostA, math.Abs(a))
		}
	}
	if len(drivers) == 0 || len(drivers) > 3 {
		return
	}
	const even = 0 // the places: even, or phase 1 to 3
	place := func(way, battery int) int { return way >> (2 * battery) & 3 }
	bestA, nextA, best := math.Inf(1), math.Inf(1), 0
	for way := range 1 << (2 * len(drivers)) {
		offA := 0.0
		for i := range to.amps {
			a := to.amps[i] - from.amps[i]
			for b, moved := range movedA {
				switch place(way, b) {
				case even:
					a -= moved / 3
				case i + 1:
					a -= moved
				}
			}
			offA = math.Max(offA, math.Abs(a))
		}
		if offA < bestA {
			bestA, nextA, best = offA, bestA, way
		} else {
			nextA = math.Min(nextA, offA)
		}
	}
	if fitA := math.Max(0.7, 0.15*mostA); bestA > fitA || nextA < 3*fitA {
		return
	}
	if s.batteryPhase == nil {
		s.batteryPhase = map[string]seenPhase{}
	}
	for b, driver := range drivers {
		seen := seenPhase{phase: place(best, b), times: 1}
		if was := s.batteryPhase[driver]; was.phase == seen.phase {
			seen.times = min(was.times+1, 2)
		}
		before := s.onePhase(driver)
		if s.batteryPhase[driver] = seen; s.onePhase(driver) != before {
			s.phaseResponse = phaseResponse{} // It measures from phases Core now reads otherwise.
		}
	}
}

// seenPhase is the last answer the meter gave on a battery: phase 1 to 3, or
// 0 for evenly on all, and how many times in a row, counted to 2.
type seenPhase struct{ phase, times int }

// onePhase is the phase driver's battery sits on, 1 to 3, or 0.
func (s *State) onePhase(driver string) int {
	if seen := s.batteryPhase[driver]; seen.times >= 2 {
		return seen.phase
	}
	return 0
}

// batteryPhaseA is the current that w of a battery's power puts on phase i,
// counted from 0.
func (s *State) batteryPhaseA(driver string, i int, w float64) float64 {
	switch s.onePhase(driver) {
	case 0:
		return w / (s.SiteFuseVoltage * float64(s.SiteFusePhases))
	case i + 1:
		return w / s.SiteFuseVoltage
	}
	return 0
}

// batteryRiseA is the most current that a rise of w in a battery's charge can
// put on phase i. A battery the meter has not shown yet may sit on any phase.
func (s *State) batteryRiseA(driver string, i int, w float64) float64 {
	if s.batteryPhase[driver].times < 2 {
		return w / s.SiteFuseVoltage
	}
	return s.batteryPhaseA(driver, i, w)
}

// phaseMove is a change in the batteries' power as the phases see it: amps is
// the current it puts on each, and perW the current each gets of one watt more
// from the batteries together. perW is 0 on a phase no battery is on, and
// nothing they do helps there.
type phaseMove struct {
	amps, perW [3]float64
}

// phaseMoveOf adds up what each battery moves, and shares a further watt by
// what each carries.
func (s *State) phaseMoveOf(movesW, carriesW map[string]float64) phaseMove {
	var m phaseMove
	total := 0.0
	for driver, w := range movesW {
		carries := math.Max(1, math.Abs(carriesW[driver]))
		total += carries
		for i := range min(s.SiteFusePhases, len(m.amps)) {
			m.amps[i] += s.batteryPhaseA(driver, i, w)
			m.perW[i] += s.batteryPhaseA(driver, i, carries)
		}
	}
	for i := range m.perW {
		m.perW[i] /= math.Max(1, total)
	}
	return m
}
