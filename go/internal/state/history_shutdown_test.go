package state

import (
	"strings"
	"testing"
	"time"
)

// A stop saves what it holds with one short write, before the devices are let
// go, and stores it in history.db at Close.
func TestStopHistorySavesToTheJournalAndCloseStores(t *testing.T) {
	s := freshStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.saveInterval.Store(int64(time.Hour))
	for i := 1; i <= 4; i++ {
		enqueue(t, s, int64(i), float64(i))
	}
	before := disk.commits.Load()
	if err := s.StopHistory(); err != nil {
		t.Fatal(err)
	}
	if st := s.HistoryWriterStatus(); st.Accepted != 4 || st.Committed != 4 || st.Pending != 0 || !st.Stopping {
		t.Fatalf("incomplete shutdown: %+v", st)
	}
	if n := disk.commits.Load() - before; n != 0 {
		t.Fatalf("the stop made %d commits to history.db", n)
	}
	if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "live", Metric: "power", TsMs: 5, Value: 5}}, nil); err == nil {
		t.Fatal("accepted data after shutdown")
	}
	if err := s.StopHistory(); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	path := s.mainDBPath
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if records, _, err := readJournalOf(t, path); err != nil || len(records) != 0 {
		t.Fatalf("a clean stop left %d journal records: %v", len(records), err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.LoadSeries("live", "power", 0, HistoryResolutionMS, 0); err != nil || len(got) != 1 || got[0].Value != 2.5 {
		t.Fatalf("accepted samples missing: %v %v", got, err)
	}
}

func TestStopHistoryDoesNotWaitForAStuckCard(t *testing.T) {
	s := sourceStore(t)
	s.historyWriter.shutdownTimeout = 50 * time.Millisecond
	s.historyWriteMu.Lock() // a write that does not end
	enqueueOnly := []Sample{{Driver: "live", Metric: "power", TsMs: 1, Value: 1}}
	if err := s.EnqueueTelemetryTick(nil, enqueueOnly, nil); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err := s.StopHistory()
	if err == nil || !strings.Contains(err.Error(), "1 ticks uncommitted") || time.Since(started) > 5*time.Second {
		t.Fatalf("shutdown after %v: %v", time.Since(started), err)
	}
	if st := s.HistoryWriterStatus(); st.Committed != 0 || st.Pending != 1 {
		t.Fatalf("lost failure state: %+v", st)
	}
	s.historyWriteMu.Unlock()
}
