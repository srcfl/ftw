package state

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"
)

// oldBucketTime is how long one step may go on to further series. Readers of
// the newest rows wait for a step.
const oldBucketTime = 250 * time.Millisecond

// maintainOldBuckets ages out ts_buckets, whose ten-second and minute rows come
// from older releases. A page there holds some forty rows in a row of one
// series, so each step takes a whole day of one series after another: an hour
// at a time would write the pages at the edges 24 times.
func (s *Store) maintainOldBuckets(ctx context.Context, now time.Time) error {
	cutoff := func(keep time.Duration) int64 { return bucketStart(now.Add(-keep).UnixMilli(), dayMS) }
	if err := s.eachOldBucketDay(ctx, HistoryResolutionMS, cutoff(plainTenSecondKeep), func(ctx context.Context, tx *sql.Tx, driver, metric, from, to int64) error {
		return deleteOldBuckets(ctx, tx, HistoryResolutionMS, driver, metric, from, to)
	}); err != nil {
		return err
	}
	if err := s.eachOldBucketDay(ctx, ArchiveResolutionMS, cutoff(plainDetailKeep), rollOldMinutes); err != nil {
		return err
	}
	return s.eachOldBucketDay(ctx, HistoryHourResolutionMS, cutoff(plainHourKeep), func(ctx context.Context, tx *sql.Tx, driver, metric, from, to int64) error {
		return deleteOldBuckets(ctx, tx, HistoryHourResolutionMS, driver, metric, from, to)
	})
}

// eachOldBucketDay calls do for each series of each day with rows of one width
// before cutoff, oldest first. It looks for them in what is committed, so it
// passes each day once, and leaves rows that a step before it wrote for the
// next run.
func (s *Store) eachOldBucketDay(ctx context.Context, resolution, cutoff int64, do func(ctx context.Context, tx *sql.Tx, driver, metric, from, to int64) error) error {
	for to := int64(math.MinInt64); ; {
		var first sql.NullInt64
		if err := s.history.QueryRowContext(ctx, `SELECT MIN(start_ms) FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<?`, resolution, to, cutoff).Scan(&first); err != nil {
			return err
		}
		if !first.Valid {
			return nil
		}
		from := bucketStart(first.Int64, dayMS)
		to = min(cutoff, from+dayMS)
		series, err := s.oldBucketSeries(ctx, resolution, from, to)
		if err != nil {
			return err
		}
		for len(series) > 0 {
			var began time.Time
			if err := s.writeArchiveBatch(ctx, func(ctx context.Context, tx *sql.Tx) error {
				began = time.Now() // after the wait for others
				for done := false; len(series) > 0 && !done; done = time.Since(began) > oldBucketTime {
					if err := do(ctx, tx, series[0][0], series[0][1], from, to); err != nil {
						return err
					}
					series = series[1:]
				}
				return nil
			}); err != nil {
				return fmt.Errorf("age out old device history: %w", err)
			}
			if err := restAsLong(ctx, time.Since(began)); err != nil {
				return err
			}
		}
	}
}

// oldBucketSeries lists the series with rows of one width in [from, to). It
// reads the rows too and takes no lock, so the steps find their pages in memory
// and do not wait for the card while others wait for them. A series that a step
// has just emptied may still be among them, and costs that step nothing.
func (s *Store) oldBucketSeries(ctx context.Context, resolution, from, to int64) ([][2]int64, error) {
	rows, err := s.history.QueryContext(ctx, `SELECT driver_id,metric_id,SUM(n) FROM ts_buckets
 WHERE resolution_ms=? AND start_ms>=? AND start_ms<? GROUP BY driver_id,metric_id`, resolution, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var key [2]int64
		var n int64
		if err := rows.Scan(&key[0], &key[1], &n); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func deleteOldBuckets(ctx context.Context, tx *sql.Tx, resolution, driver, metric, from, to int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM ts_buckets WHERE driver_id=? AND metric_id=? AND resolution_ms=? AND start_ms>=? AND start_ms<?`,
		driver, metric, resolution, from, to)
	return err
}

// rollOldMinutes turns one series' minutes into hours. Both lie in the same
// transaction, so a chart never sees a part of an hour.
func rollOldMinutes(ctx context.Context, tx *sql.Tx, driver, metric, from, to int64) error {
	hours := map[int64]BucketSummary{}
	if err := readOldBuckets(ctx, tx, driver, metric, from, to, `resolution_ms=60000`, func(b BucketSummary) {
		sum := hours[seriesHourOf(b.StartMS)]
		sum.merge(b)
		hours[seriesHourOf(b.StartMS)] = sum
	}); err != nil {
		return err
	}
	for hour, b := range hours {
		if err := addOldHour(ctx, tx, driver, metric, hour, b); err != nil {
			return err
		}
	}
	return deleteOldBuckets(ctx, tx, ArchiveResolutionMS, driver, metric, from, to)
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
