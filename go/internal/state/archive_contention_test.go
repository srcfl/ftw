package state

import (
	"context"
	"testing"
	"time"
)

func TestPartialHourQueriesWithLiveWrites(t *testing.T) {
	s := freshStore(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-7 * 24 * time.Hour).UnixMilli()
	if err := s.RecordSamples([]Sample{
		{Driver: "meter", Metric: "power", TsMs: base, Value: 999},
		{Driver: "meter", Metric: "power", TsMs: base + 1, Value: 10},
		{Driver: "meter", Metric: "power", TsMs: base + 24*seriesHourMs, Value: 20},
		{Driver: "meter", Metric: "power", TsMs: base + 72*seriesHourMs + 1, Value: 30},
		{Driver: "meter", Metric: "power", TsMs: base + 72*seriesHourMs + 2, Value: 999},
	}); err != nil {
		t.Fatal(err)
	}
	setSeriesHoursReady(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		points, err := s.LoadSeriesBucketsContext(ctx, "meter", "power", base+1, base+72*seriesHourMs+1, 400)
		cancel()
		if err != nil {
			t.Fatal("hourly query:", err)
		}
		var n int64
		var sum float64
		for _, p := range points {
			n += p.N
			sum += p.V * float64(p.N)
		}
		if n != 3 || sum != 60 {
			t.Fatalf("partial boundaries included or lost samples: n=%d sum=%v", n, sum)
		}
		if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: base + 96*seriesHourMs + int64(i), Value: float64(i)}}, nil); err != nil {
			t.Fatal(err)
		}
		ctx, cancel = context.WithTimeout(context.Background(), time.Second)
		err = s.FlushHistory(ctx)
		cancel()
		if err != nil {
			t.Fatal("live commit:", err)
		}
	}
	if st := s.HistoryWriterStatus(); st.Accepted != 8 || st.Committed != 8 || st.Pending != 0 || st.Rejected != 0 || st.LastError != "" {
		t.Fatalf("live writes did not remain durable: %+v", st)
	}
}
