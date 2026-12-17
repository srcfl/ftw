package state

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFreshSQLiteStoreDoesNotCreateBetaFiles(t *testing.T) {
	s := freshStore(t)
	if s.HistoryBackend()["engine"] != "sqlite" {
		t.Fatal(s.HistoryBackend())
	}
	for _, name := range []string{"history.duckdb", "history-hot.db"} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(s.mainDBPath), name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected %s: %v", name, err)
		}
	}
}

func TestHistoryReaderDoesNotBlockGoalsOrEnergyCommit(t *testing.T) {
	s := freshStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.RecordSamples([]Sample{{Driver: "ev", Metric: "power", TsMs: 1, Value: 7000}}); err != nil {
		t.Fatal(err)
	}
	reader, err := s.history.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	var n int
	if err := reader.QueryRow(`SELECT COUNT(*) FROM ts_samples`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := s.SaveConfig("ev_session:test", `{"estimated_wh":12345}`); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveConfig("charging_goal", `{"soc":0.8,"time":"07:00"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "ev", Metric: "power", TsMs: 2, Value: 7100}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FlushHistory(ctx); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > 500*time.Millisecond {
		t.Fatal("read snapshot blocked live work")
	}
	if s.HistoryWriterStatus().Committed != 1 {
		t.Fatal(s.HistoryWriterStatus())
	}
}

func betaSQLiteFixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := s.historyConfig("history_sqlite_generation")
	if err != nil {
		t.Fatal(err)
	}
	var samples []Sample
	for i := 1; i <= 2300; i++ {
		samples = append(samples, Sample{Driver: "meter", Metric: "power", TsMs: int64(i), Value: float64(i)})
	}
	if err := s.RecordSamples(samples); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveConfig("saved_goal", "80% by 07:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM config WHERE key='history_sqlite_generation'; INSERT INTO config VALUES('history_duckdb_generation',?)`, generation); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(filepath.Dir(path), "history.duckdb")
	if err := os.Rename(historyDatabasePath(path), old); err != nil {
		t.Fatal(err)
	}
	source, err := sql.Open("sqlite", ReadOnlyDatabaseURI(old))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	return path, source
}

func TestQueryLimitsRejectBeforeHugeOutput(t *testing.T) {
	s := freshStore(t)
	if _, err := s.LoadSeriesBuckets("ev", "power", 0, 10000, maxSeriesBuckets+1); !errors.Is(err, ErrHistoryQueryLimit) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.LoadSeriesContext(ctx, "ev", "power", 0, 1<<62, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestLiveTickSeedsAnHourWithoutSummary(t *testing.T) {
	s := freshStore(t)
	if err := s.RecordSamples([]Sample{{TsMs: 1, Driver: "ev", Metric: "power", Value: 100}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.history.Exec(`DELETE FROM ts_series_hour`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSamples([]Sample{{TsMs: 2, Driver: "ev", Metric: "power", Value: 200}}); err != nil {
		t.Fatal(err)
	}
	var n int
	var sum float64
	if err := s.history.QueryRow(`SELECT n,sum_value FROM ts_series_hour`).Scan(&n, &sum); err != nil {
		t.Fatal(err)
	}
	if n != 2 || sum != 300 {
		t.Fatalf("live write hid older raw rows: %d %v", n, sum)
	}
}

func TestOfflineBackupRefusesUnconvertedBeta(t *testing.T) {
	path, _ := betaSQLiteFixture(t)
	s, err := OpenBackupSource(path)
	if err == nil {
		s.Close()
		t.Fatal("backup silently used frozen SQLite rows")
	}
	if !strings.Contains(err.Error(), "v0.142.1-beta.1") {
		t.Fatal(err)
	}
}

func TestSQLiteFullHistoryDiskKeepsGoalAndRetriesWholeTick(t *testing.T) {
	s := freshStore(t)
	s.history.SetMaxOpenConns(1)
	if err := s.RecordSamples([]Sample{{TsMs: 1, Driver: "ev", Metric: "power", Value: 7000}}); err != nil {
		t.Fatal(err)
	}
	var pages int
	if err := s.history.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := s.history.Exec(fmt.Sprintf(`PRAGMA max_page_count=%d`, pages+2)); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.commitInterval = time.Hour
	p := HistoryPoint{TsMs: 2, JSON: `{"data":"` + strings.Repeat("x", 128<<10) + `"}`}
	if err := s.EnqueueTelemetryTick(&p, []Sample{{TsMs: 2, Driver: "ev", Metric: "power", Value: 7100}}, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	err := s.FlushHistory(ctx)
	cancel()
	if err == nil {
		t.Fatal("full database unexpectedly committed")
	}
	if s.HistoryWriterStatus().Committed != 0 {
		t.Fatal("partial tick acknowledged")
	}
	if err := s.SaveConfig("ev_goal", "80% by 07:00"); err != nil {
		t.Fatal("history failure blocked durable goal", err)
	}
	if _, err := s.history.Exec(`PRAGMA max_page_count=2147483646`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.FlushHistory(ctx); err != nil {
		t.Fatal(err)
	}
	if s.HistoryWriterStatus().Committed != 1 {
		t.Fatal(s.HistoryWriterStatus())
	}
	pts, err := s.LoadSeries("ev", "power", 0, 3, 0)
	if err != nil || len(pts) != 2 {
		t.Fatalf("retry lost or duplicated samples: %v %v", pts, err)
	}
	if got, _ := s.LoadConfig("ev_goal"); got != "80% by 07:00" {
		t.Fatal("goal lost", got)
	}
}

func TestHistoryCrashHelper(t *testing.T) {
	path := os.Getenv("FTW_STORAGE_CRASH_PATH")
	if path == "" {
		t.Skip("subprocess helper")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveConfig("ev_session", `{"soc":0.8021,"goal":0.8,"wh":13081}`); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueTelemetryTick(&HistoryPoint{TsMs: 123, JSON: "{}"}, []Sample{{TsMs: 123, Driver: "ev", Metric: "power", Value: 0}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	fmt.Println("STORAGE_COMMITTED")
	<-time.After(time.Minute)
}

func TestHistorySurvivesProcessKillAfterCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHistoryCrashHelper$")
	cmd.Env = append(os.Environ(), "FTW_STORAGE_CRASH_PATH="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	ready := false
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if lines.Text() == "STORAGE_COMMITTED" {
			ready = true
			break
		}
	}
	if !ready {
		cmd.Wait()
		t.Fatal("helper never committed", ctx.Err(), lines.Err())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("helper exited cleanly")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, _ := s.LoadConfig("ev_session"); got != `{"soc":0.8021,"goal":0.8,"wh":13081}` {
		t.Fatal("session lost", got)
	}
	pts, err := s.LoadSeries("ev", "power", 0, 200, 0)
	if err != nil || len(pts) != 1 || pts[0].Value != 0 {
		t.Fatalf("committed telemetry lost: %v %v", pts, err)
	}
}

func TestHistoryCommitSyncsWAL(t *testing.T) {
	s := freshStore(t)
	var conns []*sql.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < 4; i++ {
		c, err := s.history.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var sync int
		if err := c.QueryRowContext(context.Background(), `PRAGMA synchronous`).Scan(&sync); err != nil {
			t.Fatal(err)
		}
		if sync != 2 {
			t.Fatalf("history acknowledged before WAL sync: %d", sync)
		}
	}
}

// Opt-in admission fixture: records kernel peak RSS on the target. Also use
// an enforced memory limit when the host kernel supports one.
func TestStorageAdmissionDurableGoalsWithoutBackup(t *testing.T) {
	if os.Getenv("FTW_STORAGE_ADMISSION") != "1" {
		t.Skip("set FTW_STORAGE_ADMISSION=1 for the target IO baseline")
	}
	s := freshStore(t)
	defer checkStorageAdmissionRSS(t)
	s.historyWriter.commitInterval = 20 * time.Millisecond
	var worst time.Duration
	for i := 0; i < 200; i++ {
		start := time.Now()
		if err := s.SaveConfig("ev_goal", fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
		worst = max(worst, time.Since(start))
		if err := s.EnqueueTelemetryTick(nil, []Sample{{TsMs: int64(i + 1), Driver: "ev", Metric: "power", Value: 7000}}, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.FlushHistory(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("without backup: max durable goal save %v, history %+v", worst, s.HistoryWriterStatus())
	if worst > 2*time.Second {
		t.Fatalf("durable goal baseline exceeds latency limit: %v", worst)
	}
}

func TestStorageAdmissionBackupRestoreWithLiveWrites(t *testing.T) {
	if os.Getenv("FTW_STORAGE_ADMISSION") != "1" {
		t.Skip("set FTW_STORAGE_ADMISSION=1 for the 48 MiB backup fixture")
	}
	s := freshStore(t)
	defer checkStorageAdmissionRSS(t)
	payload := `{"samples":"` + strings.Repeat("abcdefgh01234567", 1024) + `"}`
	points := make([]HistoryPoint, 3000)
	for i := range points {
		points[i] = HistoryPoint{TsMs: int64(i + 1), GridW: float64(i), JSON: payload}
	}
	if err := s.BulkRecordHistory(points); err != nil {
		t.Fatal(err)
	}
	points = nil
	if err := s.SaveConfig("ev_goal", "80% by 07:00"); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.commitInterval = 20 * time.Millisecond
	backup := filepath.Join(t.TempDir(), "full.gz")
	done := make(chan error, 1)
	go func() {
		done <- s.BackupToCompressedWithProgress(backup, func(p BackupProgress) {
			t.Logf("backup phase=%s bytes=%d/%d", p.Phase, p.CompletedBytes, p.TotalBytes)
		})
	}()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var writes int
	var worst time.Duration
loop:
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			break loop
		case <-ticker.C:
			start := time.Now()
			if err := s.SaveConfig("admission_check", fmt.Sprint(writes)); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed > worst {
				worst = elapsed
				if elapsed > 500*time.Millisecond {
					t.Logf("slow durable goal save: %v at live write %d", elapsed, writes)
				}
			}
			writes++
			if err := s.EnqueueTelemetryTick(nil, []Sample{{TsMs: 100000 + int64(writes), Driver: "ev", Metric: "power", Value: 7000}}, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.FlushHistory(ctx); err != nil {
		t.Fatal(err)
	}
	status := s.HistoryWriterStatus()
	if writes == 0 || status.Rejected != 0 || status.Committed != uint64(writes) {
		t.Fatalf("backup interrupted telemetry: writes=%d status=%+v", writes, status)
	}
	if worst > 2*time.Second {
		t.Fatalf("backup blocked settings for %v", worst)
	}
	f, err := os.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	path := filepath.Join(t.TempDir(), "state.db")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(out, gz)
	closeErr := out.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var n, bytes int64
	var sum float64
	if err := restored.history.QueryRow(`SELECT COUNT(*),SUM(length(json)),SUM(grid_w) FROM history_hot`).Scan(&n, &bytes, &sum); err != nil {
		t.Fatal(err)
	}
	if n != 3000 || bytes != 3000*int64(len(payload)) || sum != 4498500 {
		t.Fatalf("backup differs: %d %d %v", n, bytes, sum)
	}
	if goal, _ := restored.LoadConfig("ev_goal"); goal != "80% by 07:00" {
		t.Fatal("restored goal differs", goal)
	}
	// Wide rows must not make either a chart or a raw export exceed its budget.
	if pts, err := s.LoadHistory(0, 4000, 64); err != nil || len(pts) > 64 {
		t.Fatalf("bounded chart: %d %v", len(pts), err)
	}
	if _, err := s.LoadHistory(0, 4000, 0); !errors.Is(err, ErrHistoryQueryLimit) {
		t.Fatal("raw JSON output was unbounded", err)
	}
	t.Logf("verified %d snapshot rows, %d live commits, max durable setting write %v", n, writes, worst)
}

func TestBetaOpenRefusalDoesNotChangeStateSource(t *testing.T) {
	path, _ := betaSQLiteFixture(t)
	before, err := historyFileHash(path)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path); !errors.Is(err, errUnconvertedBeta) {
		if s != nil {
			s.Close()
		}
		t.Fatal("unconverted beta opened", err)
	}
	after, err := historyFileHash(path)
	if err != nil || before != after {
		t.Fatal("failed startup changed conversion source", err)
	}
}

// A box that converted its DuckDB history keeps the beta key. The guard for
// unconverted history must let it start, and its raw rows must stay.
func TestConvertedBetaHistoryKeepsStarting(t *testing.T) {
	path := convertedBetaStore(t)
	for start := 0; start < 2; start++ {
		s, err := OpenForCore(path, "")
		if err != nil {
			t.Fatal("converted beta history does not start", start, err)
		}
		if events := s.HealEvents(); len(events) != 0 {
			t.Fatal("converted history was replaced by an empty one", events)
		}
		if err := s.RecordSamples([]Sample{{TsMs: 1, Driver: "old", Metric: "power", Value: 1}}); err != nil {
			t.Fatal(err)
		}
		if got, err := s.LoadSeries("old", "power", 0, 2, 0); err != nil || len(got) != 1 {
			t.Fatal("converted raw rows are gone", got, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func historyFileHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	return fmt.Sprintf("%x", sha256.Sum256(data)), err
}
