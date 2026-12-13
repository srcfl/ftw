package control

import (
	"maps"
	"math"
	"slices"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A charger that balances its own load (loadpoint.Config.FuseStartW) moves
// its power whenever the house does, not when Core orders it. Its reading may
// come much later than the site meter's. Until it does, the car looks like a
// new house load, and the battery would discharge into it.
//
// So while such a charger has an order to run, a rise in what the site uses
// since its last reading counts as the car, up to the charger's full power.
// The battery keeps what it gives and gives no more. A house load that starts
// meanwhile waits for the charger's next reading too, and a load that comes
// and goes, such as a hob, waits again after each reading.

// evReadingLag is how much older than its arrival a charger's reading may
// be: the site's use before the reading is the lowest in that time.
const evReadingLag = 30 * time.Second

// evUseMaxAge bounds how long the site's use is kept. No dated reading is
// used when it is older. It is also how long a rise may wait for a charger
// that does not date its readings and repeats the same value, and how long a
// charger Core stopped may still draw.
const evUseMaxAge = 3 * time.Minute

// siteUse is what the site used at one meter reading, as the most its
// batteries, solar and V2X readings allow.
type siteUse struct {
	at time.Time
	w  float64
}

// evDrawReading is a balancing charger's last reading: when it was taken,
// its power, and what the site used then.
type evDrawReading struct {
	stamp  time.Time
	w      float64
	baseW  float64
	baseOK bool
	riseAt time.Time // when the rise that counts as the car began; zero without one
}

// evOwnBalancing is one balancing charger that may draw on Core's order.
type evOwnBalancing struct {
	orderW float64 // the whole step, the most it draws
	phases int
	// stoppedAt is when Core took the order back. The stop takes its time to
	// land, and the car draws until then.
	stoppedAt time.Time
}

// setOwnBalancing keeps the balancing chargers that may draw: those with an
// order to run, and for evUseMaxAge those Core has stopped. A boosted car
// may take the battery, so its charger is left out.
func (s *State) setOwnBalancing(points []loadpoint.State) {
	var out map[string]evOwnBalancing
	now := s.now()
	for _, p := range points {
		if !p.OwnBalancing || !p.PluggedIn || p.BatteryBoosted || !p.CommandedKnown || !finiteFuseValue(p.CommandedW) {
			continue
		}
		run := evOwnBalancing{orderW: p.CommandedW, phases: max(1, p.CommandedPhases)}
		if p.CommandedW <= 0 {
			last, ran := s.evOwnBalancing[p.DriverName]
			if !ran {
				continue
			}
			if run = last; run.stoppedAt.IsZero() {
				run.stoppedAt = now
			}
			if now.Sub(run.stoppedAt) >= evUseMaxAge {
				continue
			}
		}
		if out == nil {
			out = make(map[string]evOwnBalancing)
		}
		out[p.DriverName] = run
	}
	s.evOwnBalancing = out
}

// stepUnreportedEV sets evUnreportedW for this tick. signalW is the site
// meter less the cars' readings. The result never takes it below zero: the
// battery holds what it gives, and a guess never makes it give less.
func (s *State) stepUnreportedEV(store *telemetry.Store, signalW float64) {
	s.evUnreportedW = 0
	gridW, gridAt, live := store.OnlineMeterW(s.SiteMeterDriver)
	if len(s.evOwnBalancing) == 0 || !live {
		s.evUse, s.evDrawReadings = nil, nil
		return
	}
	now := s.now()
	if n := len(s.evUse); n == 0 || gridAt.After(s.evUse[n-1].at) {
		s.evUse = append(slices.DeleteFunc(s.evUse, func(u siteUse) bool {
			return now.Sub(u.at) > evUseMaxAge
		}), siteUse{at: gridAt, w: s.siteUseHighW(store, gridW)})
	}
	useW := siteConsumptionW(store, gridW) // At most what the site uses.
	voltage := s.SiteFuseVoltage
	if voltage <= 0 {
		voltage = 230
	}
	readings := make(map[string]evDrawReading, len(s.evOwnBalancing))
	var unreportedW, countedW float64
	for _, driver := range slices.Sorted(maps.Keys(s.evOwnBalancing)) {
		run := s.evOwnBalancing[driver]
		p, smoothedW, dated, ok := store.OnlinePowerObservation(driver, telemetry.DerEV)
		if !ok {
			continue
		}
		w := math.Max(0, p.PowerW)
		last, seen := s.evDrawReadings[driver]
		// A driver that polls a cloud may hand on the same old value again
		// and again. Undated, only another value surely is a new reading
		// once the site's use has risen.
		fresh := !seen || !p.At.Equal(last.stamp)
		if seen && !dated {
			fresh = w != last.w || last.riseAt.IsZero() || now.Sub(last.riseAt) >= evUseMaxAge
		}
		if fresh {
			last = evDrawReading{stamp: p.At, w: w}
			from := now.Add(-evReadingLag)
			if p.At.Before(now) && p.At.Add(-evReadingLag).Before(from) {
				from = p.At.Add(-evReadingLag)
			}
			for _, u := range s.evUse {
				if !u.at.Before(from) && (!last.baseOK || u.w < last.baseW) {
					last.baseW, last.baseOK = u.w, true
				}
			}
		}
		// A charger that draws nothing starts at 6 A on one phase or more.
		// One that charges moves by an amp on its phases or more.
		leastW := evStepA * voltage * float64(run.phases)
		if last.w < evActiveThresholdW {
			leastW = 0.9 * loadpoint.MinStartCurrentA * voltage
		}
		drawW := last.w
		if riseW := useW - last.baseW - countedW; last.baseOK && riseW >= leastW {
			riseW = math.Min(riseW, math.Max(0, run.orderW-last.w))
			drawW, countedW = drawW+riseW, countedW+riseW
			if last.riseAt.IsZero() {
				last.riseAt = now
			}
		} else {
			last.riseAt = time.Time{}
		}
		readings[driver] = last
		unreportedW += math.Max(0, drawW-math.Max(0, smoothedW))
	}
	s.evDrawReadings = readings
	s.evUnreportedW = math.Min(unreportedW, math.Max(0, signalW))
}

// siteUseHighW is the most the site may use at a meter reading of gridW: it
// takes each battery, solar and V2X reading at the lower of raw and smoothed,
// and a battery at its lowest order still on its way. With the least it may
// use now (siteConsumptionW) a lagging reading never shows as a rise.
func (s *State) siteUseHighW(store *telemetry.Store, gridW float64) float64 {
	for _, kind := range []telemetry.DerType{telemetry.DerBattery, telemetry.DerPV, telemetry.DerV2X} {
		for driver, w := range store.OnlineLowerWByDriver(kind) {
			if kind == telemetry.DerBattery {
				if low, _, _, ok := s.batteryCommands[driver].span(s.now()); ok {
					w = math.Min(w, low)
				}
			}
			gridW -= w
		}
	}
	return gridW
}
