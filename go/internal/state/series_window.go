package state

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"
)

const (
	seriesBlocksSchema = `CREATE TABLE IF NOT EXISTS ts_blocks(start_ms INTEGER NOT NULL,driver_id INTEGER NOT NULL,data BLOB NOT NULL,PRIMARY KEY(start_ms,driver_id))`
	// A day of a driver's blocks is summed into ts_series_hour once, and its
	// row here says so.
	seriesBlockDaysSchema = `CREATE TABLE IF NOT EXISTS ts_block_days(day_ms INTEGER NOT NULL,driver_id INTEGER NOT NULL,PRIMARY KEY(day_ms,driver_id)) WITHOUT ROWID`

	dayMS = int64(24 * time.Hour / time.Millisecond)
)

// seriesBlockKey is one driver's one hour.
type seriesBlockKey struct{ start, driver int64 }

// seriesMetrics holds each metric's ten-second buckets in time order.
type seriesMetrics map[int64][]BucketSummary

// seriesWindow is the chart detail not yet in history.db. Whole hours come in
// from disk when a sample belongs to them, so a block is always written whole.
type seriesWindow struct {
	blocks map[seriesBlockKey]*windowBlock
	// unsaved holds the same samples as blocks, but only those the journal
	// lacks. The journal adds them up again.
	unsaved map[seriesBlockKey]seriesMetrics
	latest  map[[2]int64]seriesLatest
}

type windowBlock struct {
	metrics seriesMetrics
	changed bool
}

// seriesLatest is the newest sample of one series, and which milliseconds of
// its bucket have been counted: the first reading of a time stands.
type seriesLatest struct {
	ts     int64
	value  float64
	bucket int64
	seen   []byte
}

func newSeriesWindow() seriesWindow {
	return seriesWindow{blocks: map[seriesBlockKey]*windowBlock{}, unsaved: map[seriesBlockKey]seriesMetrics{}, latest: map[[2]int64]seriesLatest{}}
}

// loadLatest takes over the newest reading of each series, so that one sent
// again after a restart does not count twice.
func (w *seriesWindow) loadLatest(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT driver_id,metric_id,ts_ms,value FROM ts_latest`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var series [2]int64
		var last seriesLatest
		if err := rows.Scan(&series[0], &series[1], &last.ts, &last.value); err != nil {
			return err
		}
		last.bucket = bucketStart(last.ts, HistoryResolutionMS)
		last.seen, _ = addBucketTimestamp(nil, last.ts-last.bucket)
		w.latest[series] = last
	}
	return rows.Err()
}

func addSeriesBucket(rows []BucketSummary, b BucketSummary) []BucketSummary {
	i := len(rows)
	for i > 0 && rows[i-1].StartMS > b.StartMS {
		i--
	}
	if i > 0 && rows[i-1].StartMS == b.StartMS {
		rows[i-1].merge(b)
		return rows
	}
	return slices.Insert(rows, i, b)
}

// block is the whole hour for key, read from disk the first time.
func (w *seriesWindow) block(ctx context.Context, tx *sql.Tx, key seriesBlockKey) (*windowBlock, error) {
	if b := w.blocks[key]; b != nil {
		return b, nil
	}
	b := &windowBlock{metrics: seriesMetrics{}}
	var data []byte
	err := tx.QueryRowContext(ctx, `SELECT data FROM ts_blocks WHERE start_ms=? AND driver_id=?`, key.start, key.driver).Scan(&data)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		if err := walkSeriesBlock(key.start, data, 0, func(metric int64, rows []BucketSummary) error {
			b.metrics[metric] = rows
			return nil
		}); err != nil {
			slog.Error("one hour of device history is damaged; its new samples replace it", "hour_ms", key.start, "driver_id", key.driver, "err", err)
			clear(b.metrics)
		}
	}
	w.blocks[key] = b
	return b, nil
}

// addSample takes one reading. Without a transaction it goes only to unsaved,
// and the hour it belongs to is filled from there later.
func (w *seriesWindow) addSample(ctx context.Context, tx *sql.Tx, r resolvedSample) error {
	series := [2]int64{r.dID, r.mID}
	start := bucketStart(r.ts, HistoryResolutionMS)
	last, known := w.latest[series]
	if !known || start > last.bucket {
		last.bucket, last.seen = start, last.seen[:0]
	}
	if start == last.bucket {
		var added bool
		if last.seen, added = addBucketTimestamp(last.seen, r.ts-start); !added {
			return nil
		}
	}
	if !known || r.ts >= last.ts {
		last.ts, last.value = r.ts, r.v
	}
	w.latest[series] = last
	b := BucketSummary{StartMS: start, ResolutionMS: HistoryResolutionMS, FirstMS: r.ts, LastMS: r.ts, N: 1, Sum: r.v, Min: r.v, Max: r.v, Last: r.v}
	key := seriesBlockKey{seriesHourOf(start), r.dID}
	if w.unsaved[key] == nil {
		w.unsaved[key] = seriesMetrics{}
	}
	w.unsaved[key][r.mID] = addSeriesBucket(w.unsaved[key][r.mID], b)
	if tx == nil {
		return nil
	}
	return w.add(ctx, tx, key, r.mID, b)
}

func (w *seriesWindow) add(ctx context.Context, tx *sql.Tx, key seriesBlockKey, metric int64, b BucketSummary) error {
	block, err := w.block(ctx, tx, key)
	if err != nil {
		return err
	}
	block.metrics[metric] = addSeriesBucket(block.metrics[metric], b)
	block.changed = true
	return nil
}

// addAll adds buckets that a journal record or a lost transaction gives back.
func (w *seriesWindow) addAll(ctx context.Context, tx *sql.Tx, samples map[seriesBlockKey]seriesMetrics) error {
	for key, metrics := range samples {
		for metric, rows := range metrics {
			series := [2]int64{key.driver, metric}
			for _, b := range rows {
				if err := w.add(ctx, tx, key, metric, b); err != nil {
					return err
				}
				if last, known := w.latest[series]; !known || b.LastMS > last.ts {
					w.latest[series] = seriesLatest{ts: b.LastMS, value: b.Last, bucket: b.StartMS}
				}
			}
		}
	}
	return nil
}

// store writes every changed hour. A sample that came a day late also
// corrects the hourly rows its day already has.
func (w *seriesWindow) store(ctx context.Context, tx *sql.Tx) error {
	late := map[seriesBlockKey]bool{}
	for key, block := range w.blocks {
		if !block.changed {
			continue
		}
		data, err := encodeSeriesBlock(key.start, block.metrics)
		if err != nil {
			// One bad hour must not keep all the others out of history.db.
			slog.Error("one hour of device history cannot be stored", "hour_ms", key.start, "driver_id", key.driver, "err", err)
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ts_blocks(start_ms,driver_id,data) VALUES(?,?,?) ON CONFLICT(start_ms,driver_id) DO UPDATE SET data=excluded.data`, key.start, key.driver, data); err != nil {
			return fmt.Errorf("store device history: %w", err)
		}
		day := bucketStart(key.start, dayMS)
		var rolled bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ts_block_days WHERE day_ms=? AND driver_id=?)`, day, key.driver).Scan(&rolled); err != nil {
			return err
		}
		if rolled {
			late[seriesBlockKey{day, key.driver}] = true
		}
	}
	for key := range late {
		if err := rollSeriesDay(ctx, tx, key.start, key.driver); err != nil {
			return err
		}
	}
	for series, last := range w.latest {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ts_latest(driver_id,metric_id,ts_ms,value) VALUES(?,?,?,?)
 ON CONFLICT(driver_id,metric_id) DO UPDATE SET ts_ms=excluded.ts_ms,value=excluded.value WHERE excluded.ts_ms>ts_latest.ts_ms`, series[0], series[1], last.ts, last.value); err != nil {
			return err
		}
	}
	return nil
}

// stored forgets what is on disk now, but for the hour still being filled.
func (w *seriesWindow) stored(hour int64) {
	for key, block := range w.blocks {
		block.changed = false
		if key.start != hour {
			delete(w.blocks, key)
		}
	}
	clear(w.unsaved)
}

// series copies what the window holds of one metric, and names the hours it
// stands for: an hour here is newer than the same hour on disk.
func (w *seriesWindow) series(driver, metric int64) (rows []BucketSummary, hours map[int64]bool) {
	hours = map[int64]bool{}
	for key, block := range w.blocks {
		if key.driver == driver {
			hours[key.start] = true
			rows = append(rows, block.metrics[metric]...)
		}
	}
	slices.SortFunc(rows, func(a, b BucketSummary) int { return cmp.Compare(a.StartMS, b.StartMS) })
	return rows, hours
}

// seriesIDs are the ids of a series, or zeros if it has no name yet.
func (s *Store) seriesIDs(driver, metric string) (driverID, metricID int64, err error) {
	if err := s.hydrateIntern(); err != nil {
		return 0, 0, err
	}
	s.ts.mu.RLock()
	defer s.ts.mu.RUnlock()
	return s.ts.drivers[driver], s.ts.metrics[metric].id, nil
}

func (s *Store) windowSeries(driver, metric string) (rows []BucketSummary, hours map[int64]bool, driverID, metricID int64, err error) {
	driverID, metricID, err = s.seriesIDs(driver, metric)
	if err != nil || driverID == 0 || metricID == 0 {
		return nil, nil, 0, 0, err
	}
	rows, hours = s.windowHours(driverID, metricID)
	return rows, hours, driverID, metricID, nil
}

func (s *Store) windowHours(driverID, metricID int64) ([]BucketSummary, map[int64]bool) {
	l := s.live.Load()
	if l == nil {
		return nil, nil
	}
	s.historyWriteMu.Lock()
	defer s.historyWriteMu.Unlock()
	return l.window.series(driverID, metricID)
}

func (s *Store) windowLatest(driver, metric string) (seriesLatest, bool) {
	l := s.live.Load()
	if l == nil {
		return seriesLatest{}, false
	}
	driverID, metricID, err := s.seriesIDs(driver, metric)
	if err != nil {
		return seriesLatest{}, false
	}
	s.historyWriteMu.Lock()
	defer s.historyWriteMu.Unlock()
	last, ok := l.window.latest[[2]int64{driverID, metricID}]
	return last, ok
}

// walkStoredBlocks visits one series' hours from disk, in time order. With
// unrolled, only the hours of days that ts_series_hour does not cover.
func walkStoredBlocks(ctx context.Context, db historyQueryer, driver, metric, from, to int64, unrolled bool, visit func(start int64, rows []BucketSummary) error) error {
	query := `SELECT start_ms,data FROM ts_blocks b WHERE start_ms>=? AND start_ms<=? AND driver_id=?`
	if unrolled {
		query += ` AND NOT EXISTS(SELECT 1 FROM ts_block_days r WHERE r.day_ms=b.start_ms/86400000*86400000 AND r.driver_id=b.driver_id)`
	}
	rows, err := db.QueryContext(ctx, query+` ORDER BY start_ms`, from, to, driver)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var start int64
		var data sql.RawBytes
		if err := rows.Scan(&start, &data); err != nil {
			return err
		}
		err := walkSeriesBlock(start, data, metric, func(_ int64, buckets []BucketSummary) error { return visit(start, buckets) })
		if errors.Is(err, errSeriesBlock) {
			slog.Error("one hour of device history is damaged and left out", "hour_ms", start, "driver_id", driver, "err", err)
		} else if err != nil {
			return err
		}
	}
	return rows.Err()
}

func bucketsIn(rows []BucketSummary, from, to int64) []BucketSummary {
	lo, _ := slices.BinarySearchFunc(rows, from, func(b BucketSummary, t int64) int { return cmp.Compare(b.StartMS, t) })
	hi, _ := slices.BinarySearchFunc(rows, to, func(b BucketSummary, t int64) int { return cmp.Compare(b.StartMS, t) })
	return rows[lo:hi]
}

func minuteBuckets(rows []BucketSummary) []BucketSummary {
	var out []BucketSummary
	for _, b := range rows {
		b.StartMS, b.ResolutionMS = bucketStart(b.StartMS, ArchiveResolutionMS), ArchiveResolutionMS
		out = addSeriesBucket(out, b)
	}
	return out
}

type seriesHour struct{ metric, hour int64 }

// readSeriesDay sums one driver's blocks of one day by the hour, and says from
// when until when there are any.
func readSeriesDay(ctx context.Context, tx *sql.Tx, day, driver int64) (hours map[seriesHour]BucketSummary, from, to int64, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT start_ms,data FROM ts_blocks WHERE start_ms>=? AND start_ms<? AND driver_id=?`, day, day+dayMS, driver)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	hours, from, to = map[seriesHour]BucketSummary{}, day+dayMS, day
	for rows.Next() {
		var start int64
		var data []byte
		if err := rows.Scan(&start, &data); err != nil {
			return nil, 0, 0, err
		}
		from, to = min(from, start), max(to, start+seriesBlockMS)
		if err := walkSeriesBlock(start, data, 0, func(metric int64, buckets []BucketSummary) error {
			for _, b := range buckets {
				addSeriesHour(hours, metric, b)
			}
			return nil
		}); err != nil {
			slog.Error("one hour of device history is damaged and left out of long charts", "hour_ms", start, "driver_id", driver, "err", err)
		}
	}
	return hours, from, to, rows.Err()
}

func addSeriesHour(hours map[seriesHour]BucketSummary, metric int64, b BucketSummary) {
	key := seriesHour{metric, seriesHourOf(b.StartMS)}
	sum := hours[key]
	sum.merge(b)
	hours[key] = sum
}

// rollSeriesDay writes one driver's hourly rows for one day. An hour may lie
// partly in ts_buckets, from a release that does not know blocks, so both are
// read and the row is replaced: doing a day again changes nothing.
func rollSeriesDay(ctx context.Context, tx *sql.Tx, day, driver int64) error {
	hours, from, to, err := readSeriesDay(ctx, tx, day, driver)
	if err != nil {
		return err
	}
	metrics := map[int64]bool{}
	for key := range hours {
		metrics[key.metric] = true
	}
	// Minutes hold what the ten-second rows hold, and once they are old the
	// hour rows hold it instead.
	for _, metric := range slices.Sorted(maps.Keys(metrics)) {
		if err := readOldBuckets(ctx, tx, driver, metric, from, to, `resolution_ms IN (60000,3600000)`, func(b BucketSummary) { addSeriesHour(hours, metric, b) }); err != nil {
			return err
		}
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO ts_series_hour(driver_id,metric_id,hour_ms,sum_value,min_value,max_value,n,last_ts_ms) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for key, b := range hours {
		if _, err := stmt.ExecContext(ctx, driver, key.metric, key.hour, b.Sum, b.Min, b.Max, b.N, b.LastMS); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ts_block_days(day_ms,driver_id) VALUES(?,?) ON CONFLICT DO NOTHING`, day, driver)
	return err
}

// foldSeriesDay replaces one driver's blocks of one day by the hour rows that
// ts_buckets keeps for five years, with each hour's first time and last value.
func foldSeriesDay(ctx context.Context, tx *sql.Tx, day, driver int64) error {
	hours, _, _, err := readSeriesDay(ctx, tx, day, driver)
	if err != nil {
		return err
	}
	for key, b := range hours {
		if err := addOldHour(ctx, tx, driver, key.metric, key.hour, b); err != nil {
			return err
		}
	}
	for _, query := range []string{
		`DELETE FROM ts_blocks WHERE start_ms>=?1 AND start_ms<?2 AND driver_id=?3`,
		`DELETE FROM ts_block_days WHERE day_ms>=?1 AND day_ms<?2 AND driver_id=?3`,
	} {
		if _, err := tx.ExecContext(ctx, query, day, day+dayMS, driver); err != nil {
			return err
		}
	}
	return nil
}

// maintainSeriesBlocks sums finished days into hourly rows, one driver at a
// time, and then folds the days past their keep. Blocks lie in time order, so
// that frees whole pages. A sum deletes nothing, so it goes by the clock and
// does not wait for recorded time after a gap.
func (s *Store) maintainSeriesBlocks(ctx context.Context, clock, now time.Time) error {
	for _, stage := range []struct {
		until int64
		where string
		do    func(ctx context.Context, tx *sql.Tx, day, driver int64) error
	}{
		{bucketStart(clock.UnixMilli(), dayMS), `NOT EXISTS(SELECT 1 FROM ts_block_days r WHERE r.day_ms=b.start_ms/86400000*86400000 AND r.driver_id=b.driver_id)`, rollSeriesDay},
		{bucketStart(now.Add(-plainDetailKeep).UnixMilli(), dayMS), `1`, foldSeriesDay},
	} {
		days, err := s.blockDays(ctx, stage.until, stage.where)
		if err != nil {
			return err
		}
		for _, d := range days {
			var began time.Time
			if err := s.writeArchiveBatch(ctx, func(ctx context.Context, tx *sql.Tx) error {
				began = time.Now()
				return stage.do(ctx, tx, d.start, d.driver)
			}); err != nil {
				return fmt.Errorf("sum device history by the hour: %w", err)
			}
			if err := restAsLong(ctx, time.Since(began)); err != nil {
				return err
			}
		}
	}
	return nil
}

// blockDays lists the days before until that have blocks, per driver. It reads
// what is committed: a day that comes or goes meanwhile waits for the next run,
// or is done twice with the same result.
func (s *Store) blockDays(ctx context.Context, until int64, where string) ([]seriesBlockKey, error) {
	rows, err := s.history.QueryContext(ctx, `SELECT DISTINCT start_ms/86400000*86400000,driver_id FROM ts_blocks b WHERE start_ms<? AND `+where+` ORDER BY 1,2`, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []seriesBlockKey
	for rows.Next() {
		var d seriesBlockKey
		if err := rows.Scan(&d.start, &d.driver); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
