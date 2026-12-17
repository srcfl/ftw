package state

import (
	"context"
	"errors"
	"sort"
	"time"
)

// These bounds apply before allocation. Longer exports must page by time;
// graph callers can request buckets without materializing the raw series.
const maxRawSeriesPoints = 200000
const maxSeriesBuckets = 10000

var ErrHistoryQueryLimit = errors.New("history query exceeds the local limit; use buckets or a shorter time range")

// walkMergedSeriesStats visits one series: its raw rows, then its buckets.
func (s *Store) walkMergedSeriesStats(ctx context.Context, driver, metric string, since, until int64, visit func(BucketSummary) error) error {
	return s.walkMergedSeriesStatsBinned(ctx, driver, metric, since, until, 0, visit)
}

func (s *Store) walkMergedSeriesStatsBinned(ctx context.Context, driver, metric string, since, until, width int64, visit func(BucketSummary) error) error {
	if err := lockContext(ctx, s.archiveViewMu.TryRLock); err != nil {
		return err
	}
	defer s.archiveViewMu.RUnlock()
	if until < since {
		return nil
	}
	rows, err := s.history.QueryContext(ctx, `SELECT s.ts_ms,s.value FROM ts_samples s JOIN ts_drivers d ON d.id=s.driver_id JOIN ts_metrics m ON m.id=s.metric_id WHERE d.name=? AND m.name=? AND s.ts_ms BETWEEN ? AND ? ORDER BY s.ts_ms`, driver, metric, since, until)
	if err != nil {
		return err
	}
	for rows.Next() {
		var ts int64
		var v float64
		if err := rows.Scan(&ts, &v); err != nil {
			rows.Close()
			return err
		}
		if err := visit(rawBucket(ts, v)); err != nil {
			rows.Close()
			return err
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	// The newest detail first: what it stands for is left out from disk.
	newest, hours, driverID, metricID, err := s.windowSeries(driver, metric)
	if err != nil {
		return err
	}
	if width > 0 {
		err = s.walkSQLiteSeriesBuckets(ctx, driver, metric, since, until, width, visit)
	} else {
		err = s.walkAggregateSeries(ctx, driver, metric, since, until, visit)
	}
	if err != nil || driverID == 0 || metricID == 0 {
		return err
	}
	// A long export at the stored resolution comes by the minute.
	coarse := width == 0 && until-since > 7*dayMS
	show := func(rows []BucketSummary) error {
		if coarse {
			rows = minuteBuckets(rows)
		}
		for _, b := range rows {
			if b.LastMS >= since && b.LastMS <= until {
				if err := visit(b); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walkStoredBlocks(ctx, s.history, driverID, metricID, seriesHourOf(since), until, false, func(start int64, rows []BucketSummary) error {
		if hours[start] {
			return nil
		}
		return show(rows)
	}); err != nil {
		return err
	}
	return show(newest)
}

func (s *Store) mergedSeries(ctx context.Context, driver, metric string, since, until int64, maxPoints int) ([]SeriesPoint, error) {
	if maxPoints > maxSeriesBuckets {
		return nil, ErrHistoryQueryLimit
	}
	if maxPoints <= 0 {
		out := make([]SeriesPoint, 0)
		err := s.walkMergedSeriesStats(ctx, driver, metric, since, until, func(b BucketSummary) error {
			if len(out) >= maxRawSeriesPoints {
				return ErrHistoryQueryLimit
			}
			out = append(out, bucketSeriesPoint(b))
			return nil
		})
		if err != nil {
			return nil, err
		}
		// Some older hours have only a summary left. Keep them in
		// stored-resolution exports with their count and envelope.
		summaries := make(map[int64]*seriesBucketAcc)
		if err := s.addSummaryOnlySeriesBuckets(ctx, driver, metric, since, until, 1, summaries); err != nil {
			return nil, err
		}
		for _, summary := range summaries {
			if len(out) >= maxRawSeriesPoints {
				return nil, ErrHistoryQueryLimit
			}
			out = append(out, summary.point())
		}
		sort.Slice(out, func(i, j int) bool { return out[i].TsMs < out[j].TsMs })
		return out, nil
	}
	width := BucketWidthMs(since, until, maxPoints)
	acc := make(map[int64]*seriesBucketAcc)
	err := s.walkMergedSeriesStatsBinned(ctx, driver, metric, since, until, width, func(b BucketSummary) error {
		key := (b.LastMS - since) / width
		a := acc[key]
		if a == nil {
			a = &seriesBucketAcc{}
			acc[key] = a
		}
		a.addBucket(b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.addSummaryOnlySeriesBuckets(ctx, driver, metric, since, until, width, acc); err != nil {
		return nil, err
	}
	keys := make([]int64, 0, len(acc))
	for k := range acc {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]SeriesPoint, 0, len(keys))
	for _, k := range keys {
		a := acc[k]
		out = append(out, a.point())
	}
	return out, nil
}

func (s *Store) onlySeriesSummary(ctx context.Context, driver, metric string, since, until int64) bool {
	if s.hasAggregateSeries(ctx, driver, metric, since, until) {
		return false
	}
	var n int
	err := s.history.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ts_samples s JOIN ts_drivers d ON d.id=s.driver_id JOIN ts_metrics m ON m.id=s.metric_id WHERE d.name=? AND m.name=? AND s.ts_ms BETWEEN ? AND ? LIMIT 1)`, driver, metric, since, until).Scan(&n)
	return err == nil && n == 0
}

func lockContext(ctx context.Context, tryLock func() bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if tryLock() {
			return nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
