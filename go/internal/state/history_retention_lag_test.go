package state

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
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

// expiredStore holds an hour of expired ten-second buckets from a few series.
func expiredStore(t *testing.T, series int) (*Store, int64) {
	t.Helper()
	s := freshStore(t)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	from := time.Now().UTC().Truncate(time.Hour).Add(-30 * 24 * time.Hour)
	seedBuckets(t, s, series, from, from.Add(10*time.Minute))
	return s, from.Add(time.Hour).UnixMilli()
}

// A chart read or a live commit on a slow card holds the history longer than a
// batch may take. Each part of maintenance waits for it and then goes on: a
// failed run would leave the box behind for an hour and alarm its owner.
func TestMaintenanceOutwaitsAHeldLock(t *testing.T) {
	const hold = 5 * time.Second
	parts := map[string]func(*Store, context.Context, int64) error{
		"delete": func(s *Store, ctx context.Context, cutoff int64) error {
			return s.deleteBucketSpan(ctx, HistoryResolutionMS, cutoff)
		},
		"minutes": func(s *Store, ctx context.Context, cutoff int64) error {
			return s.rollMinuteHour(ctx, cutoff-HistoryHourResolutionMS)
		},
		"dashboard": func(s *Store, ctx context.Context, cutoff int64) error {
			return s.rollDashboard(ctx, HistoryResolutionMS, ArchiveResolutionMS, cutoff)
		},
		"energy": func(s *Store, ctx context.Context, cutoff int64) error { return s.rollSiteEnergy(ctx, cutoff) },
	}
	for name, part := range parts {
		for _, held := range []string{"chart read", "live commit"} {
			t.Run(name+" behind a "+held, func(t *testing.T) {
				t.Parallel()
				s, cutoff := expiredStore(t, 4)
				if _, err := s.history.Exec(`INSERT INTO history_dashboard VALUES(0,10000,0,9000,3,100,0,0,100,0.5,'{}',X'');
 INSERT INTO history_site_energy VALUES(0,60000,0,60000,60000,1,1,1,1,1,1,1,1)`); err != nil {
					t.Fatal(err)
				}
				lock, unlock := s.historyWriteMu.Lock, s.historyWriteMu.Unlock
				if held == "chart read" {
					lock, unlock = s.archiveViewMu.RLock, s.archiveViewMu.RUnlock
				}
				lock()
				start := time.Now()
				time.AfterFunc(hold, unlock)
				if err := part(s, context.Background(), cutoff); err != nil {
					t.Fatalf("after %s: %v", time.Since(start).Round(time.Second), err)
				}
				if took := time.Since(start); took < hold || took > 2*hold-time.Second {
					t.Fatalf("took %s behind a lock held for %s", took, hold)
				}
			})
		}
	}
}

// Waiting for the history ends with the turn. The run is then pending, not
// failed, and a box that shuts down does not wait for it.
func TestHeldLockLeavesMaintenancePending(t *testing.T) {
	previous := historyStageBudget
	historyStageBudget = 1500 * time.Millisecond
	t.Cleanup(func() { historyStageBudget = previous })
	s, cutoff := expiredStore(t, 4)
	s.historyWriteMu.Lock()
	defer s.historyWriteMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	if err := s.deleteBucketSpan(ctx, HistoryResolutionMS, cutoff); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped with %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %s to stop", took)
	}
	if err := s.maintainHistory(context.Background(), fixedClock(time.Now())); err != nil {
		t.Fatal(err)
	}
	if st := s.HistoryMaintenanceStatus(); st.State != "pending" || st.LastError != "" || st.Failures != 0 {
		t.Fatalf("a held lock reads as %+v", st)
	}
}

// slowDeletes makes the first delete from each series take as long as wait
// says, and counts them.
func slowDeletes(t *testing.T, s *Store, cutoff int64, wait func(n int64) time.Duration) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	fn := fmt.Sprintf("test_slow_delete_%d", time.Now().UnixNano())
	if err := sqlite.RegisterScalarFunction(fn, 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		time.Sleep(wait(n.Add(1)))
		return int64(0), nil
	}); err != nil {
		t.Fatal(err)
	}
	// The pool opens new connections, which know the function.
	s.history.SetMaxIdleConns(0)
	s.history.SetMaxIdleConns(2)
	if _, err := s.history.Exec(fmt.Sprintf(`CREATE TRIGGER slow_delete BEFORE DELETE ON ts_buckets WHEN OLD.start_ms=%d BEGIN SELECT %s(); END`,
		cutoff-HistoryHourResolutionMS, fn)); err != nil {
		t.Fatal(err)
	}
	return &n
}

// A card that stalls for three batches in a row is slow, not broken.
func TestRetentionOutwaitsAStalledCard(t *testing.T) {
	t.Parallel()
	s, cutoff := expiredStore(t, 4)
	slowDeletes(t, s, cutoff, func(n int64) time.Duration {
		if n <= 3 {
			return archiveWriteTimeout + 50*time.Millisecond
		}
		return 0
	})
	if err := s.deleteBucketSpan(context.Background(), HistoryResolutionMS, cutoff); err != nil {
		t.Fatal(err)
	}
	if left := countBuckets(t, s, HistoryResolutionMS, 0, cutoff); left != 0 {
		t.Fatalf("%d expired buckets left", left)
	}
}

// After each batch retention leaves the card alone for as long as it used it.
func TestRetentionRestsAsLongAsItWorks(t *testing.T) {
	t.Parallel()
	const work = bucketDeleteTime + 50*time.Millisecond
	s, cutoff := expiredStore(t, 3)
	batches := slowDeletes(t, s, cutoff, func(int64) time.Duration { return work })
	start := time.Now()
	if err := s.deleteBucketSpan(context.Background(), HistoryResolutionMS, cutoff); err != nil {
		t.Fatal(err)
	}
	if took, worked := time.Since(start), time.Duration(batches.Load())*work; batches.Load() < 3 || took < 2*worked {
		t.Fatalf("%d batches worked %s of %s", batches.Load(), worked, took)
	}
}

// Retention copies its pages into the database itself. Left in the WAL, the
// next live commit would copy them with the writer lock held.
func TestRetentionLeavesNoPagesToTheLiveCommit(t *testing.T) {
	s, cutoff := expiredStore(t, 8)
	if _, err := s.history.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	// Opened as immutable, SQLite reads the database without its WAL.
	count := func() (n int) {
		db, err := sql.Open("sqlite", "file:"+s.historyPath+"?immutable=1")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow(`SELECT COUNT(*) FROM ts_buckets WHERE resolution_ms=? AND start_ms<?`, HistoryResolutionMS, cutoff).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count() == 0 {
		t.Fatal("no expired buckets in the database, so this shows nothing")
	}
	if err := s.deleteBucketSpan(context.Background(), HistoryResolutionMS, cutoff); err != nil {
		t.Fatal(err)
	}
	if left := count(); left != 0 {
		t.Fatalf("%d deleted buckets wait in the WAL", left)
	}
}
