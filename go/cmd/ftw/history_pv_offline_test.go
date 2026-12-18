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

// Anders, December 2026: snow covered the panels, the Growatt went silent
// and the watchdog took it offline. The site meter kept reading, yet Home use
// got gaps. A restart while the inverter was silent left PV unknown since
// the writer began, which voided every minute. In daylight a silent PV
// source now counts as 0 W once the bridge budget has passed: Home use
// keeps the meter's evidence as an estimate, and training leaves it out.
func TestHistoryKeepsHomeUseWhilePVIsOfflineInDaylight(t *testing.T) {
	const tick, minute = int64(5000), int64(60000)
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RegisterDevice(state.Device{DriverName: "growatt", Make: "Growatt", Serial: "PV-1"}); err != nil {
		t.Fatal(err)
	}
	identity := testEnergyIdentity(st)
	ctrl := tickPersistControl{SiteMeterDriver: "grid"}
	// Noon UTC on the equator at 0°: daylight.
	sun := historySun{Lat: 1, Lon: 0, Placed: true}
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-24*time.Hour + 11*time.Hour).UnixMilli()
	newTel := func(pv bool) *telemetry.Store {
		tel := telemetry.NewStore()
		tel.Update("grid", telemetry.DerMeter, 800, nil, nil)
		tel.RecordDriverSuccess("grid")
		if pv {
			tel.Update("growatt", telemetry.DerPV, -400, nil, nil)
			tel.RecordDriverSuccess("growatt")
		}
		return tel
	}
	tel := newTel(true)
	for at := base; at <= base+60*minute; at += tick {
		switch at - base {
		case 10 * minute:
			tel.DriverHealthMut("growatt").SetOffline()
		case 30 * minute:
			// Restart: the first tick has no power yet, and the inverter
			// never reports to the new process.
			if err := st.RecordTickWithOptionalHistory(nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			tel = newTel(false)
		}
		tel.Get("grid", telemetry.DerMeter).UpdatedAt = time.Now()
		if r := tel.Get("growatt", telemetry.DerPV); r != nil && at-base < 10*minute {
			r.UpdatedAt = time.Now()
		}
		p, _ := buildHistoryPoint(tel, ctrl, at, time.Minute, telemetry.ForecastOptions{ExpectedFlows: []telemetry.ForecastFlow{{Driver: "grid", DerType: telemetry.DerMeter}, {Driver: "growatt", DerType: telemetry.DerPV}}})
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
	got := map[int64]float64{}
	for _, x := range chart["load_w"] {
		got[(x.StartMs-base)/minute] = x.W
	}
	// Measured, then the meter alone. The five minutes before the restart
	// lose its last tick and stay a gap.
	for m := int64(0); m < 60; m += 5 {
		w, ok := got[m]
		switch {
		case m == 25:
		case !ok:
			t.Errorf("%d min: Home use missing while the meter read", m)
		case m < 10 && math.Abs(w-1200) > 1e-6:
			t.Errorf("%d min: measured Home use %v W, want 1200", m, w)
		case m >= 15 && math.Abs(w-800) > 1e-6:
			t.Errorf("%d min: Home use %v W with PV silent, want the meter's 800", m, w)
		}
	}
	d, err := st.DailyEnergy(base, base+60*minute)
	if err != nil {
		t.Fatal(err)
	}
	if d.Missing&state.MissingLoad != 0 || d.Missing&state.EstimatedLoad == 0 {
		t.Fatalf("Home use quality %s, want a known estimate", d.Missing.Quality())
	}
	intervals, _, err := st.HouseholdIntervals(context.Background(), base, base+60*minute, 5*minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, iv := range intervals {
		if iv.StartMS >= base+10*minute {
			t.Fatalf("training received %d min with PV silent", (iv.StartMS-base)/minute)
		}
	}
	// The interval that ends on the first silent snapshot is an estimate too.
	if len(intervals) != 1 {
		t.Fatalf("training received %d measured intervals, want 1", len(intervals))
	}
}
