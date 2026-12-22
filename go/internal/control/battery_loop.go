package control

import (
	"math"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// batteryLands is how long a battery order may take to show in both the
// battery's own reading and the site meter: the driver's poll, the inverter's
// ramp and a meter that reports a few seconds late.
const batteryLands = evSettle

// batterySpan is what one battery, or the fleet, may have given when the site
// meter was read, and its last order.
type batterySpan struct {
	low, high, orderW float64
}

// nearest is the power closest to w that the battery may already have or is
// already ordered to.
func (b batterySpan) nearest(w float64) float64 {
	return math.Min(math.Max(w, math.Min(b.low, b.orderW)), math.Max(b.high, b.orderW))
}

// follows reports whether the battery may be on its way to its last order.
func (b batterySpan) follows() bool {
	return b.orderW >= b.low-1 && b.orderW <= b.high+1
}

// batterySpan finds the power driver's battery may have had when the site
// meter was read. Different drivers read the meter and the batteries, so one
// of them shows a move first, and the meter may belong to any power in
// between: the readings since batteryLands before the latest one, and where
// the orders of that time take the battery from it. Only the change in the
// orders counts: a battery that gives less than it is told stays that much
// short of the next order too.
func (s *State) batterySpan(store *telemetry.Store, driver string, readW float64) batterySpan {
	from := s.now()
	if r := store.Get(driver, telemetry.DerBattery); r != nil {
		readW = r.RawW
		if r.UpdatedAt.Before(from) {
			from = r.UpdatedAt
		}
	}
	from = from.Add(-batteryLands)
	span := batterySpan{readW, readW, readW}
	for _, r := range s.batteryReadings[driver] {
		if r.at.After(from) {
			span.low, span.high = math.Min(span.low, r.w), math.Max(span.high, r.w)
		}
	}
	orders := s.batteryCommands[driver]
	for len(orders) > 1 && !orders[1].at.After(from) {
		orders = orders[1:] // replaced before the window opened
	}
	if len(orders) == 0 {
		return span
	}
	least, most := orders[0].w, orders[0].w
	var fallW, riseW float64
	for _, c := range orders {
		least, most = math.Min(least, c.w), math.Max(most, c.w)
		fallW, riseW = math.Min(fallW, c.w-most), math.Max(riseW, c.w-least)
	}
	if orders[0].at.After(from) { // our first order: nothing to compare it with
		fallW, riseW = math.Min(0, least-readW), math.Max(0, most-readW)
	}
	span.low = math.Min(span.low, math.Max(least, readW+fallW))
	span.high = math.Max(span.high, math.Min(most, readW+riseW))
	span.orderW = orders[len(orders)-1].w
	return span
}

// fleetSpan is the sum of the batteries' spans.
func (s *State) fleetSpan(store *telemetry.Store, bats []batteryInfo) batterySpan {
	var sum batterySpan
	for _, b := range bats {
		one := s.batterySpan(store, b.driver, b.currentW)
		sum.low, sum.high, sum.orderW = sum.low+one.low, sum.high+one.high, sum.orderW+one.orderW
	}
	return sum
}

// observeUnbattedW keeps what the site draws without its batteries: the
// meter less the battery power it was read at. That power is only known to
// lie in the span, so the last value stands as long as a power in the span
// explains the meter, and moves only as far as the span cannot. FTW's own
// move on its way then never reads as a change in the house. Acting on it as
// one made the battery pass its target and swing back, for good when the
// battery's reading was older than the meter's.
//
// A held meter sample tells nothing new and leaves the value alone.
func (s *State) observeUnbattedW(gridW float64, fleet batterySpan, held bool) {
	if s.unbattedW == nil {
		w := gridW - fleet.high
		s.unbattedW = &w
	}
	if !held {
		*s.unbattedW = math.Min(math.Max(*s.unbattedW, gridW-fleet.high), gridW-fleet.low)
	}
}

// peakShavingW is what the battery does in peak shaving when the site
// without it draws siteW: it gives what is over the limit, takes what would
// be exported, and rests in between.
func (s *State) peakShavingW(siteW float64) float64 {
	switch {
	case siteW > s.PeakLimitW:
		return s.PeakLimitW - siteW
	case siteW < 0:
		return -siteW
	}
	return 0
}
