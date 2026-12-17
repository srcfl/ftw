package state

import (
	"context"
	"testing"
	"time"
)

func TestLatestForecastIssueAtIsCausal(t *testing.T) {
	store := openForecastArchive(t)
	ctx := context.Background()
	const hour = int64(3_600_000)
	// Two days back: inside the 30-day archive, and not in the future.
	now := time.Now().Add(-48 * time.Hour).UnixMilli()
	base := now - now%hour
	for i, id := range []string{"a", "b", "c"} {
		origin := base + int64(i)*hour
		if err := store.SaveForecastIssue(ctx, archiveIssue(id, origin, origin)); err != nil {
			t.Fatal(err)
		}
	}
	// At b's issue time, b is the newest known; c comes later.
	at := base + hour
	got, ok, err := store.LatestForecastIssueAt(ctx, at-6*hour, at+hour-1)
	if err != nil || !ok || got.ID != "b" {
		t.Fatalf("got %q ok=%v err=%v, want b", got.ID, ok, err)
	}
	// Nothing in the window: no issue, and no long archive opened.
	if _, ok, err := store.LatestForecastIssueAt(ctx, base-10*hour, base-hour); ok || err != nil {
		t.Fatalf("found an issue before any was made: ok=%v err=%v", ok, err)
	}
	if oldest, err := store.OldestHistoryMS(ctx); err != nil || oldest != 0 {
		t.Fatalf("empty history oldest = %d err %v", oldest, err)
	}
	if rows, err := store.LoadArchivedForecastObservations(ctx, 0, base); err != nil || rows != nil {
		t.Fatalf("closed archive gave %v %v", rows, err)
	}
}

func TestFirstHistoryReadsEveryKindOfRowInTheWindow(t *testing.T) {
	ctx := context.Background()
	at := time.Now().Add(-48 * time.Hour).Truncate(time.Hour).UnixMilli()
	for name, record := range map[string]func(*Store, int64) error{
		"one tick":  func(s *Store, ms int64) error { return s.RecordHistory(HistoryPoint{TsMs: ms, JSON: `{}`}) },
		"whole row": func(s *Store, ms int64) error { return s.RecordTick(HistoryPoint{TsMs: ms, JSON: `{}`}, nil) },
		"a flow out": func(s *Store, ms int64) error {
			return s.RecordTick(HistoryPoint{TsMs: ms, Missing: MissingLoad, JSON: `{}`}, nil)
		},
	} {
		s := freshStore(t)
		if err := s.EnableHistoryAggregation(); err != nil {
			t.Fatal(err)
		}
		if got, err := s.FirstHistoryMS(ctx, 0, at); err != nil || got != 0 {
			t.Errorf("%s: an empty history starts at %d, %v", name, got, err)
		}
		for _, ms := range []int64{at - 3_600_000, at, at + 3_600_000} {
			if err := record(s, ms); err != nil {
				t.Fatal(name, err)
			}
		}
		if got, err := s.FirstHistoryMS(ctx, at-1, at+7_200_000); err != nil || got != at {
			t.Errorf("%s: first row = %d, %v, want %d", name, got, err, at)
		}
		if got, err := s.FirstHistoryMS(ctx, at+3_600_001, at+7_200_000); err != nil || got != 0 {
			t.Errorf("%s: first row after the last = %d, %v", name, got, err)
		}
	}
}
