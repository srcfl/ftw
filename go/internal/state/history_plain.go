package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Chart detail stays in SQLite: seven days at ten seconds, 90 days at one
// minute, and five years at one hour. Rollups retain sum/count and extremes.
// Raw polls are not part of the record.
const (
	HistoryHourResolutionMS int64 = 3_600_000
	plainTenSecondKeep            = 7 * 24 * time.Hour
	plainMinuteKeep               = 90 * 24 * time.Hour
	plainHourKeep                 = 5 * 365 * 24 * time.Hour
)

// MaintainPlainHistory rolls and prunes chart buckets. It does not touch raw
// sample rows. A clock ahead of the recorded history deletes nothing early.
func (s *Store) MaintainPlainHistory(ctx context.Context, now time.Time) error {
	if s == nil || s.history == nil {
		return nil
	}
	return s.maintainHistory(ctx, func(ctx context.Context) (time.Time, error) { return s.recordedNow(ctx, now) })
}

func (s *Store) maintainPlainBuckets(ctx context.Context, now time.Time) error {
	// Retain the whole boundary minute so its fine rows do not hide a
	// complete minute summary after only part of the fine data is deleted.
	cutoff10 := bucketStart(now.Add(-plainTenSecondKeep).UnixMilli(), ArchiveResolutionMS)
	if err := s.deleteBucketSpan(ctx, HistoryResolutionMS, cutoff10); err != nil {
		return err
	}
	cutoffMin := now.Add(-plainMinuteKeep).UnixMilli()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var first sql.NullInt64
		if err := s.history.QueryRowContext(ctx, `SELECT MIN(start_ms) FROM ts_buckets WHERE resolution_ms=? AND start_ms<?`, ArchiveResolutionMS, cutoffMin).Scan(&first); err != nil {
			return err
		}
		if !first.Valid {
			break
		}
		hour := bucketStart(first.Int64, HistoryHourResolutionMS)
		if hour+HistoryHourResolutionMS > cutoffMin {
			break
		}
		if err := s.rollMinuteHour(ctx, hour); err != nil {
			return err
		}
	}
	cutoffHour := bucketStart(now.Add(-plainHourKeep).UnixMilli(), HistoryHourResolutionMS)
	if err := s.deleteBucketSpan(ctx, HistoryHourResolutionMS, cutoffHour); err != nil {
		return err
	}
	for _, table := range []string{"ts_series_hour", "ts_aggregate_hours"} {
		if err := s.deletePlainSummaryHours(ctx, table, cutoffHour); err != nil {
			return err
		}
	}
	return nil
}

// Each delete yields to live collection between bounded commits. A slow
// card reduces the row budget without discarding already committed work.
func (s *Store) deletePlainRows(ctx context.Context, query string, args ...any) error {
	limit := 2048
	for {
		var deleted int64
		err := s.writeArchiveBatch(ctx, func(ctx context.Context, tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, query, append(args, limit)...)
			if err != nil {
				return err
			}
			deleted, err = res.RowsAffected()
			return err
		})
		if err != nil {
			if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if limit == 1 {
				return fmt.Errorf("history maintenance cannot commit one item within its write budget: %w", err)
			}
			limit = max(1, limit/2)
		} else if deleted < int64(limit) {
			return nil
		}
		if err := pauseMaintenance(ctx); err != nil {
			return err
		}
	}
}

func (s *Store) deleteBucketSpan(ctx context.Context, resolution, cutoff int64) error {
	return s.deletePlainRows(ctx, `DELETE FROM ts_buckets
 WHERE (driver_id,metric_id,start_ms,resolution_ms) IN (
 SELECT driver_id,metric_id,start_ms,resolution_ms FROM ts_buckets
 WHERE resolution_ms=? AND start_ms<? ORDER BY start_ms LIMIT ?)`, resolution, cutoff)
}

// Seek between series using the existing primary key. A time-only scan of
// these tables would revisit years of retained hours in every delete batch.
func (s *Store) deletePlainSummaryHours(ctx context.Context, table string, cutoff int64) error {
	var driver, metric int64
	for {
		err := s.history.QueryRowContext(ctx, `SELECT driver_id,metric_id FROM `+table+`
 WHERE (driver_id,metric_id)>(?,?) ORDER BY driver_id,metric_id LIMIT 1`, driver, metric).Scan(&driver, &metric)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.deletePlainRows(ctx, `DELETE FROM `+table+`
 WHERE (driver_id,metric_id,hour_ms) IN (
 SELECT driver_id,metric_id,hour_ms FROM `+table+`
 WHERE driver_id=? AND metric_id=? AND hour_ms<? ORDER BY hour_ms LIMIT ?)`, driver, metric, cutoff); err != nil {
			return err
		}
	}
}

// Roll complete series-hours atomically: charts must never see a partly
// pruned hour. Preparation uses a snapshot outside the live writer lock.
func (s *Store) rollMinuteHour(ctx context.Context, hour int64) error {
	end := hour + HistoryHourResolutionMS
	limit := 32
	for {
		var groups map[[2]int64]BucketSummary
		err := s.rollupTransaction(ctx, func(ctx context.Context, tx *sql.Tx) error {
			groups = make(map[[2]int64]BucketSummary)
			rows, err := tx.QueryContext(ctx, `SELECT driver_id,metric_id,first_ms,last_ms,n,sum_value,min_value,max_value,last_value
 FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<? AND (driver_id,metric_id) IN (
 SELECT driver_id,metric_id FROM ts_buckets WHERE resolution_ms=? AND start_ms>=? AND start_ms<?
 GROUP BY driver_id,metric_id LIMIT ?) ORDER BY driver_id,metric_id,start_ms`,
				ArchiveResolutionMS, hour, end, ArchiveResolutionMS, hour, end, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var key [2]int64
				var b BucketSummary
				if err := rows.Scan(&key[0], &key[1], &b.FirstMS, &b.LastMS, &b.N, &b.Sum, &b.Min, &b.Max, &b.Last); err != nil {
					return err
				}
				merged := groups[key]
				merged.merge(b)
				groups[key] = merged
			}
			return rows.Err()
		}, func(ctx context.Context, tx *sql.Tx) error {
			for key, b := range groups {
				if _, err := tx.ExecContext(ctx, `INSERT INTO ts_buckets(driver_id,metric_id,start_ms,resolution_ms,first_ms,last_ms,n,sum_value,min_value,max_value,last_value,seen_ms)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,X'') ON CONFLICT(driver_id,metric_id,start_ms,resolution_ms) DO UPDATE SET
 first_ms=MIN(first_ms,excluded.first_ms),last_ms=MAX(last_ms,excluded.last_ms),
 last_value=CASE WHEN excluded.last_ms>=last_ms THEN excluded.last_value ELSE last_value END,
 n=n+excluded.n,sum_value=sum_value+excluded.sum_value,min_value=MIN(min_value,excluded.min_value),max_value=MAX(max_value,excluded.max_value)`,
					key[0], key[1], hour, HistoryHourResolutionMS, b.FirstMS, b.LastMS, b.N, b.Sum, b.Min, b.Max, b.Last); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM ts_buckets WHERE driver_id=? AND metric_id=? AND resolution_ms=? AND start_ms>=? AND start_ms<?`,
					key[0], key[1], ArchiveResolutionMS, hour, end); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if limit == 1 {
				return fmt.Errorf("history maintenance cannot commit one item within its write budget: %w", err)
			}
			limit = max(1, limit/2)
		} else if len(groups) < limit {
			return nil
		}
		if err := pauseMaintenance(ctx); err != nil {
			return err
		}
	}
}
