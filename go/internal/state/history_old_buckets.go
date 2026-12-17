package state

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
)

// oldBucketRows is about how many rows one step takes. Readers of the newest
// rows wait for a step.
const oldBucketRows = 16_384

// maintainOldBuckets ages out ts_buckets, whose ten-second and minute rows come
// from older releases. Each step takes the oldest rows of every series, in the
// order of idx_bucket_age. One series after another, each step changed that
// index's pages of the whole day, so that memory and the WAL grew with the
// number of series.
func (s *Store) maintainOldBuckets(ctx context.Context, now time.Time) error {
	cutoff := func(keep time.Duration) int64 { return bucketStart(now.Add(-keep).UnixMilli(), dayMS) }
	if err := s.eachOldBucketStep(ctx, HistoryResolutionMS, cutoff(plainTenSecondKeep), 1, deleteOldBuckets); err != nil {
		return err
	}
	if err := s.eachOldBucketStep(ctx, ArchiveResolutionMS, cutoff(plainDetailKeep), HistoryHourResolutionMS, rollOldMinutes); err != nil {
		return err
	}
	return s.eachOldBucketStep(ctx, HistoryHourResolutionMS, cutoff(plainHourKeep), 1, deleteOldBuckets)
}

// eachOldBucketStep calls do for the rows of one width before cutoff, oldest
// first, some oldBucketRows of them at a time and whole spans of align. It
// looks for them in what is committed, so it passes each span once, and leaves
// rows that a step before it wrote for the next run.
func (s *Store) eachOldBucketStep(ctx context.Context, resolution, cutoff, align int64, do func(ctx context.Context, tx *sql.Tx, resolution, from, to int64) error) error {
	for at := int64(math.MinInt64); ; {
		var first sql.NullInt64
		if err := s.history.QueryRowContext(ctx, `SELECT MIN(start_ms) FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<?`, resolution, at, cutoff).Scan(&first); err != nil {
			return err
		}
		if !first.Valid {
			return nil
		}
		from := bucketStart(first.Int64, align)
		to := cutoff
		var next int64
		switch err := s.history.QueryRowContext(ctx, `SELECT start_ms FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<? ORDER BY start_ms LIMIT 1 OFFSET ?`,
			resolution, from, cutoff, oldBucketRows).Scan(&next); {
		case err == nil:
			to = min(cutoff, max(bucketStart(next, align), from+align))
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		// Read the rows first, without a lock, so that the step finds them in
		// memory and does not wait for the card while others wait for it.
		var n sql.NullInt64
		if err := s.history.QueryRowContext(ctx, `SELECT SUM(n) FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<?`, resolution, from, to).Scan(&n); err != nil {
			return err
		}
		var began time.Time
		if err := s.writeArchiveBatch(ctx, func(ctx context.Context, tx *sql.Tx) error {
			began = time.Now() // after the wait for others
			return do(ctx, tx, resolution, from, to)
		}); err != nil {
			return fmt.Errorf("age out old device history: %w", err)
		}
		if err := restAsLong(ctx, time.Since(began)); err != nil {
			return err
		}
		at = to
	}
}

func deleteOldBuckets(ctx context.Context, tx *sql.Tx, resolution, from, to int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<?`, resolution, from, to)
	return err
}

// rollOldMinutes turns the minutes of whole hours into hours. Both lie in the
// same transaction, so a chart never sees a part of an hour.
func rollOldMinutes(ctx context.Context, tx *sql.Tx, resolution, from, to int64) error {
	type hourKey struct{ driver, metric, hour int64 }
	hours := map[hourKey]BucketSummary{}
	rows, err := tx.QueryContext(ctx, `SELECT driver_id,metric_id,start_ms,resolution_ms,first_ms,last_ms,n,sum_value,min_value,max_value,last_value FROM ts_buckets
 WHERE resolution_ms=? AND start_ms>=? AND start_ms<?`, resolution, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k hourKey
		var b BucketSummary
		if err := rows.Scan(&k.driver, &k.metric, &b.StartMS, &b.ResolutionMS, &b.FirstMS, &b.LastMS, &b.N, &b.Sum, &b.Min, &b.Max, &b.Last); err != nil {
			return err
		}
		k.hour = seriesHourOf(b.StartMS)
		sum := hours[k]
		sum.merge(b)
		hours[k] = sum
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	// In the order of the table, which keeps the hours of a series together.
	keys := slices.SortedFunc(maps.Keys(hours), func(a, b hourKey) int {
		return cmp.Or(cmp.Compare(a.driver, b.driver), cmp.Compare(a.metric, b.metric), cmp.Compare(a.hour, b.hour))
	})
	for _, k := range keys {
		if err := addOldHour(ctx, tx, k.driver, k.metric, k.hour, hours[k]); err != nil {
			return err
		}
	}
	return deleteOldBuckets(ctx, tx, resolution, from, to)
}

func addOldHour(ctx context.Context, tx *sql.Tx, driver, metric, hour int64, b BucketSummary) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ts_buckets(driver_id,metric_id,start_ms,resolution_ms,first_ms,last_ms,n,sum_value,min_value,max_value,last_value,seen_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,X'') ON CONFLICT(driver_id,metric_id,start_ms,resolution_ms) DO UPDATE SET
 first_ms=MIN(first_ms,excluded.first_ms),last_ms=MAX(last_ms,excluded.last_ms),
 last_value=CASE WHEN excluded.last_ms>=last_ms THEN excluded.last_value ELSE last_value END,
 n=n+excluded.n,sum_value=sum_value+excluded.sum_value,min_value=MIN(min_value,excluded.min_value),max_value=MAX(max_value,excluded.max_value)`,
		driver, metric, hour, HistoryHourResolutionMS, b.FirstMS, b.LastMS, b.N, b.Sum, b.Min, b.Max, b.Last)
	return err
}

func readOldBuckets(ctx context.Context, tx *sql.Tx, driver, metric, from, to int64, widths string, add func(BucketSummary)) error {
	rows, err := tx.QueryContext(ctx, `SELECT start_ms,resolution_ms,first_ms,last_ms,n,sum_value,min_value,max_value,last_value FROM ts_buckets
 WHERE driver_id=? AND metric_id=? AND start_ms>=? AND start_ms<? AND `+widths+` ORDER BY start_ms`, driver, metric, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var b BucketSummary
		if err := rows.Scan(&b.StartMS, &b.ResolutionMS, &b.FirstMS, &b.LastMS, &b.N, &b.Sum, &b.Min, &b.Max, &b.Last); err != nil {
			return err
		}
		add(b)
	}
	return rows.Err()
}
