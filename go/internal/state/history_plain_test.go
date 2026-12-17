package state

import (
	"context"
	"testing"
	"time"
)

func TestPlainHistoryKeepsBlocksNotRawPolls(t *testing.T) {
	s := freshStore(t)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Minute).UnixMilli()
	for i, v := range []float64{10, 30} {
		if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "grid_w", TsMs: base + int64(i)*1000, Value: v}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	var raw, rows, blocks int
	if err := s.history.QueryRow(`SELECT COUNT(*) FROM ts_samples`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := s.history.QueryRow(`SELECT COUNT(*) FROM ts_buckets`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := s.history.QueryRow(`SELECT COUNT(*) FROM ts_blocks`).Scan(&blocks); err != nil {
		t.Fatal(err)
	}
	if raw != 0 || rows != 0 || blocks != 1 {
		t.Fatalf("raw=%d rows=%d blocks=%d", raw, rows, blocks)
	}
}

func TestPlainHistoryRollsOldMinutesIntoHours(t *testing.T) {
	s := freshStore(t)
	old := time.Now().UTC().Add(-plainDetailKeep - 48*time.Hour).Truncate(time.Hour)
	for i, v := range []float64{10, 30} {
		oldReleaseTick(t, s, []Sample{{Driver: "meter", Metric: "grid_w", TsMs: old.Add(time.Duration(i) * time.Minute).UnixMilli(), Value: v}})
	}
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	if err := s.maintainHistory(context.Background(), time.Now(), fixedClock); err != nil {
		t.Fatal(err)
	}
	if err := s.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sum float64
	var n int64
	hour := old.UnixMilli()
	if left := countBuckets(t, s, ArchiveResolutionMS, hour, hour+HistoryHourResolutionMS); left != 0 {
		t.Fatalf("%d minutes left", left)
	}
	if err := s.history.QueryRow(`SELECT sum_value,n FROM ts_buckets WHERE resolution_ms=? AND start_ms=?`, HistoryHourResolutionMS, hour).Scan(&sum, &n); err != nil || n != 2 || sum != 40 {
		t.Fatalf("n=%d sum=%v: %v", n, sum, err)
	}
	points, err := s.LoadSeriesBucketsOrRaw("meter", "grid_w", hour, hour+HistoryHourResolutionMS-1, 0)
	if err != nil || len(points) != 1 || points[0].N != 2 || points[0].V != 20 {
		t.Fatalf("chart=%+v err=%v", points, err)
	}
}
