package state

import (
	"testing"
	"time"
)

// A hybrid's battery falls silent while it discharges 2 kW and stays silent
// for three hours: the inverter's battery port sleeps at its floor, or the
// BMS stops answering in the cold. The battery in fact stops, so the meter
// carries the whole 2.5 kW house. The site meter and PV keep reading.
// Home use must not count the battery's last discharge for three hours.
func TestSourceLoadDoesNotHoldASilentBatteryForHours(t *testing.T) {
	const tick, hour = int64(5000), int64(3600000)
	s := sourceStore(t)
	base := time.Now().UTC().Truncate(24*time.Hour).UnixMilli() - 24*hour
	for at := base; at <= base+4*hour; at += tick {
		v := HistorySources{GridW: 500, BatteryW: -2000}
		if at > base+hour {
			v.GridW, v.BatteryW, v.Missing = 2500, 0, MissingBattery
		}
		sourceTick(t, s, at, v)
	}
	d, err := s.DailyEnergy(base, base+4*hour)
	if err != nil {
		t.Fatal(err)
	}
	// The house used 2.5 kW for four hours: 10 kWh. Unknown is honest too.
	if d.Missing&MissingLoad == 0 && d.LoadWh > 10000*1.1 {
		t.Fatalf("Home use %.0f Wh, the house used 10000 Wh: the silent battery's 2 kW counted for %.1f h", d.LoadWh, (d.LoadWh-10000)/2000)
	}
}
