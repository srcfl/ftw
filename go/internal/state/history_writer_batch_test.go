package state

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func enqueue(t testing.TB, s *Store, ts int64, value float64) {
	t.Helper()
	if err := s.EnqueueTelemetryTick(nil, []Sample{{TsMs: ts, Driver: "live", Metric: "power", Value: value}}, nil); err != nil {
		t.Fatal(err)
	}
}

func waitForHistory(t testing.TB, s *Store, what string, ok func(HistoryWriterStatus) bool) HistoryWriterStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := s.HistoryWriterStatus()
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %+v", what, st)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHistoryWriterSavesTogetherAfterTheInterval(t *testing.T) {
	s := sourceStore(t)
	s.historyWriter.saveInterval.Store(int64(80 * time.Millisecond))
	enqueue(t, s, 1, 1)
	enqueue(t, s, 2, 2)
	time.Sleep(25 * time.Millisecond)
	if st := s.HistoryWriterStatus(); st.Committed != 0 {
		t.Fatalf("saved before the interval: %+v", st)
	}
	// Readers do not wait for the card.
	if got, err := s.LatestSample("live", "power"); err != nil || got.Value != 2 {
		t.Fatalf("newest sample %+v %v", got, err)
	}
	waitForHistory(t, s, "the save did not land", func(st HistoryWriterStatus) bool { return st.Committed == 2 })
	got, err := s.LoadSeries("live", "power", 0, HistoryResolutionMS, 0)
	if err != nil || len(got) != 1 || got[0].Value != 1.5 {
		t.Fatalf("series=%v %v", got, err)
	}
}

func TestHistoryWriterHoldsTicksAgainAfterFlush(t *testing.T) {
	s := sourceStore(t)
	s.historyWriter.saveInterval.Store(int64(time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := uint64(1); i <= 2; i++ {
		enqueue(t, s, int64(i), 1)
		time.Sleep(50 * time.Millisecond)
		if st := s.HistoryWriterStatus(); st.Committed != i-1 || st.Pending != 1 {
			t.Fatalf("tick %d was saved before the interval: %+v", i, st)
		}
		if err := s.FlushHistory(ctx); err != nil {
			t.Fatal(err)
		}
		if st := s.HistoryWriterStatus(); st.Committed != i || st.Pending != 0 {
			t.Fatalf("flush %d: %+v", i, st)
		}
	}
}

// A reading that history.db can never take must not stop the ones after it.
func TestHistoryWriterRefusesOneTickAndGoesOn(t *testing.T) {
	s := sourceStore(t)
	bad := ledgerObservation("meter", AssetGridMeter, FlowGridImport, 1000, energyPtr(1), nil)
	if _, err := s.history.Exec(`CREATE TRIGGER no_bad BEFORE INSERT ON energy_assets BEGIN SELECT RAISE(ABORT,'refused by the test'); END`); err != nil {
		t.Fatal(err)
	}
	p := HistoryPoint{TsMs: 1000, GridW: 9}
	if err := s.EnqueueTelemetryTick(&p, nil, []EnergyObservation{bad}); err != nil {
		t.Fatal(err)
	}
	enqueue(t, s, 2000, 5)
	if err := s.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := s.HistoryWriterStatus(); st.Committed != 1 || st.Rejected != 1 || st.Pending != 0 || st.LastRejectError == "" {
		t.Fatalf("status=%+v", st)
	}
	if rows, err := s.LoadHistory(0, 3000, 0); err != nil || len(rows) != 0 {
		t.Fatalf("the refused tick left a part behind: %+v %v", rows, err)
	}
	if got, err := s.LatestSample("live", "power"); err != nil || got.Value != 5 {
		t.Fatalf("the tick after it: %+v %v", got, err)
	}
}

// One reading half a year after the last, on a slow card, once stopped all
// history after it.
func TestOneSlowTickDoesNotStopHistory(t *testing.T) {
	s := freshStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Minute).UnixMilli()
	counter := func(at int64, wh float64) []EnergyObservation {
		return []EnergyObservation{ledgerObservation("meter", AssetGridMeter, FlowGridImport, at, energyPtr(wh), energyPtr(0))}
	}
	if err := s.RecordTickWithOptionalHistory(nil, nil, counter(base-182*dayMS, 100)); err != nil {
		t.Fatal(err)
	}
	// A commit lasts as long as 50 ticks: at a tick each three seconds, more
	// than two minutes.
	disk.slow.Store(int64(time.Second))
	s.historyWriter.saveInterval.Store(int64(20 * time.Millisecond))
	for i := int64(0); i < 100; i++ {
		at := base + i*1000
		if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "grid_w", TsMs: at, Value: float64(i)}}, counter(at, 5000+float64(i))); err != nil {
			t.Fatal(i, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	started := time.Now()
	waitForHistory(t, s, "history stopped", func(st HistoryWriterStatus) bool { return st.Committed == 100 && st.Rejected == 0 })
	t.Logf("100 ticks safe after %v", time.Since(started).Round(time.Millisecond))
	disk.slow.Store(0)
	var wh float64
	if err := s.queryNewestRow(context.Background(), `SELECT SUM(energy_wh) FROM energy_ledger_entries`).Scan(&wh); err != nil || wh < 4998.9 || wh > 4999.1 {
		t.Fatalf("energy %v %v", wh, err)
	}
}

func TestHistoryWriterSaysWhenTheCardHoldsAWrite(t *testing.T) {
	now := time.Now().UnixMilli()
	for since, want := range map[int64]bool{0: false, now: false, now - 60_000: true} {
		if got := (HistoryWriterStatus{BusySinceMS: since}).Stuck(); got != want {
			t.Errorf("busy since %d: stuck=%v", now-since, got)
		}
	}
	s := freshStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	disk.slow.Store(int64(300 * time.Millisecond))
	s.historyWriter.saveInterval.Store(int64(0))
	enqueue(t, s, now, 1)
	waitForHistory(t, s, "a write under way does not show", func(st HistoryWriterStatus) bool { return st.BusySinceMS != 0 })
	waitForHistory(t, s, "the write still shows after it ended", func(st HistoryWriterStatus) bool { return st.BusySinceMS == 0 && st.Committed == 1 })
}

// Ticks wait for the next save most of the time. Maintenance and backup give way
// only when the writer is late.
func TestWorkOnHistoryGoesOnBetweenSaves(t *testing.T) {
	s := freshStore(t)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.saveInterval.Store(int64(time.Hour))
	for i := range historySaveMaxTicks - 2 {
		if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: int64(i + 1), Value: 1}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.writeArchiveBatch(ctx, func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatalf("maintenance waited for a save that was not late: %v", err)
	}
	pauses := 0
	s.backupPause = nil
	yield := s.backupCopyYield(ctx)
	began := time.Now()
	for range 100 {
		if err := yield(); err != nil {
			t.Fatal(err)
		}
		pauses++
	}
	if took := time.Since(began); took > time.Second {
		t.Fatalf("a backup paused at each step while ticks waited for a save that was not late: %v for %d steps", took, pauses)
	}
	if st := s.HistoryWriterStatus(); st.Pending != historySaveMaxTicks-2 {
		t.Fatalf("the ticks were meant to wait: %+v", st)
	}
}
