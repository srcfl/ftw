package heatrun

import (
	"math"
	"sort"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/heatplan"
	"github.com/srcfl/ftw/go/internal/heattwin"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

// The house model learns every quarter; one older than this has stopped.
const maxHouseAge = 90 * time.Minute

// twinKey is the zone's model among the tick's twins. Two zones on one
// sensor may use different models.
func twinKey(zc config.HeatZone) string {
	if zc.Model == config.HeatModelHouse {
		return config.HeatModelHouse + ":" + zc.Sensor
	}
	return zc.Sensor
}

// house is the house model's zones, none when it is missing or old.
func (s *Service) house(now time.Time) []heattwin.Zone {
	if s.in.House == nil {
		return nil
	}
	zones, at := s.in.House()
	if age := now.Sub(at); age > maxHouseAge || age < -time.Minute {
		return nil
	}
	return zones
}

// rest is where a room drifts with its heater off, relative to what it loses
// heat to, as the house model saw it at one time.
type rest struct {
	at     time.Time
	aboveK float64
}

// houseRest is where the model says a room drifts, and over how many hours.
type houseRest struct {
	restC    float64
	horizonH int
}

// houseTwin is one room of the house model as a twin, and where it drifts.
func houseTwin(z heattwin.Zone) (thermaltwin.ZoneStatus, float64, bool) {
	if z.Response == nil {
		return thermaltwin.ZoneStatus{}, 0, false
	}
	tau, c, restC, ok := z.Response.Physics(float64(z.HorizonH))
	return thermaltwin.ZoneStatus{
		Zone:        thermaltwin.Zone{Key: z.Sensor},
		PowerSource: z.Power,
		Status:      thermaltwin.Status(z.Challenger.Status),
		Params:      thermaltwin.Params{TauH: &tau, CapacityKWhPerK: &c},
	}, restC, ok
}

// houseDrift sets what the room gains from all but its own heater. A warm
// slab can hold a room up now, and that does not last: the drift seen now
// holds for the model's own horizon, and after it the day's middle one.
func (s *Service) houseDrift(zc config.HeatZone, z *heatplan.Zone, restC float64, horizonH int, now time.Time) {
	if s.rests == nil {
		s.rests = map[string][]rest{}
	}
	key := twinKey(zc) + "|" + zc.Boundary
	above := restC - z.BoundaryC[0]
	seen := s.rests[key]
	if n := len(seen); n == 0 || now.Sub(seen[n-1].at) >= slot {
		seen = append(seen, rest{now, above})
	}
	for now.Sub(seen[0].at) > 24*time.Hour {
		seen = seen[1:]
	}
	s.rests[key] = seen
	sorted := make([]float64, len(seen))
	for i, r := range seen {
		sorted[i] = r.aboveK
	}
	sort.Float64s(sorted)
	later := sorted[len(sorted)/2]
	// Far from what any room does: hold it where the planner can use it.
	gain := func(v float64) float64 { return math.Max(-3, math.Min(3, v/z.TauH)) }
	z.OtherGainKPerH = gain(later)
	z.DisturbanceK = make([]float64, len(z.BoundaryC))
	for k := 0; k < len(z.DisturbanceK) && k < horizonH*4; k++ {
		z.DisturbanceK[k] = (gain(above) - gain(later)) * SlotH
	}
}
