package state

import (
	"context"
	"testing"
	"time"
)

// At a quarter boundary the plan steps the battery from idle to 1.3 kW of
// charging while 2.4 kW of PV exports and the house uses 25 W. The battery
// reports its new power a few seconds before the site meter does, so for
// those ticks the instantaneous balance is negative. Every device read the
// whole minute. Its Home use is near zero, not unknown: the chart keeps
// the minute, as an estimate, and training does not learn from it.
func TestSourceLoadKeepsAMinuteASetpointStepSkewsBelowZero(t *testing.T) {
	const tick = int64(2000)
	s := sourceStore(t)
	quarter := time.Now().UTC().Truncate(24*time.Hour).UnixMilli() - 24*3600000 + 9*3600000
	const houseW, pvW, chargeW = 25.0, -2400.0, 1300.0
	for at := quarter - 60000; at <= quarter+120000; at += tick {
		v := HistorySources{PVW: pvW}
		if at >= quarter {
			v.BatteryW = chargeW
		}
		v.GridW = houseW + v.PVW + v.BatteryW
		// The meter still shows the export from before the step.
		if at >= quarter && at < quarter+2*tick {
			v.GridW = houseW + pvW
		}
		sourceTick(t, s, at, v)
	}
	ctx := context.Background()
	minutes, err := s.sourceLoadBuckets(ctx, quarter, quarter+60000, 60000)
	if err != nil || len(minutes) != 1 {
		t.Fatal("minute evidence unavailable", err)
	}
	if minutes[0].missing&MissingLoad != 0 {
		t.Fatalf("Home use of the minute after the step is unknown (%.2f Wh), though every device read", minutes[0].wh)
	}
	if minutes[0].wh != 0 || minutes[0].missing&EstimatedLoad == 0 {
		t.Fatalf("minute after the step: %.2f Wh, missing %b; want 0 Wh as an estimate", minutes[0].wh, minutes[0].missing)
	}
	web, err := s.LoadHistory(quarter, quarter+60000, 1)
	if err != nil || len(web) != 1 || web[0].Missing&MissingLoad != 0 {
		t.Fatal("chart lost the minute after the step", err)
	}
	if got, _, err := s.HouseholdIntervals(ctx, quarter, quarter+60000, 60000); err != nil || len(got) != 0 {
		t.Fatalf("training learned from the skewed minute: %v %v", got, err)
	}
}
