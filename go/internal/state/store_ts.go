package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// ---- Long-format time-series ("recent" tier) ----
//
// Drivers and metric names are interned to integer IDs, kept in process
// memory so writes don't need a roundtrip per sample. The intern caches
// hydrate from disk on first use.

// Sample is one (driver, metric, ts, value) tuple — the canonical TS row.
// Unit is optional display metadata persisted on the metric (not per row).
type Sample struct {
	Driver string
	Metric string
	TsMs   int64
	Value  float64
	Unit   string
}

// metricEntry is the cached intern row for one metric.
type metricEntry struct {
	id   int64
	unit string
}

// internCache holds the in-memory id↔name maps for one Store.
//
// Two locks, taken in this order — allocMu first, mu second, never the
// reverse:
//
//   - mu guards the maps. It is a memory-only lock and must never be held
//     across disk I/O. Allocation used to hold it exclusively across the
//     INSERT, so on a slow SD card the first sample of a new metric — sent
//     from inside the five-second control tick — parked every API reader
//     (MetricsCatalog, MetricNames, DriverNames, LoadSeries, LatestSample)
//     until SQLite committed. That is the 2026-07-16 prune hazard, expressed
//     as a lock instead of a channel.
//   - allocMu serializes the disk half: one allocator at a time runs its
//     statement and then publishes the id. Readers never take it, so a stuck
//     write cannot reach them. It also keeps the row and the cached entry in
//     step when two callers relabel a metric's unit at once, and lets
//     hydrate swap in freshly scanned maps without dropping an id allocated
//     meanwhile.
type internCache struct {
	allocMu sync.Mutex

	mu      sync.RWMutex
	drivers map[string]int64
	metrics map[string]metricEntry
	loaded  bool
}

func newInternCache() *internCache {
	return &internCache{
		drivers: make(map[string]int64),
		metrics: make(map[string]metricEntry),
	}
}

// hydrate loads the existing id mappings from disk. Idempotent.
//
// The two table scans run with no map lock held; readers see the old (empty)
// maps until the finished result is swapped in. allocMu keeps an allocation
// from publishing an id between the scan and the swap, which would otherwise
// be thrown away.
func (s *Store) hydrateIntern() error {
	ts := s.ts
	if ts.isLoaded() {
		return nil
	}
	ts.allocMu.Lock()
	defer ts.allocMu.Unlock()
	if ts.isLoaded() {
		return nil
	}

	drivers := make(map[string]int64)
	rows, err := s.history.Query(`SELECT id, name FROM ts_drivers`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		drivers[name] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	metrics := make(map[string]metricEntry)
	rows, err = s.history.Query(`SELECT id, name, COALESCE(unit, '') FROM ts_metrics`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var name, unit string
		if err := rows.Scan(&id, &name, &unit); err != nil {
			rows.Close()
			return err
		}
		metrics[name] = metricEntry{id: id, unit: unit}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	ts.mu.Lock()
	ts.drivers, ts.metrics, ts.loaded = drivers, metrics, true
	ts.mu.Unlock()
	return nil
}

func (c *internCache) isLoaded() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.loaded
}

// driverID returns the id for a driver name, allocating one on first use.
// Safe for concurrent calls: the cached name answers under a read lock, and
// allocation writes to disk with no map lock held (see internCache).
func (s *Store) driverID(name string) (int64, error) {
	ts := s.ts
	ts.mu.RLock()
	id, ok := ts.drivers[name]
	ts.mu.RUnlock()
	if ok {
		return id, nil
	}

	ts.allocMu.Lock()
	defer ts.allocMu.Unlock()
	ts.mu.RLock()
	id, ok = ts.drivers[name]
	ts.mu.RUnlock()
	if ok {
		return id, nil
	}

	for _, used := range ts.drivers {
		id = max(id, used)
	}
	id, _, err := s.nameHistory(internedName{Driver: true, ID: id + 1, Name: name})
	if err != nil {
		return 0, err
	}

	ts.mu.Lock()
	ts.drivers[name] = id
	ts.mu.Unlock()
	return id, nil
}

// metricID returns the id for a metric name, allocating one on first use.
// A non-empty unit is persisted the first time it is seen (the unit column
// used to stay NULL forever — units only lived in the in-memory telemetry
// cache, so the catalog lost its labels on every restart), and a later
// non-empty unit relabels the metric.
//
// Same locking contract as driverID: no disk write under the map lock.
func (s *Store) metricID(name, unit string) (int64, error) {
	ts := s.ts
	ts.mu.RLock()
	m, ok := ts.metrics[name]
	ts.mu.RUnlock()
	if ok && (unit == "" || m.unit == unit) {
		return m.id, nil
	}

	ts.allocMu.Lock()
	defer ts.allocMu.Unlock()
	ts.mu.RLock()
	m, ok = ts.metrics[name]
	ts.mu.RUnlock()
	if ok && (unit == "" || m.unit == unit) {
		return m.id, nil
	}

	id := m.id
	if !ok {
		for _, used := range ts.metrics {
			id = max(id, used.id)
		}
		id++
	}
	id, stored, err := s.nameHistory(internedName{ID: id, Name: name, Unit: unit})
	if err != nil {
		return 0, err
	}

	ts.mu.Lock()
	ts.metrics[name] = metricEntry{id: id, unit: stored}
	ts.mu.Unlock()
	return id, nil
}

// nameHistory stores a new name or unit, and returns the row that then stands.
// While Core collects, the journal keeps the name until history.db does, so a
// disk that fails does not stop a new device.
func (s *Store) nameHistory(n internedName) (id int64, unit string, err error) {
	s.historyWriteMu.Lock()
	defer s.historyWriteMu.Unlock()
	l := s.live.Load()
	if l != nil {
		l.unsaved.Names = append(l.unsaved.Names, n)
	}
	id, unit = n.ID, n.Unit
	err = s.changeHistory(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if err := storeName(ctx, tx, n); err != nil {
			return err
		}
		// A row left by an earlier process keeps its id.
		if n.Driver {
			return tx.QueryRowContext(ctx, `SELECT id FROM ts_drivers WHERE name=?`, n.Name).Scan(&id)
		}
		return tx.QueryRowContext(ctx, `SELECT id,COALESCE(unit,'') FROM ts_metrics WHERE name=?`, n.Name).Scan(&id, &unit)
	})
	if l != nil && err != nil {
		slog.Warn("history.db does not take a new name; the journal keeps it", "name", n.Name, "err", err)
		return n.ID, n.Unit, nil
	}
	return id, unit, err
}

// storeName adds a name, or relabels a metric once its driver supplies a unit.
// An empty unit never erases a label already stored.
func storeName(ctx context.Context, tx *sql.Tx, n internedName) error {
	query, args := `INSERT INTO ts_metrics(id,name,unit) VALUES(?,?,NULLIF(?,'')) ON CONFLICT(name) DO UPDATE SET unit=COALESCE(excluded.unit,ts_metrics.unit)`, []any{n.ID, n.Name, n.Unit}
	if n.Driver {
		query, args = `INSERT INTO ts_drivers(id,name) VALUES(?,?) ON CONFLICT(name) DO NOTHING`, []any{n.ID, n.Name}
	}
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

// RecordSamples batches a slice of samples into ts_samples. Best-effort:
// rows that conflict with the (driver, metric, ts) primary key are
// skipped (INSERT OR IGNORE) so re-emitting the same tick is harmless.
//
// Deadlock note: ID interning uses s.history.Exec which would block forever if
// called inside the transaction (single-connection pool). Pre-resolve all
// driver/metric IDs first, then run the tx using only stmt.Exec.
func (s *Store) RecordSamples(samples []Sample) error {
	if err := validateHistorySamples(samples); err != nil {
		return err
	}
	if len(samples) == 0 {
		return nil
	}
	if err := s.hydrateIntern(); err != nil {
		return err
	}

	rs, err := s.resolveSamples(samples)
	if err != nil {
		return err
	}

	return s.storeHistory(func(ctx context.Context, tx *sql.Tx) error { return s.insertSamplesAndHours(ctx, tx, rs) })
}

type resolvedSample struct {
	dID, mID int64
	ts       int64
	v        float64
}

// resolveSamples leaves out the samples whose new name could not be stored, and
// its error is the first such failure.
func (s *Store) resolveSamples(samples []Sample) (rs []resolvedSample, failed error) {
	rs = make([]resolvedSample, 0, len(samples))
	for _, sm := range samples {
		dID, err := s.driverID(sm.Driver)
		if err != nil {
			err = fmt.Errorf("driver intern %s: %w", sm.Driver, err)
		}
		var mID int64
		if err == nil {
			if mID, err = s.metricID(sm.Metric, sm.Unit); err != nil {
				err = fmt.Errorf("metric intern %s: %w", sm.Metric, err)
			}
		}
		if err != nil {
			if failed == nil {
				failed = err
			}
			continue
		}
		rs = append(rs, resolvedSample{dID: dID, mID: mID, ts: sm.TsMs, v: canonicalHistoryFloat(sm.Value)})
	}
	return rs, failed
}

func (s *Store) insertSamplesAndHours(ctx context.Context, tx *sql.Tx, rs []resolvedSample) error {
	if err := rejectCompactedSamples(ctx, tx, rs); err != nil {
		return err
	}
	if len(rs) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO ts_samples (driver_id, metric_id, ts_ms, value) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	if err := s.seedSeriesHours(ctx, tx, rs); err != nil {
		return err
	}

	hours := make(map[seriesHourKey]*seriesHourAcc, 8)
	for _, r := range rs {
		res, err := stmt.ExecContext(ctx, r.dID, r.mID, r.ts, r.v)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		addSeriesHourSample(hours, r.dID, r.mID, r.ts, r.v)
	}
	return s.upsertSeriesHoursTx(ctx, tx, hours)
}

func (s *Store) seedSeriesHours(ctx context.Context, tx *sql.Tx, rs []resolvedSample) error {
	// A history from before the hourly summaries can hold raw rows in an hour
	// that has none. Seed the hour from them before adding the new samples.
	seeded := make(map[seriesHourKey]bool)
	for _, r := range rs {
		k := seriesHourKey{r.dID, r.mID, seriesHourOf(r.ts)}
		if seeded[k] {
			continue
		}
		seeded[k] = true
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ts_series_hour WHERE driver_id=? AND metric_id=? AND hour_ms=?)`, k.driverID, k.metricID, k.hourMs).Scan(&present); err != nil {
			return err
		}
		if present != 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ts_series_hour SELECT driver_id,metric_id,?,SUM(value),MIN(value),MAX(value),COUNT(*),MAX(ts_ms) FROM ts_samples WHERE driver_id=? AND metric_id=? AND ts_ms>=? AND ts_ms<? GROUP BY driver_id,metric_id ON CONFLICT DO NOTHING`, k.hourMs, k.driverID, k.metricID, k.hourMs, k.hourMs+seriesHourMs); err != nil {
			return err
		}
	}
	return nil
}

// RecordTick persists one control-loop tick — the history snapshot plus the
// flushed metric samples — in a single transaction. The loop used to commit
// these separately, doubling the WAL commit rate (~90k commits/day at a 2 s
// tick) for no isolation benefit. Same deadlock note as RecordSamples:
// intern IDs are pre-resolved before the tx opens.
func (s *Store) RecordTick(p HistoryPoint, samples []Sample) error {
	return s.RecordTickWithEnergy(p, samples, nil)
}

// RecordTickWithEnergy persists legacy history, long-format samples, and the
// versioned energy ledger in one transaction.
func (s *Store) RecordTickWithEnergy(p HistoryPoint, samples []Sample, observations []EnergyObservation) error {
	return s.RecordTickWithOptionalHistory(&p, samples, observations)
}

// RecordTickWithOptionalHistory persists long-format samples and energy
// observations, and writes legacy history only when p is non-nil. All selected
// writes share one transaction.
func (s *Store) RecordTickWithOptionalHistory(p *HistoryPoint, samples []Sample, observations []EnergyObservation) error {
	if l := s.live.Load(); l != nil {
		return l.record(p, samples, observations)
	}
	if p != nil && p.Missing != 0 {
		return errors.New("partial history requires aggregate storage")
	}
	if err := validateHistorySamples(samples); err != nil {
		return err
	}
	if err := s.hydrateIntern(); err != nil {
		return err
	}
	rs, err := s.resolveSamples(samples)
	if err != nil {
		return err
	}
	return s.storeHistory(func(ctx context.Context, tx *sql.Tx) error {
		if p != nil {
			if err := appendHistoryRows(ctx, tx, []HistoryPoint{*p}); err != nil {
				return err
			}
		}
		if err := s.insertSamplesAndHours(ctx, tx, rs); err != nil {
			return err
		}
		return recordEnergyObservationsTx(tx, observations)
	})
}

// beginHistoryWrite begins a transaction on a connection of its own, for a
// caller that holds historyWriteMu and calls end before it unlocks. A
// cancelled Tx may report ErrTxDone before its automatic rollback releases
// SQLite's writer. Closing the connection waits for that rollback, so the
// next writer cannot read a snapshot and then fail its upgrade with BUSY.
func (s *Store) beginHistoryWrite(ctx context.Context) (tx *sql.Tx, end func(), err error) {
	conn, err := s.history.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx, err = conn.BeginTx(ctx, nil)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return tx, func() {
		_ = tx.Rollback()
		_ = conn.Close()
	}, nil
}

// LoadSeries returns one metric's history for one driver in [sinceMs, untilMs].
// Result is sorted ascending by ts_ms. maxPoints=0 means every raw sample;
// otherwise samples are bucket-averaged in SQL down to at most maxPoints rows
// (Value = bucket AVG, TsMs = latest sample in the bucket, so the newest
// reading always survives downsampling).
func (s *Store) LoadSeries(driver, metric string, sinceMs, untilMs int64, maxPoints int) ([]Sample, error) {
	return s.LoadSeriesContext(context.Background(), driver, metric, sinceMs, untilMs, maxPoints)
}

func (s *Store) LoadSeriesContext(ctx context.Context, driver, metric string, sinceMs, untilMs int64, maxPoints int) ([]Sample, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxPoints > 0 {
		pts, err := s.LoadSeriesBucketsContext(ctx, driver, metric, sinceMs, untilMs, maxPoints)
		if err != nil {
			return nil, err
		}
		out := make([]Sample, len(pts))
		for i, p := range pts {
			out[i] = Sample{Driver: driver, Metric: metric, TsMs: p.TsMs, Value: p.V}
		}
		return out, nil
	}
	merged, err := s.mergedSeries(ctx, driver, metric, sinceMs, untilMs, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Sample, len(merged))
	for i, p := range merged {
		out[i] = Sample{Driver: driver, Metric: metric, TsMs: p.TsMs, Value: p.V}
	}
	return out, nil
}

// SeriesPoint is one downsampling bucket of a metric: the average, the
// envelope (min/max — a short spike must not vanish from a zoomed-out
// chart the way pick-every-Nth-sample downsampling made it), and the
// number of raw samples that contributed.
type SeriesPoint struct {
	ResolutionMS int64    `json:"resolution_ms,omitempty"`
	FirstMS      int64    `json:"first_ms,omitempty"`
	Last         *float64 `json:"last,omitempty"`
	TsMs         int64    `json:"ts"`
	V            float64  `json:"v"`
	Min          float64  `json:"min"`
	Max          float64  `json:"max"`
	N            int64    `json:"n"`
}

// LoadSeriesBucketsOrRaw uses maxPoints=0 to return the stored resolution
// without further downsampling. Raw samples, when retained, have n=1.
// Aggregates carry their resolution, observed bounds and last actual value.
func (s *Store) LoadSeriesBucketsOrRaw(driver, metric string, sinceMs, untilMs int64, maxPoints int) ([]SeriesPoint, error) {
	return s.LoadSeriesBucketsOrRawContext(context.Background(), driver, metric, sinceMs, untilMs, maxPoints)
}

func (s *Store) LoadSeriesBucketsOrRawContext(ctx context.Context, driver, metric string, sinceMs, untilMs int64, maxPoints int) ([]SeriesPoint, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxPoints > 0 {
		return s.LoadSeriesBucketsContext(ctx, driver, metric, sinceMs, untilMs, maxPoints)
	}
	return s.mergedSeries(ctx, driver, metric, sinceMs, untilMs, 0)
}

// BucketWidthMs is the downsampling bucket width for a window and point
// budget, ceiled so the bucket count never exceeds maxPoints.
func BucketWidthMs(sinceMs, untilMs int64, maxPoints int) int64 {
	if maxPoints <= 0 {
		return 1
	}
	w := (untilMs - sinceMs + int64(maxPoints)) / int64(maxPoints)
	if w < 1 {
		w = 1
	}
	return w
}

// LoadSeriesBuckets aggregates one (driver, metric) series into at most
// maxPoints buckets, entirely in SQL — the previous approach shipped every
// raw row to Go and then threw most of them away, which on a 2 s cadence
// meant materializing ~40k rows per queried day. TsMs is the latest raw
// sample in each bucket; buckets with no samples are absent (no gap fill).
func (s *Store) LoadSeriesBuckets(driver, metric string, sinceMs, untilMs int64, maxPoints int) ([]SeriesPoint, error) {
	return s.LoadSeriesBucketsContext(context.Background(), driver, metric, sinceMs, untilMs, maxPoints)
}

func (s *Store) LoadSeriesBucketsContext(ctx context.Context, driver, metric string, sinceMs, untilMs int64, maxPoints int) ([]SeriesPoint, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxPoints <= 0 || untilMs < sinceMs {
		return nil, nil
	}
	if maxPoints > maxSeriesBuckets {
		return nil, ErrHistoryQueryLimit
	}
	if s.seriesHoursReady() && ((useSeriesHourRollup(sinceMs, untilMs) && BucketWidthMs(sinceMs, untilMs, maxPoints) >= seriesHourMs) || s.onlySeriesSummary(ctx, driver, metric, sinceMs, untilMs)) {
		if err := s.hydrateIntern(); err != nil {
			return nil, err
		}
		s.ts.mu.RLock()
		d, dOK := s.ts.drivers[driver]
		m, mOK := s.ts.metrics[metric]
		s.ts.mu.RUnlock()
		if dOK && mOK {
			return s.loadSeriesBucketsFromHours(ctx, d, m.id, sinceMs, untilMs, maxPoints)
		}
	}
	return s.mergedSeries(ctx, driver, metric, sinceMs, untilMs, maxPoints)
}

// LatestSample returns the most recent value for one (driver, metric).
// Returns sql.ErrNoRows if nothing has been recorded.
func (s *Store) LatestSample(driver, metric string) (Sample, error) {
	var sm Sample
	sm.Driver, sm.Metric = driver, metric
	err := s.history.QueryRow(`WITH identity AS (SELECT d.id AS driver_id,m.id AS metric_id FROM ts_drivers d,ts_metrics m WHERE d.name=? AND m.name=?)
 SELECT ts_ms,value FROM (
 SELECT l.ts_ms,l.value FROM ts_latest l JOIN identity i USING(driver_id,metric_id)
 UNION ALL SELECT s.ts_ms,s.value FROM ts_samples s JOIN identity i USING(driver_id,metric_id)
 UNION ALL SELECT b.last_ms,b.last_value FROM ts_buckets b JOIN identity i USING(driver_id,metric_id) WHERE b.resolution_ms=10000
 ) ORDER BY ts_ms DESC LIMIT 1`, driver, metric).Scan(&sm.TsMs, &sm.Value)
	if last, ok := s.windowLatest(driver, metric); ok && (errors.Is(err, sql.ErrNoRows) || err == nil && last.ts >= sm.TsMs) {
		sm.TsMs, sm.Value, err = last.ts, last.value, nil
	}
	return sm, err
}

// MetricInfo is one catalog entry: a metric name plus its display unit
// ("" when the driver never supplied one).
type MetricInfo struct {
	Name string `json:"name"`
	Unit string `json:"unit,omitempty"`
}

// MetricsCatalog returns every known metric with its persisted unit.
func (s *Store) MetricsCatalog() ([]MetricInfo, error) {
	if err := s.hydrateIntern(); err != nil {
		return nil, err
	}
	ts := s.ts
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make([]MetricInfo, 0, len(ts.metrics))
	for n, m := range ts.metrics {
		out = append(out, MetricInfo{Name: n, Unit: m.unit})
	}
	return out, nil
}

// MetricNames returns all known metric names, sorted alphabetically.
func (s *Store) MetricNames() ([]string, error) {
	if err := s.hydrateIntern(); err != nil {
		return nil, err
	}
	ts := s.ts
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make([]string, 0, len(ts.metrics))
	for n := range ts.metrics {
		out = append(out, n)
	}
	return out, nil
}

// DriverNames returns all known driver names, sorted alphabetically.
func (s *Store) DriverNames() ([]string, error) {
	if err := s.hydrateIntern(); err != nil {
		return nil, err
	}
	ts := s.ts
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make([]string, 0, len(ts.drivers))
	for n := range ts.drivers {
		out = append(out, n)
	}
	return out, nil
}
