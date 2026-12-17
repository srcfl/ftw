package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"
)

// The releases up to v0.199 wrote chart detail as one row per ten seconds and
// one per minute. Their files are on boxes, so tests still write such rows.

type bucketKey struct{ driver, metric, start, width int64 }

// oldReleaseTick stores samples the way those releases did.
func oldReleaseTick(t testing.TB, s *Store, samples []Sample) {
	t.Helper()
	if err := s.hydrateIntern(); err != nil {
		t.Fatal(err)
	}
	rs, err := s.resolveSamples(samples)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.storeHistory(func(ctx context.Context, tx *sql.Tx) error { return s.insertAggregateSamples(ctx, tx, rs) }); err != nil {
		t.Fatal(err)
	}
}

// Retry receipts wrap these updates, so an uncertain commit cannot add the
// same tick twice. Collapse duplicate source timestamps before aggregation.
func (s *Store) insertAggregateSamples(ctx context.Context, tx *sql.Tx, rs []resolvedSample) error {
	unique := make(map[[3]int64]resolvedSample, len(rs))
	for _, r := range rs {
		k := [3]int64{r.dID, r.mID, r.ts}
		if _, exists := unique[k]; !exists {
			unique[k] = r
		}
	}
	keys := make([][3]int64, 0, len(unique))
	for k := range unique {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		for n := range 3 {
			if keys[i][n] != keys[j][n] {
				return keys[i][n] < keys[j][n]
			}
		}
		return false
	})
	groups := make(map[bucketKey]BucketSummary)
	seenByBucket := make(map[bucketKey][]byte)
	hours := make(map[seriesHourKey]*seriesHourAcc)
	for _, k := range keys {
		r := unique[k]
		hotKey := bucketKey{r.dID, r.mID, bucketStart(r.ts, HistoryResolutionMS), HistoryResolutionMS}
		seen, loaded := seenByBucket[hotKey]
		if !loaded {
			err := tx.QueryRowContext(ctx, `SELECT seen_ms FROM ts_buckets WHERE driver_id=? AND metric_id=? AND start_ms=? AND resolution_ms=?`, hotKey.driver, hotKey.metric, hotKey.start, hotKey.width).Scan(&seen)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var added bool
		seen, added = addBucketTimestamp(seen, r.ts-hotKey.start)
		seenByBucket[hotKey] = seen
		if !added {
			continue
		}
		for _, width := range []int64{HistoryResolutionMS, ArchiveResolutionMS} {
			key := bucketKey{r.dID, r.mID, bucketStart(r.ts, width), width}
			b := groups[key]
			b.StartMS, b.ResolutionMS = key.start, width
			b.merge(BucketSummary{N: 1, Sum: r.v, Min: r.v, Max: r.v, Last: r.v, FirstMS: r.ts, LastMS: r.ts})
			groups[key] = b
		}
		addSeriesHourSample(hours, r.dID, r.mID, r.ts, r.v)
	}
	// Seed the hour from raw rows already there before adding new summaries.
	if err := s.seedSeriesHours(ctx, tx, rs); err != nil {
		return err
	}
	for k, b := range groups {
		if err := b.validate(); err != nil {
			return err
		}
		var sealed int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ts_bucket_days WHERE day_ms=? AND through_ms>?)`, bucketStart(k.start, 24*time.Hour.Milliseconds()), k.start).Scan(&sealed); err != nil {
			return err
		}
		if sealed != 0 {
			return fmt.Errorf("history interval already archived: %d; correction requires a complete bucket", k.start)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO ts_buckets(driver_id,metric_id,start_ms,resolution_ms,first_ms,last_ms,n,sum_value,min_value,max_value,last_value,seen_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(driver_id,metric_id,start_ms,resolution_ms) DO UPDATE SET
 seen_ms=excluded.seen_ms,first_ms=MIN(first_ms,excluded.first_ms),last_ms=MAX(last_ms,excluded.last_ms),
 last_value=CASE WHEN excluded.last_ms>=last_ms THEN excluded.last_value ELSE last_value END,
 n=n+excluded.n,sum_value=sum_value+excluded.sum_value,min_value=MIN(min_value,excluded.min_value),max_value=MAX(max_value,excluded.max_value)`,
			k.driver, k.metric, k.start, k.width, b.FirstMS, b.LastMS, b.N, b.Sum, b.Min, b.Max, b.Last, nonNilBytes(seenByBucket[k]))
		if err != nil {
			return err
		}
		if k.width == HistoryResolutionMS {
			// Keep one actual observation per series after its chart buckets
			// leave SQLite. Status codes must never come from a bucket mean.
			if _, err := tx.ExecContext(ctx, `INSERT INTO ts_latest(driver_id,metric_id,ts_ms,value) VALUES(?,?,?,?)
 ON CONFLICT(driver_id,metric_id) DO UPDATE SET ts_ms=excluded.ts_ms,value=excluded.value WHERE excluded.ts_ms>ts_latest.ts_ms`, k.driver, k.metric, b.LastMS, b.Last); err != nil {
				return err
			}
		}
	}
	return s.upsertSeriesHoursTx(ctx, tx, hours)
}

func nonNilBytes(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}
