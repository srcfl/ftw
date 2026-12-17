package state

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestHistoryWritesPerDay stores a large home's readings the way the running
// writer does, and counts the bytes and syncs that reach the card.
func TestHistoryWritesPerDay(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	home := newHomeLoad()
	at := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	var ack int64
	commit := func(ticks int) {
		t.Helper()
		var batch []historyBatch
		for range ticks {
			at = at.Add(homeTickMS * time.Millisecond)
			p, samples, seen := home.tick(at)
			batch = append(batch, historyBatch{id: fmt.Sprint(at.UnixMilli()), hash: "x", payload: historyPayload{p, samples, seen}})
		}
		out, err := s.recordHistoryBatches(context.Background(), batch, ack)
		if err != nil {
			t.Fatal(err)
		}
		ack = out.seq
	}
	// Give each series enough rows to fill a page of its own, as on a box.
	for range 16 {
		commit(historyCommitMaxTicks)
	}
	ticks := min(int(historyCommitInterval/(homeTickMS*time.Millisecond)), historyCommitMaxTicks)
	const minutes = 16
	meter := newWriteMeter(t, s.historyPath, true)
	for range minutes * 60_000 / homeTickMS / ticks {
		commit(ticks)
		meter.look(t)
	}
	perDay := func(n int64) int64 { return n * 24 * 60 / minutes }
	t.Logf("%.1f GB and %d syncs a day", float64(perDay(meter.Bytes()))/1e9, perDay(meter.Flushes))
	if got, budget := perDay(meter.Bytes()), int64(10e9); got > budget {
		t.Errorf("history writes %.1f GB a day, over its budget of %.1f", float64(got)/1e9, float64(budget)/1e9)
	}
	if got := perDay(meter.Flushes); got > 2500 {
		t.Errorf("history syncs the card %d times a day", got)
	}
}

// Ticks wait for the next commit most of the time. Maintenance and backup give
// way only when the writer is late.
func TestWorkOnHistoryGoesOnBetweenCommits(t *testing.T) {
	s := freshStore(t)
	s.historyWriter.commitInterval = time.Hour
	for i := range historyCommitMaxTicks - 2 {
		if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: int64(i + 1), Value: 1}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.writeArchiveBatch(ctx, func(context.Context, *sql.Tx) error { return nil }); err != nil {
		t.Fatalf("maintenance waited for a commit that was not late: %v", err)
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
		t.Fatalf("a backup paused at each step while ticks waited for a commit that was not late: %v for %d steps", took, pauses)
	}
	if st := s.HistoryWriterStatus(); st.Pending != historyCommitMaxTicks-2 {
		t.Fatalf("the ticks were meant to wait: %+v", st)
	}
}
