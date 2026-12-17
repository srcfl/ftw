package state

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Chart detail stays in SQLite: 90 days at ten seconds and five years at one
// hour. Hours retain sum/count and extremes. Raw polls are not part of the
// record. The finer rows of ts_buckets come from releases before ts_blocks and
// keep the ages they had there: seven days at ten seconds, 90 at one minute.
const (
	HistoryHourResolutionMS int64 = 3_600_000
	plainTenSecondKeep            = 7 * 24 * time.Hour
	plainDetailKeep               = 90 * 24 * time.Hour
	plainHourKeep                 = 5 * 365 * 24 * time.Hour
)

// MaintainPlainHistory rolls and prunes chart buckets. It does not touch raw
// sample rows. A clock ahead of the recorded history deletes nothing early.
func (s *Store) MaintainPlainHistory(ctx context.Context, now time.Time) error {
	if s == nil || s.history == nil {
		return nil
	}
	return s.maintainHistory(ctx, now, s.recordedNow)
}

func (s *Store) maintainPlainBuckets(ctx context.Context, clock, now time.Time) error {
	if err := s.maintainSeriesBlocks(ctx, clock, now); err != nil {
		return err
	}
	if err := s.maintainOldBuckets(ctx, now); err != nil {
		return err
	}
	cutoff := bucketStart(now.Add(-plainHourKeep).UnixMilli(), dayMS)
	for _, table := range []string{"ts_series_hour", "ts_aggregate_hours"} {
		if err := s.deletePlainSummaryHours(ctx, table, cutoff); err != nil {
			return err
		}
	}
	return nil
}

// Each delete yields to live collection between bounded steps.
func (s *Store) deletePlainRows(ctx context.Context, query string, args ...any) error {
	const limit = 2048
	for {
		var deleted int64
		if err := s.writeArchiveBatch(ctx, func(ctx context.Context, tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, query, append(args, limit)...)
			if err != nil {
				return err
			}
			deleted, err = res.RowsAffected()
			return err
		}); err != nil || deleted < limit {
			return err
		}
		if err := pauseMaintenance(ctx); err != nil {
			return err
		}
	}
}

// Seek between series using the existing primary key. A time-only scan of
// these tables would revisit years of retained hours in every delete batch.
func (s *Store) deletePlainSummaryHours(ctx context.Context, table string, cutoff int64) error {
	var driver, metric int64
	for {
		err := s.queryNewestRow(ctx, `SELECT driver_id,metric_id FROM `+table+`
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
