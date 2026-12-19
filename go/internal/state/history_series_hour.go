package state

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
)

const (
	seriesHourMs         int64 = 60 * 60 * 1000
	seriesHourMinSpanMs        = 48 * seriesHourMs
	seriesHoursMigration       = "ts-series-hour-v1"
)

func useSeriesHourRollup(sinceMs, untilMs int64) bool {
	if untilMs < sinceMs {
		return false
	}
	return untilMs-sinceMs+1 >= seriesHourMinSpanMs
}

type seriesHourKey struct {
	driverID, metricID, hourMs int64
}

func seriesHourOf(tsMs int64) int64 {
	if tsMs >= 0 {
		return (tsMs / seriesHourMs) * seriesHourMs
	}
	// Floor division for negative timestamps used in tests.
	h := tsMs / seriesHourMs * seriesHourMs
	if tsMs%seriesHourMs != 0 {
		h -= seriesHourMs
	}
	return h
}

func (s *Store) seriesHoursReady() bool {
	ready, _ := s.seriesHoursKnown()
	return ready
}

// seriesHoursKnown is seriesHoursReady, and the error of a history.db that
// could not say.
func (s *Store) seriesHoursKnown() (bool, error) {
	if s == nil || s.history == nil {
		return false, errors.New("live history is unavailable")
	}
	var n int
	if err := s.history.QueryRow(`SELECT COUNT(*) FROM history_migrations WHERE name=?`, seriesHoursMigration).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// seriesHourStatus says "not_imported" on a box whose older device history was
// never fully imported, and "complete" on any other. ready is whether long
// charts may read the hourly summaries alone; without it they read the
// summaries together with the finer rows.
func (s *Store) seriesHourStatus() map[string]any {
	if s == nil || s.history == nil {
		return map[string]any{"state": "unavailable"}
	}
	ready, err := s.seriesHoursKnown()
	if err != nil && !s.oldHistoryLeft {
		// A card that fails a read says nothing of the old import: no
		// advice to go back a release for it.
		return map[string]any{"state": "unknown", "ready": false}
	}
	if s.oldHistoryLeft || !ready {
		return map[string]any{"state": "not_imported", "ready": ready}
	}
	return map[string]any{"state": "complete", "ready": true}
}

type seriesHourAcc struct {
	n             int64
	sum, min, max float64
	last          int64
}

func addSeriesHourSample(acc map[seriesHourKey]*seriesHourAcc, driverID, metricID, tsMs int64, value float64) {
	k := seriesHourKey{driverID, metricID, seriesHourOf(tsMs)}
	a := acc[k]
	if a == nil {
		acc[k] = &seriesHourAcc{n: 1, sum: value, min: value, max: value, last: tsMs}
		return
	}
	a.n++
	a.sum += value
	if value < a.min {
		a.min = value
	}
	if value > a.max {
		a.max = value
	}
	if tsMs > a.last {
		a.last = tsMs
	}
}

func (s *Store) upsertSeriesHoursTx(ctx context.Context, tx *sql.Tx, acc map[seriesHourKey]*seriesHourAcc) error {
	if len(acc) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO ts_series_hour (driver_id, metric_id, hour_ms, sum_value, min_value, max_value, n, last_ts_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (driver_id, metric_id, hour_ms) DO UPDATE SET
			sum_value = ts_series_hour.sum_value + excluded.sum_value,
			min_value = MIN(ts_series_hour.min_value, excluded.min_value),
			max_value = MAX(ts_series_hour.max_value, excluded.max_value),
			n = ts_series_hour.n + excluded.n,
			last_ts_ms = MAX(ts_series_hour.last_ts_ms, excluded.last_ts_ms)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for k, a := range acc {
		if _, err := stmt.ExecContext(ctx, k.driverID, k.metricID, k.hourMs, a.sum, a.min, a.max, a.n, a.last); err != nil {
			return err
		}
	}
	return nil
}

type seriesBucketAcc struct {
	first, resolution int64
	lastValue         *float64
	n                 int64
	sum               float64
	min, max          float64
	last              int64
}

func (a *seriesBucketAcc) add(n int64, sum, min, max float64, last int64) {
	if n <= 0 {
		return
	}
	if a.n == 0 {
		a.min, a.max = min, max
	} else {
		if min < a.min {
			a.min = min
		}
		if max > a.max {
			a.max = max
		}
	}
	a.n += n
	a.sum += sum
	if a.n == n || last > a.last {
		a.last = last
	}
}

func (s *Store) loadSeriesBucketsFromHours(ctx context.Context, dID, mID, sinceMs, untilMs int64, maxPoints int) ([]SeriesPoint, error) {
	bucketMs := BucketWidthMs(sinceMs, untilMs, maxPoints)
	acc := make(map[int64]*seriesBucketAcc)
	add := func(key int64, n int64, sum, min, max float64, last int64) {
		if n <= 0 {
			return
		}
		b := acc[key]
		if b == nil {
			b = &seriesBucketAcc{}
			acc[key] = b
		}
		b.add(n, sum, min, max, last)
	}

	firstFull := seriesHourOf(sinceMs)
	if firstFull < sinceMs {
		firstFull += seriesHourMs
	}
	lastFull := seriesHourOf(untilMs)
	if lastFull+seriesHourMs-1 > untilMs {
		lastFull -= seriesHourMs
	}

	if firstFull <= lastFull {
		newest, hours := s.windowHours(dID, mID)
		// One view of the rows and of which days they cover.
		view, err := s.history.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer view.Rollback()
		rows, err := view.QueryContext(ctx, `
			SELECT hour_ms, sum_value, min_value, max_value, n, last_ts_ms
			FROM ts_series_hour
			WHERE driver_id=? AND metric_id=? AND hour_ms>=? AND hour_ms<=?`,
			dID, mID, firstFull, lastFull)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var hourMs, n, last int64
			var sum, min, max float64
			if err := rows.Scan(&hourMs, &sum, &min, &max, &n, &last); err != nil {
				rows.Close()
				return nil, err
			}
			add((hourMs-sinceMs)/bucketMs, n, sum, min, max, last)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		// Days that have no hourly rows yet still have their detail.
		addBuckets := func(rows []BucketSummary) {
			for _, b := range rows {
				add((b.LastMS-sinceMs)/bucketMs, b.N, b.Sum, b.Min, b.Max, b.LastMS)
			}
		}
		if err := walkStoredBlocks(ctx, view, dID, mID, firstFull, lastFull, true, func(start int64, rows []BucketSummary) error {
			if !hours[start] {
				addBuckets(rows)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		for hour := range hours {
			if hour < firstFull || hour > lastFull {
				continue
			}
			var rolled bool
			if err := view.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ts_block_days WHERE day_ms=? AND driver_id=?)`, bucketStart(hour, dayMS), dID).Scan(&rolled); err != nil {
				return nil, err
			}
			if !rolled {
				addBuckets(bucketsIn(newest, hour, hour+seriesHourMs))
			}
		}
		if err := view.Rollback(); err != nil {
			return nil, err
		}
	}

	loadPartial := func(from, to int64) error {
		if to < from {
			return nil
		}
		s.ts.mu.RLock()
		var driver, metric string
		for name, id := range s.ts.drivers {
			if id == dID {
				driver = name
				break
			}
		}
		for name, info := range s.ts.metrics {
			if info.id == mID {
				metric = name
				break
			}
		}
		s.ts.mu.RUnlock()
		return s.walkMergedSeriesStats(ctx, driver, metric, from, to, func(b BucketSummary) error {
			if !math.IsNaN(b.Sum) {
				add((b.LastMS-sinceMs)/bucketMs, b.N, b.Sum, b.Min, b.Max, b.LastMS)
			}
			return nil
		})
	}
	if firstFull > lastFull {
		if err := loadPartial(sinceMs, untilMs); err != nil {
			return nil, err
		}
	} else {
		if err := loadPartial(sinceMs, firstFull-1); err != nil {
			return nil, err
		}
		if err := loadPartial(lastFull+seriesHourMs, untilMs); err != nil {
			return nil, err
		}
	}

	keys := make([]int64, 0, len(acc))
	for k := range acc {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]SeriesPoint, 0, len(keys))
	for _, k := range keys {
		b := acc[k]
		if b.n == 0 {
			continue
		}
		out = append(out, SeriesPoint{
			TsMs:         b.last,
			ResolutionMS: seriesHourMs,
			V:            b.sum / float64(b.n),
			Min:          b.min,
			Max:          b.max,
			N:            b.n,
		})
	}
	return out, nil
}

func bucketSeriesPoint(b BucketSummary) SeriesPoint {
	p := SeriesPoint{TsMs: b.LastMS, V: b.Sum / float64(b.N), Min: b.Min, Max: b.Max, N: b.N}
	if b.ResolutionMS > 1 {
		p.ResolutionMS = b.ResolutionMS
		p.FirstMS = b.FirstMS
		v := b.Last
		p.Last = &v
	}
	return p
}
func (a *seriesBucketAcc) addBucket(b BucketSummary) {
	if a.n == 0 || b.FirstMS < a.first {
		a.first = b.FirstMS
	}
	if a.n == 0 || b.LastMS >= a.last {
		v := b.Last
		a.lastValue = &v
	}
	a.resolution = max(a.resolution, b.ResolutionMS)
	a.add(b.N, b.Sum, b.Min, b.Max, b.LastMS)
}
func (a *seriesBucketAcc) point() SeriesPoint {
	p := SeriesPoint{TsMs: a.last, V: a.sum / float64(a.n), Min: a.min, Max: a.max, N: a.n}
	if a.resolution > 1 {
		p.FirstMS = a.first
		p.ResolutionMS = a.resolution
		p.Last = a.lastValue
	}
	return p
}
