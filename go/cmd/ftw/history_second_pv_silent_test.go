package main

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A site with two PV inverters. Snow covers the Growatt's array and it goes
// silent; the SMA keeps reading 1.5 kW. The meter carries the Growatt's lost
// 400 W, so the house still uses 2.7 kW. Home use must not lose the SMA's
// production: once the silent inverter passes the bridge budget, PV must not
// count as 0 W while another PV source still reads.
func TestHistoryKeepsTheReadingPVWhenASecondInverterIsSilent(t *testing.T) {
	const tick, minute = int64(5000), int64(60000)
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []state.Device{{DriverName: "growatt", Make: "Growatt", Serial: "PV-1"}, {DriverName: "sma", Make: "SMA", Serial: "PV-2"}} {
		if _, err := st.RegisterDevice(d); err != nil {
			t.Fatal(err)
		}
	}
	identity := testEnergyIdentity(st)
	ctrl := tickPersistControl{SiteMeterDriver: "grid"}
	sun := historySun{Lat: 1, Lon: 0, Placed: true}
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-24*time.Hour + 11*time.Hour).UnixMilli()
	tel := telemetry.NewStore()
	tel.Update("grid", telemetry.DerMeter, 800, nil, nil)
	tel.RecordDriverSuccess("grid")
	tel.Update("growatt", telemetry.DerPV, -400, nil, nil)
	tel.RecordDriverSuccess("growatt")
	tel.Update("sma", telemetry.DerPV, -1500, nil, nil)
	tel.RecordDriverSuccess("sma")
	flows := []telemetry.ForecastFlow{{Driver: "grid", DerType: telemetry.DerMeter}, {Driver: "growatt", DerType: telemetry.DerPV}, {Driver: "sma", DerType: telemetry.DerPV}}
	for at := base; at <= base+60*minute; at += tick {
		if at-base == 10*minute {
			tel.DriverHealthMut("growatt").SetOffline()
			tel.Update("grid", telemetry.DerMeter, 1200, nil, nil)
		}
		tel.Get("grid", telemetry.DerMeter).UpdatedAt = time.Now()
		tel.Get("sma", telemetry.DerPV).UpdatedAt = time.Now()
		if at-base < 10*minute {
			tel.Get("growatt", telemetry.DerPV).UpdatedAt = time.Now()
		}
		p, _ := buildHistoryPoint(tel, ctrl, at, time.Minute, telemetry.ForecastOptions{ExpectedFlows: flows})
		p.Sources.AtMS = at
		dark := darkPV(p.Sources, sun)
		p.Sources.Topology += historyDevices(st, tel, identity, buildEnergyObservations(st, tel, ctrl, p, identity), dark)
		if err := st.RecordTickWithEnergy(p, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	chart, err := (&appHistory{st: st}).Window(context.Background(), []string{"load_w"}, 5*minute, base, base+60*minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range chart["load_w"] {
		if m := (x.StartMs - base) / minute; m >= 15 && math.Abs(x.W-2700) > 1 {
			t.Errorf("%d min: Home use %.0f W, the house uses 2700 W", m, x.W)
		}
	}
}
