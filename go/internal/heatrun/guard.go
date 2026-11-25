package heatrun

import (
	"fmt"
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/heatplan"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

// Comfort does not rest on a model. The floor's band and the room's least
// temperature are measured, and the plan is held to both; a better model
// only says earlier that a limit is coming, so heat can be bought in a cheap
// quarter before it.

// guardRoom raises the zone's band floor so that the room stays at its least
// temperature: the floor's limit is the room's limit plus how much warmer the
// floor is now. That gap shrinks while heat is off, so the limit errs warm.
// A room below its limit asks for a floor warmer than it is, up to the band's
// ceiling. A room that cannot be read leaves the zone unplanned.
func (s *Service) guardRoom(zc config.HeatZone, z heatplan.Zone, now time.Time, zp *ZonePlan) (heatplan.Zone, error) {
	if zc.Room == nil {
		return z, nil
	}
	roomC, err := s.reading(zc.Room.Sensor, now)
	if err != nil {
		return z, fmt.Errorf("room: %w", err)
	}
	zp.RoomC = &roomC
	least := zc.Room.MinC + math.Max(0, z.StartC-roomC)
	return raiseFloor(z, len(z.MinC), func(int) float64 { return least }), nil
}

// raiseFloor holds the band's floor at no less than least in the first n
// slots, inside the band.
func raiseFloor(z heatplan.Zone, n int, least func(k int) float64) heatplan.Zone {
	minC, target := append([]float64(nil), z.MinC...), append([]float64(nil), z.TargetC...)
	for k := range minC[:n] {
		minC[k] = math.Max(minC[k], math.Min(least(k), z.MaxC[k]))
		target[k] = math.Max(target[k], minC[k])
	}
	z.MinC, z.TargetC = minC, target
	return z
}

// sharedGain is the neighbours' heat per slot that the plan may not count on,
// in kelvin per hour.
func sharedGain(zc config.HeatZone, price []float64) []float64 {
	out := make([]float64, len(price))
	if zc.SharedGainKPerH == 0 || len(price) == 0 {
		return out
	}
	var mean float64
	for _, p := range price {
		mean += p / float64(len(price))
	}
	for k, p := range price {
		if p > mean {
			out[k] = zc.SharedGainKPerH
		}
	}
	return out
}

const (
	checkRounds = 4
	checkSlackK = 0.05
	// The candidate is judged three hours ahead and the plan is made again
	// every slot, so it is asked about six hours and no further.
	checkSlots = 24
)

// propose plans the zone, then runs the plan through the candidate twin,
// which knows that heat arrives late and settles. Where that says the floor
// would pass its limit, the limit is raised by what it fell short and the
// zone planned again.
func propose(req *heatplan.Request, f *thermaltwin.LaggedForecast, start time.Time, loss []float64, zp *ZonePlan) (heatplan.Plan, error) {
	plan, err := heatplan.Propose(*req)
	if err != nil || f == nil {
		return plan, err
	}
	n := min(len(req.Price), checkSlots)
	limit, margin := req.Zone.MinC, 0.0
	for round := 0; ; round++ {
		if len(plan.Slots) < n {
			return plan, nil
		}
		heat := make([]float64, n)
		for k, sl := range plan.Slots[:n] {
			heat[k] = sl.HeatKWh / req.SlotH
		}
		temps, ok := f.Temps(start, req.Zone.StartC, slot, heat, req.Zone.BoundaryC[:n], loss[:n])
		if !ok {
			return plan, nil
		}
		zp.Checked = true
		short := 0.0
		for k, t := range temps {
			short = math.Max(short, limit[k]-(t-f.WarmBiasK))
		}
		zp.ShortfallK, zp.MarginK = short, margin
		if short <= checkSlackK || round == checkRounds {
			return plan, nil
		}
		margin += short
		next := *req
		next.Zone = raiseFloor(req.Zone, n, func(k int) float64 { return limit[k] + margin })
		replanned, err := heatplan.Propose(next)
		if err != nil {
			return plan, nil
		}
		plan = replanned
	}
}
