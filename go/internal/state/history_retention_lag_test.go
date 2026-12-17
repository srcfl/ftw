package state

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// seedBuckets stores one ten-second bucket per series and slot in [from, to),
// and the minute bucket each belongs to.
func seedBuckets(t *testing.T, s *Store, series int, from, to time.Time) {
	t.Helper()
	ids := make([][2]int64, series)
	for i := range ids {
		driver, metric := fmt.Sprintf("driver%02d", i%20), fmt.Sprintf("metric_%03d", i/20)
		if err := s.history.QueryRow(`INSERT INTO ts_drivers(name) VALUES(?) ON CONFLICT(name) DO UPDATE SET name=name RETURNING id`, driver).Scan(&ids[i][0]); err != nil {
			t.Fatal(err)
		}
		if err := s.history.QueryRow(`INSERT INTO ts_metrics(name) VALUES(?) ON CONFLICT(name) DO UPDATE SET name=name RETURNING id`, metric).Scan(&ids[i][1]); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := s.history.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, width := range []int64{HistoryResolutionMS, ArchiveResolutionMS} {
		for _, id := range ids {
			if _, err := tx.Exec(`WITH RECURSIVE slot(ms) AS (SELECT ? UNION ALL SELECT ms+? FROM slot WHERE ms+?<?)
 INSERT INTO ts_buckets SELECT ?,?,ms,?,ms+137,ms+9137,3,3702.6,1200.1,1300.3,1234.2,X'008903410BF9' FROM slot`,
				from.UnixMilli(), width, width, to.UnixMilli(), id[0], id[1], width); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func countBuckets(t *testing.T, s *Store, width, from, to int64) (n int64) {
	t.Helper()
	if err := s.history.QueryRow(`SELECT COUNT(*) FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<?`, width, from, to).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A home with 588 series stores 2 million ten-second buckets a day, 83 333 an
// hour. A modelled SD card took about 10 000 pages from one stage of
// maintenance, so a page has to free more than eight buckets.
func TestRetentionOutpacesALargeHomeOnAnSDCard(t *testing.T) {
	const bucketsAnHour, pagesARun = 83_333, 10_000
	s := freshStore(t)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	from := time.Now().UTC().Truncate(time.Hour).Add(-30 * 24 * time.Hour)
	to := from.Add(20 * time.Minute)
	seedBuckets(t, s, 588, from, to)
	if _, err := s.history.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	// SQLite keeps every page it writes in the WAL while a reader holds it.
	reader, err := s.history.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	var buckets int64
	if err := reader.QueryRow(`SELECT COUNT(*) FROM ts_buckets WHERE resolution_ms=?`, HistoryResolutionMS).Scan(&buckets); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteBucketSpan(context.Background(), HistoryResolutionMS, to.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if left := countBuckets(t, s, HistoryResolutionMS, 0, to.UnixMilli()); left != 0 {
		t.Fatalf("%d expired buckets left", left)
	}
	wal, err := os.Stat(s.historyPath + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	pages := (wal.Size() - 32) / (24 + 4096)
	if run := buckets * pagesARun / pages; run < bucketsAnHour {
		t.Fatalf("%d buckets took %d pages, so one run deletes %d of the %d an hour brings", buckets, pages, run, bucketsAnHour)
	}
}

// A box that fell 30 days behind catches up, and then holds what the policy
// says: seven days at ten seconds and every minute.
func TestThirtyDayBacklogShrinksToThePolicy(t *testing.T) {
	previous := historyStageBudget
	historyStageBudget = time.Second
	t.Cleanup(func() { historyStageBudget = previous })
	s := freshStore(t)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	day := now.Truncate(24 * time.Hour)
	const series = 20
	for _, days := range []int{30, 25, 20, 15, 9, 6, 1} {
		from := day.Add(-time.Duration(days) * 24 * time.Hour)
		seedBuckets(t, s, series, from, from.Add(time.Hour))
	}
	// The minute the policy cuts through stays whole.
	cutoff := bucketStart(now.Add(-plainTenSecondKeep).UnixMilli(), ArchiveResolutionMS)
	seedBuckets(t, s, series, time.UnixMilli(cutoff-60_000), time.UnixMilli(cutoff+60_000))
	minutes := countBuckets(t, s, ArchiveResolutionMS, 0, now.UnixMilli())
	recent := countBuckets(t, s, HistoryResolutionMS, cutoff, now.UnixMilli())

	for runs := 1; countBuckets(t, s, HistoryResolutionMS, 0, cutoff) > 0; runs++ {
		if runs > 60 {
			t.Fatalf("%d expired buckets left after 60 runs", countBuckets(t, s, HistoryResolutionMS, 0, cutoff))
		}
		if err := s.maintainHistory(context.Background(), fixedClock(now)); err != nil {
			t.Fatal(err)
		}
	}
	if got := countBuckets(t, s, HistoryResolutionMS, cutoff, now.UnixMilli()); got != recent {
		t.Fatalf("%d recent buckets left of %d", got, recent)
	}
	if got := countBuckets(t, s, ArchiveResolutionMS, 0, now.UnixMilli()); got != minutes {
		t.Fatalf("%d minutes left of %d", got, minutes)
	}
}
