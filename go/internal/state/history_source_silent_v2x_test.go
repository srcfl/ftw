package state

import (
	"testing"
	"time"
)

// A V2X charger falls silent while the car discharges 3 kW into the house and
// stays silent for three hours: the charger lost its link, or the car left.
// The discharge in fact stops, so the meter carries the whole 2.5 kW house.
// Home use must not count the car's last discharge for three hours.
func TestSourceLoadDoesNotHoldASilentV2XForHours(t *testing.T) {
	const tick, hour = int64(5000), int64(3600000)
	s := sourceStore(t)
	base := time.Now().UTC().Truncate(24*time.Hour).UnixMilli() - 24*hour
	for at := base; at <= base+4*hour; at += tick {
		v := HistorySources{GridW: -500, V2XW: -3000}
		if at > base+hour {
			v.GridW, v.V2XW, v.Missing = 2500, 0, MissingV2X
		}
		sourceTick(t, s, at, v)
	}
	d, err := s.DailyEnergy(base, base+4*hour)
	if err != nil {
		t.Fatal(err)
	}
	// The house used 2.5 kW for four hours: 10 kWh. Unknown is honest too.
	if d.Missing&MissingLoad == 0 && d.LoadWh > 10000*1.1 {
		t.Fatalf("Home use %.0f Wh, the house used 10000 Wh: the silent car's 3 kW counted for %.1f h", d.LoadWh, (d.LoadWh-10000)/3000)
	}
}
