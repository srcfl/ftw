package state

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHistoryGoesToItsOwnFile(t *testing.T) {
	s := freshStore(t)
	p := HistoryPoint{TsMs: 1000, GridW: 42, JSON: `{"source":"meter"}`}
	samples := []Sample{{Driver: "meter", Metric: "grid_w", TsMs: 1000, Value: 42, Unit: "W"}}
	if err := s.RecordTick(p, samples); err != nil {
		t.Fatal(err)
	}
	p.GridW = 84
	samples[0].Value = 84
	if err := s.RecordTick(p, samples); err != nil {
		t.Fatal(err)
	}
	h, err := s.LoadHistory(1000, 1000, 0)
	if err != nil || len(h) != 1 || h[0].GridW != 84 {
		t.Fatalf("history last-write semantics: %+v %v", h, err)
	}
	v, err := s.LoadSeries("meter", "grid_w", 1000, 1000, 0)
	if err != nil || len(v) != 1 || v[0].Value != 42 {
		t.Fatalf("sample first-write semantics: %+v %v", v, err)
	}
	for _, table := range []string{"history_hot", "ts_samples"} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("live write reached SQLite %s: %d %v", table, n, err)
		}
	}
}

func TestHistoryQueueDoesNotWaitOnDiskAndRejectsOverflow(t *testing.T) {
	s := sourceStore(t)
	base := time.Now().UTC().Truncate(time.Minute).UnixMilli()
	s.historyWriteMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.historyWriteMu.Unlock()
		}
	}()
	samples := []Sample{{Driver: "meter", Metric: "power", TsMs: base, Value: 17}}
	start := time.Now()
	for i := 0; i < historyQueueTicks; i++ {
		samples[0].TsMs = base + int64(i)*HistoryResolutionMS
		if err := s.EnqueueTelemetryTick(nil, samples, nil); err != nil {
			t.Fatal(err)
		}
	}
	if time.Since(start) > time.Second {
		t.Fatal("queue admission waited on disk")
	}
	if err := s.EnqueueTelemetryTick(nil, samples, nil); err == nil {
		t.Fatal("overflow accepted")
	}
	samples[0].Value = 999 // caller memory may change immediately after admission
	status := s.HistoryWriterStatus()
	if status.Committed != 0 || status.Accepted != historyQueueTicks || status.Rejected != 1 || status.Pending != historyQueueTicks {
		t.Fatalf("false commit or admission counts: %+v", status)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if !errors.Is(s.FlushHistory(ctx), context.DeadlineExceeded) {
		t.Fatal("flush claimed a blocked write was durable")
	}
	s.historyWriteMu.Unlock()
	locked = false
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	if err := s.FlushHistory(ctx2); err != nil {
		t.Fatal(err)
	}
	v, err := s.LoadSeries("meter", "power", base, base+historyQueueTicks*HistoryResolutionMS, 0)
	if err != nil || len(v) != historyQueueTicks {
		t.Fatalf("drained samples=%d err=%v", len(v), err)
	}
	for _, sm := range v {
		if sm.Value != 17 {
			t.Fatal("queued payload changed with caller memory")
		}
	}
}

func TestHistoryUnboundPrimaryFails(t *testing.T) {
	for _, kind := range []string{"unbound", "wrong-pending"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.RecordHistory(HistoryPoint{TsMs: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`DELETE FROM config WHERE key LIKE 'history_%'`); err != nil {
				t.Fatal(err)
			}
			if kind == "wrong-pending" {
				if err := s.SaveConfig("history_sqlite_pending_generation", "unrelated"); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if reopened, err := Open(path); err == nil {
				reopened.Close()
				t.Fatal("silently accepted unbound history")
			}
		})
	}
}

func TestOfflineBackupIncludesSQLiteCorrectionsAndRestoresBesideOldPrimary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BulkRecordHistory([]HistoryPoint{
		{TsMs: 1, GridW: 10, JSON: "{}"},
		{TsMs: 100, GridW: 100, JSON: "{}"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.BulkRecordHistory([]HistoryPoint{{TsMs: 1, GridW: 20, JSON: "{}"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	backup, err := OpenBackupSource(path)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "export.db")
	if err := backup.exportDatabase(context.Background(), dst); err != nil {
		t.Fatal(err)
	}
	backup.Close()
	// An older Core sees the complete export, including corrections to old rows.
	old, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	var value float64
	if err := old.QueryRow(`SELECT grid_w FROM history_hot WHERE ts_ms=1`).Scan(&value); err != nil || value != 20 {
		t.Fatalf("old reader got %v %v", value, err)
	}
	// Simulate further writes by the older Core before another upgrade.
	if _, err := old.Exec(`INSERT INTO history_hot(ts_ms,grid_w,json) VALUES (200,200,'{}')`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	h, err := restored.LoadHistory(0, 300, 0)
	if err != nil || len(h) != 3 || h[0].GridW != 20 || h[2].GridW != 200 {
		t.Fatalf("restore/old/new lost history: %+v %v", h, err)
	}
	prior, err := filepath.Glob(historyDatabasePath(path) + ".before-restore-*")
	if err != nil || len(prior) == 0 {
		t.Fatal("restore did not preserve previous history")
	}
}

func TestHistoryRejectsNonFiniteAndCanonicalizesZero(t *testing.T) {
	s := freshStore(t)
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := s.RecordSamples([]Sample{{Driver: "d", Metric: "m", TsMs: 1, Value: v}}); err == nil {
			t.Fatal("accepted non-finite sample")
		}
		if err := s.RecordHistory(HistoryPoint{TsMs: 1, GridW: v}); err == nil {
			t.Fatal("accepted non-finite history")
		}
		if err := s.BulkRecordHistory([]HistoryPoint{{TsMs: 1, GridW: 1}, {TsMs: 2, GridW: v}}); err == nil {
			t.Fatal("accepted non-finite backfill")
		}
	}
	if err := s.RecordTick(HistoryPoint{TsMs: 1, GridW: math.Copysign(0, -1)}, []Sample{{Driver: "d", Metric: "m", TsMs: 1, Value: math.Copysign(0, -1)}}); err != nil {
		t.Fatal(err)
	}
	v, err := s.LatestSample("d", "m")
	if err != nil || math.Float64bits(v.Value) != 0 {
		t.Fatalf("zero was not canonical: %v %v", v, err)
	}
	if err := s.BackupToCompressed(filepath.Join(t.TempDir(), "zero.db.gz")); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryQueryCancellation(t *testing.T) {
	s := freshStore(t)
	now := time.Now().UTC()
	if err := s.RecordSamples([]Sample{{Driver: "d", Metric: "m", TsMs: now.AddDate(0, 0, -40).UnixMilli(), Value: 1}, {Driver: "d", Metric: "m", TsMs: now.UnixMilli(), Value: 2}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.LoadHistoryContext(ctx, 0, now.UnixMilli(), 100); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.LoadSeriesBucketsOrRawContext(ctx, "d", "m", 0, now.UnixMilli(), 100); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBulkHistoryDuplicateLastValueWins(t *testing.T) {
	s := freshStore(t)
	if err := s.BulkRecordHistory([]HistoryPoint{{TsMs: 1, GridW: 10}, {TsMs: 1, GridW: 20}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.LoadHistory(1, 1, 0)
	if err != nil || len(rows) != 1 || rows[0].GridW != 20 {
		t.Fatalf("bulk duplicate changed precedence: %+v %v", rows, err)
	}
}
