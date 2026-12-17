package state

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
)

// A few old minutes must not scan every newer dashboard row once per bucket.
// This is the shape of the Pi's first aggregate-retention run after an update.
func TestDashboardRollupWithLargeRecentWindow(t *testing.T) {
	s := freshStore(t)
	const rows = 20000
	const buckets = 128
	const width = int64(60000)
	base := time.Now().UTC().Truncate(time.Hour).UnixMilli()
	tx, err := s.history.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO history_dashboard VALUES(?,10000,?,?,3,100,0,0,100,0.5,?,X'')`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	detail := strings.Repeat("x", 4096)
	for i := 0; i < rows; i++ {
		ms := base + int64(i)*10000
		if _, err := stmt.Exec(ms, ms, ms+9000, fmt.Sprintf(`{"sample":%d,"detail":"%s"}`, i, detail)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	started := time.Now()
	if err := s.rollDashboard(ctx, 10000, width, base+buckets*width); err != nil {
		t.Fatal(err)
	}
	t.Logf("rolled %d source rows beside %d recent rows in %s", buckets*6, rows-buckets*6, time.Since(started))
	var count, samples int64
	if err := s.history.QueryRow(`SELECT COUNT(*),SUM(n) FROM history_dashboard WHERE resolution_ms=60000`).Scan(&count, &samples); err != nil {
		t.Fatal(err)
	}
	if count != buckets || samples != buckets*6*3 {
		t.Fatalf("buckets=%d samples=%d", count, samples)
	}
	if err := s.history.QueryRow(`SELECT COUNT(*) FROM history_dashboard WHERE resolution_ms=10000`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != rows-buckets*6 {
		t.Fatalf("recent rows=%d", count)
	}
	var newest string
	if err := s.history.QueryRow(`SELECT json FROM history_dashboard WHERE start_ms=? AND resolution_ms=60000`, base).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(newest, `"sample":5,`) {
		t.Fatal("lost newest detail")
	}
}

// Maintenance that waits for the card holds up no tick.
func TestCollectionGoesOnWhileDashboardRowsAreRead(t *testing.T) {
	reading, release := make(chan struct{}), make(chan struct{})
	var entered, released sync.Once
	defer released.Do(func() { close(release) })
	fn := fmt.Sprintf("test_dashboard_read_%d", time.Now().UnixNano())
	if err := sqlite.RegisterScalarFunction(fn, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		entered.Do(func() { close(reading); <-release })
		return args[0], nil
	}); err != nil {
		t.Fatal(err)
	}
	s := freshStore(t)
	for _, q := range []string{
		`INSERT INTO history_dashboard VALUES(0,10000,0,9000,3,100,0,0,100,0.5,'first',X'')`,
		// The roll reads the quality of each row in the same query.
		`ALTER TABLE history_quality RENAME TO quality_source`,
		`INSERT INTO quality_source VALUES('dashboard',0,10000,0)`,
		`CREATE VIEW history_quality AS SELECT kind,start_ms,resolution_ms,` + fn + `(missing) AS missing FROM quality_source`,
		`CREATE TRIGGER delete_quality INSTEAD OF DELETE ON history_quality BEGIN
 DELETE FROM quality_source WHERE kind=OLD.kind AND start_ms=OLD.start_ms AND resolution_ms=OLD.resolution_ms; END`,
	} {
		if _, err := s.history.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.rollDashboard(ctx, 10000, 60000, 60000) }()
	select {
	case <-reading:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	began := time.Now()
	for i := range int64(20) {
		if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: began.UnixMilli() + i, Value: 42}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(began); took > time.Second {
		t.Fatalf("20 ticks waited %v for the dashboard scan", took)
	}
	released.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := s.FlushHistory(ctx); err != nil {
		t.Fatal(err)
	}
	if st := s.HistoryWriterStatus(); st.Committed != 20 || st.Rejected != 0 {
		t.Fatalf("ticks lost: %+v", st)
	}
	var n, first, last int64
	var power, soc float64
	var detail string
	if err := s.history.QueryRow(`SELECT n,first_ms,last_ms,grid_w,bat_soc,json FROM history_dashboard WHERE resolution_ms=60000`).Scan(&n, &first, &last, &power, &soc, &detail); err != nil {
		t.Fatal(err)
	}
	if n != 3 || first != 0 || last != 9000 || power != 100 || soc != .5 || detail != "first" {
		t.Fatalf("wrong rollup: %d %d %d %v %v %s", n, first, last, power, soc, detail)
	}
}

func TestDashboardRollupFailureRetainsSourceAndRetryIsExact(t *testing.T) {
	s := freshStore(t)
	for _, q := range []string{
		`INSERT INTO history_dashboard VALUES(0,10000,0,9000,3,100,0,0,100,0.5,'last',X'')`,
		`CREATE TRIGGER fail_dashboard_delete BEFORE DELETE ON history_dashboard BEGIN SELECT RAISE(ABORT,'prune failed'); END`,
	} {
		if _, err := s.history.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.rollDashboard(ctx, 10000, 60000, 60000); err == nil || !strings.Contains(err.Error(), "prune failed") {
		t.Fatalf("expected prune error: %v", err)
	}
	var rows, n, width int64
	if err := s.history.QueryRow(`SELECT COUNT(*),SUM(n),MAX(resolution_ms) FROM history_dashboard`).Scan(&rows, &n, &width); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || n != 3 || width != 10000 {
		t.Fatalf("failed transaction changed source: %d %d %d", rows, n, width)
	}
	if _, err := s.history.Exec(`DROP TRIGGER fail_dashboard_delete`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.rollDashboard(ctx, 10000, 60000, 60000); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.history.QueryRow(`SELECT COUNT(*),SUM(n),MAX(resolution_ms) FROM history_dashboard`).Scan(&rows, &n, &width); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || n != 3 || width != 60000 {
		t.Fatalf("retry changed totals: %d %d %d", rows, n, width)
	}
}
