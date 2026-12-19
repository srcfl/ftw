package state

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// captureLog collects what a start writes to the log.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &out
}

func historyMarkers(t *testing.T, s *Store) map[string]bool {
	t.Helper()
	rows, err := s.history.Query(`SELECT name FROM history_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// assertHistoryComplete checks what /api/health shows; ready is the fast path
// of long charts.
func assertHistoryComplete(t *testing.T, s *Store, ready bool) {
	t.Helper()
	backend := s.HistoryBackend()
	migration := backend["migration"].(map[string]any)
	if migration["state"] != "complete" || migration["phase"] != "complete" || migration["history_complete"] != true {
		t.Fatalf("health does not show a complete history: %v", migration)
	}
	if got := backend["series_hour"].(map[string]any)["ready"]; got != ready || s.seriesHoursReady() != ready {
		t.Fatalf("series hours ready = %v, want %v", got, ready)
	}
}

// v0155Store is a box as v0.155.1 and later leave it: raw polls are gone,
// old hours have only a summary, and the frozen chart tables hold the years
// before September.
func v0155Store(t *testing.T) (path string, hour int64, frozen []HistoryPoint) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "state.db")
	s, err := OpenForCore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Hour)
	hour = now.Add(-120 * 24 * time.Hour).UnixMilli()
	frozen = []HistoryPoint{
		{TsMs: now.Add(-400 * 24 * time.Hour).UnixMilli(), GridW: -13, PVW: 17, JSON: `{"old":"cold"}`},
		{TsMs: now.Add(-135 * 24 * time.Hour).UnixMilli(), GridW: 23, PVW: 29, JSON: `{"old":"warm"}`},
		{TsMs: now.Add(-100 * 24 * time.Hour).UnixMilli(), GridW: 31, PVW: 37, JSON: `{"old":"hot"}`},
	}
	for i, table := range []string{"history_cold", "history_warm", "history_hot"} {
		p := frozen[i]
		if _, err := s.history.Exec(`INSERT INTO `+table+` VALUES(?,?,?,?,?,?,?)`, p.TsMs, p.GridW, p.PVW, p.BatW, p.LoadW, p.BatSoC, p.JSON); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.history.Exec(`INSERT INTO ts_drivers(id,name) VALUES(7,'meter'); INSERT INTO ts_metrics(id,name,unit) VALUES(9,'power','W');
 INSERT INTO ts_series_hour(driver_id,metric_id,hour_ms,sum_value,min_value,max_value,n,last_ts_ms) VALUES(7,9,?,40,10,30,2,?),(7,9,?,50,50,50,1,?);
 INSERT INTO energy_ledger_entries VALUES(1,'site','import',3600000,3600000,12.5,'hardware_counter','measured','counter',1,3600000);
 INSERT OR IGNORE INTO history_migrations(name) VALUES('legacy-charts-recovered-v1')`,
		hour, hour+2000, hour+2*seriesHourMs, hour+2*seriesHourMs+1000); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path, hour, frozen
}

func assertV0155History(t *testing.T, s *Store, hour int64, frozen []HistoryPoint) {
	t.Helper()
	charts, err := s.LoadHistory(frozen[0].TsMs, frozen[2].TsMs, 0)
	if err != nil || len(charts) != len(frozen) {
		t.Fatalf("frozen charts = %+v, %v", charts, err)
	}
	for i, p := range frozen {
		if charts[i].TsMs != p.TsMs || charts[i].GridW != p.GridW || charts[i].PVW != p.PVW || !strings.Contains(charts[i].JSON, strings.Trim(p.JSON, "{}")) {
			t.Fatalf("frozen point changed: %+v, want %+v", charts[i], p)
		}
	}
	// An hour with only a summary left reads the same at every resolution.
	for _, points := range []int{0, 1000} {
		got, err := s.LoadSeriesBucketsOrRaw("meter", "power", hour, hour+24*seriesHourMs-1, points)
		if err != nil || len(got) != 2 {
			t.Fatalf("points=%d: hourly history = %+v, %v", points, got, err)
		}
		if p := got[0]; p.V != 20 || p.N != 2 || p.Min != 10 || p.Max != 30 || p.ResolutionMS != HistoryHourResolutionMS || p.Last != nil || p.FirstMS != 0 {
			t.Fatalf("summary shown as a raw reading: %+v", p)
		}
		if p := got[1]; p.V != 50 || p.N != 1 {
			t.Fatalf("second hour changed: %+v", p)
		}
	}
	raw, err := s.LoadSeries("meter", "power", hour, hour+24*seriesHourMs-1, 0)
	if err != nil || len(raw) != 2 || raw[0].Value != 20 {
		t.Fatalf("sample reader disagrees with the chart: %+v, %v", raw, err)
	}
	var wh float64
	if err := s.history.QueryRow(`SELECT SUM(energy_wh) FROM energy_ledger_entries`).Scan(&wh); err != nil || wh != 12.5 {
		t.Fatalf("energy ledger = %v, %v", wh, err)
	}
}

func TestFreshHistoryIsBoundAndReady(t *testing.T) {
	log := captureLog(t)
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := OpenForCore(path, filepath.Join(filepath.Dir(path), "cold"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	active, err := s.historyConfig("history_sqlite_generation")
	if err != nil || active == "" {
		t.Fatalf("generation = %q, %v", active, err)
	}
	markers := historyMarkers(t, s)
	if !markers["generation:"+active] || !markers[historyImported] || !markers[seriesHoursMigration] {
		t.Fatalf("markers = %v", markers)
	}
	assertHistoryComplete(t, s, true)
	if strings.Contains(log.String(), lastImportRelease) {
		t.Fatalf("a new box was told about old history: %s", log)
	}
}

func TestHistoryFromV0155StaysComplete(t *testing.T) {
	path, hour, frozen := v0155Store(t)
	var before map[string]bool
	for start := 0; start < 2; start++ {
		s, err := OpenForCore(path, filepath.Join(filepath.Dir(path), "cold"))
		if err != nil {
			t.Fatal(err)
		}
		if len(s.HealEvents()) != 0 {
			t.Fatal(s.HealEvents())
		}
		assertHistoryComplete(t, s, true)
		assertV0155History(t, s, hour, frozen)
		markers := historyMarkers(t, s)
		if before != nil && len(markers) != len(before) {
			t.Fatalf("markers changed over a restart: %v, then %v", before, markers)
		}
		before = markers
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// The marker can be missing on a box whose history is whole, such as one
// stopped before the old backfill wrote it. Nothing is left to import there,
// so the start sets it.
func TestMissingSeriesHourMarkerIsSetWhenNothingIsLeft(t *testing.T) {
	path, hour, frozen := v0155Store(t)
	dropMarkers(t, path, seriesHoursMigration)
	log := captureLog(t)
	s, err := OpenForCore(path, filepath.Join(filepath.Dir(path), "cold"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	assertHistoryComplete(t, s, true)
	assertV0155History(t, s, hour, frozen)
	if strings.Contains(log.String(), lastImportRelease) {
		t.Fatalf("logged old history that is not there: %s", log)
	}
}

func dropMarkers(t *testing.T, path string, names ...string) {
	t.Helper()
	db, err := openDurableHistory(historyDatabasePath(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, name := range names {
		if _, err := db.Exec(`DELETE FROM history_migrations WHERE name=?`, name); err != nil {
			t.Fatal(err)
		}
	}
}

// oldFile is what the tests put in cold/: readable to a check of the first and
// last bytes, or not.
func oldFile(rel string, readable bool) string {
	if readable {
		return "PAR1" + rel + "PAR1"
	}
	return "PAR1" + rel
}

// A box that never finished the old import starts, says once which release
// can finish it, and changes neither the files nor the rows. A file that is
// imported, or that no release can read, is no reason to go back.
func TestUnimportedHistoryIsLeftInPlace(t *testing.T) {
	const day, next = "2026/01/02.parquet", "2026/01/03.parquet"
	const bucket, legacy = "2026/01/02.buckets.parquet", "2026/01/02.legacy-buckets.parquet"
	exec := func(query string, args ...any) func(*testing.T, *sql.DB) {
		return func(t *testing.T, db *sql.DB) {
			if _, err := db.Exec(query, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	hash := func(rel string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(oldFile(rel, true)))) }
	dayReceipt := func(rel, sum string) func(*testing.T, *sql.DB) {
		return exec(`INSERT INTO ts_archive_days(path,sha256) VALUES(?,?)`, rel, sum)
	}
	bucketReceipt := func(rel string) func(*testing.T, *sql.DB) {
		return exec(`INSERT INTO history_migrations(name) VALUES(?)`, "plain-archive:"+hash(rel))
	}
	noMarker := exec(`DELETE FROM history_migrations WHERE name=?`, seriesHoursMigration)
	type seed = []func(*testing.T, *sql.DB)
	for _, tc := range []struct {
		name   string
		files  []string
		broken []string // files no release can read
		seed   seed
		ready  bool // the summaries already cover every reading
		quiet  bool // no release can import what is left
	}{
		{name: "sample day without marker", files: []string{day}, seed: seed{noMarker}},
		{name: "half the sample days imported", files: []string{day, next}, seed: seed{noMarker, dayReceipt(day, hash(day))}},
		{name: "sample day changed after its import", files: []string{day}, seed: seed{noMarker, dayReceipt(day, hash(next))}},
		{name: "imported sample day without marker", files: []string{day}, seed: seed{noMarker, dayReceipt(day, hash(day))}, ready: true, quiet: true},
		{name: "imported sample day with marker", files: []string{day}, seed: seed{dayReceipt(day, hash(day))}, ready: true, quiet: true},
		{name: "sample day v0.198 went past", files: []string{day}, ready: true, quiet: true},
		{name: "unreadable sample day", broken: []string{day}, seed: seed{noMarker}, ready: true, quiet: true},
		{name: "unreadable sample day beside one to import", files: []string{next}, broken: []string{day}, seed: seed{noMarker}},
		{name: "bucket day without marker", files: []string{bucket, legacy}, seed: seed{noMarker}},
		{name: "bucket day with marker", files: []string{bucket}, ready: true},
		{name: "imported bucket day", files: []string{bucket}, seed: seed{bucketReceipt(bucket)}, ready: true, quiet: true},
		{name: "one bucket day of two imported", files: []string{bucket, "2026/01/03.buckets.parquet"}, seed: seed{bucketReceipt(bucket)}, ready: true},
		{name: "unreadable bucket day", broken: []string{bucket}, seed: seed{noMarker}, ready: true, quiet: true},
		{name: "unreadable bucket day moved aside", files: []string{legacy}, broken: []string{bucket + ".unreadable"}, seed: seed{noMarker}, ready: true, quiet: true},
		{name: "planner days", files: []string{"diagnostics/" + day}, ready: true, quiet: true},
		{name: "raw rows in history.db", seed: seed{noMarker, exec(`INSERT INTO ts_samples VALUES(7,9,1000,5)`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, hour, frozen := v0155Store(t)
			db, err := openDurableHistory(historyDatabasePath(path))
			if err != nil {
				t.Fatal(err)
			}
			for _, apply := range tc.seed {
				apply(t, db)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			cold := filepath.Join(filepath.Dir(path), "cold")
			want := map[string]string{}
			for _, rel := range tc.files {
				want[rel] = oldFile(rel, true)
			}
			for _, rel := range tc.broken {
				want[rel] = oldFile(rel, false)
			}
			for rel, data := range want {
				file := filepath.Join(cold, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			log := captureLog(t)
			for start := 0; start < 2; start++ {
				log.Reset()
				s, err := OpenForCore(path, cold)
				if err != nil {
					t.Fatalf("start %d: old history stopped Core: %v", start, err)
				}
				named, state := 1, "not_imported"
				if tc.quiet {
					named, state = 0, "complete"
				}
				if n := strings.Count(log.String(), lastImportRelease+" can still import it"); n != named {
					t.Fatalf("start %d named the release %d times, want %d: %s", start, n, named, log)
				}
				assertHistoryComplete(t, s, tc.ready)
				if got := s.HistoryBackend()["series_hour"].(map[string]any)["state"]; got != state {
					t.Fatalf("start %d: series_hour.state = %v, want %s", start, got, state)
				}
				assertV0155History(t, s, hour, frozen)
				if err := s.MaintainPlainHistory(context.Background(), time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := filepath.WalkDir(filepath.Dir(path), func(file string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.Contains(file, string(filepath.Separator)+"cold"+string(filepath.Separator)) {
					return err
				}
				rel, err := filepath.Rel(cold, file)
				if err != nil {
					return err
				}
				rel = filepath.ToSlash(rel)
				if data, err := os.ReadFile(file); err != nil || string(data) != want[rel] {
					t.Errorf("%s changed: %q, %v", rel, data, err)
				}
				delete(want, rel)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(want) != 0 {
				t.Fatalf("files gone from cold: %v", want)
			}
		})
	}
}

// legacyStateFixture is a state.db from before v0.131: raw polls, ids and the
// energy ledger are in state.db and there is no history.db.
func legacyStateFixture(t *testing.T, polls int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO ts_drivers(id,name) VALUES(7,'meter'); INSERT INTO ts_metrics(id,name,unit) VALUES(9,'power','W');
 INSERT INTO history_hot(ts_ms,grid_w,json) VALUES(1000,42,'{}');
 INSERT INTO energy_ledger_entries VALUES(1,'site','import',3600000,3600000,12.5,'hardware_counter','measured','counter',1,3600000);
 DELETE FROM config WHERE key LIKE 'history_%'`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= polls; i++ {
		if _, err := s.db.Exec(`INSERT INTO ts_samples(driver_id,metric_id,ts_ms,value) VALUES (7,9,?,?)`, i, float64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(historyDatabasePath(path)); err != nil {
		t.Fatal(err)
	}
	return path
}

// The chart snapshots, ids and energy ledger move to history.db as before.
// Raw polls stay in state.db for a release that can import them.
func TestStateFromBeforeV0131StartsAndKeepsItsPolls(t *testing.T) {
	for _, polls := range []int{0, 5} {
		path := legacyStateFixture(t, polls)
		log := captureLog(t)
		for start := 0; start < 2; start++ {
			log.Reset()
			s, err := OpenForCore(path, "")
			if err != nil {
				t.Fatalf("polls=%d start %d: %v", polls, start, err)
			}
			if named := strings.Contains(log.String(), lastImportRelease); named != (polls > 0) {
				t.Fatalf("polls=%d start %d: log = %s", polls, start, log)
			}
			markers := historyMarkers(t, s)
			if markers[historyImported] != (polls == 0) || markers[historySeeded] != (polls > 0) {
				t.Fatalf("polls=%d: markers = %v", polls, markers)
			}
			assertHistoryComplete(t, s, polls == 0)
			var kept int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM ts_samples`).Scan(&kept); err != nil || kept != polls {
				t.Fatalf("state.db kept %d of %d polls: %v", kept, polls, err)
			}
			if got, err := s.LoadHistory(1000, 1000, 0); err != nil || len(got) != 1 || got[0].GridW != 42 {
				t.Fatalf("chart snapshot lost: %+v, %v", got, err)
			}
			var id int64
			var wh float64
			if err := s.history.QueryRow(`SELECT (SELECT id FROM ts_drivers WHERE name='meter'),(SELECT SUM(energy_wh) FROM energy_ledger_entries)`).Scan(&id, &wh); err != nil || id != 7 || wh != 12.5 {
				t.Fatalf("driver id %d, energy %v: %v", id, wh, err)
			}
			// New readings and backups work while the polls wait.
			if err := s.EnableHistoryAggregation(); err != nil {
				t.Fatal(err)
			}
			if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: time.Now().UnixMilli(), Value: 5}}, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.FlushHistory(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := s.BackupToCompressed(filepath.Join(t.TempDir(), "full.gz")); err != nil {
				t.Fatalf("polls=%d: live backup: %v", polls, err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
		source, err := OpenBackupSource(path)
		if err != nil {
			t.Fatal(err)
		}
		err = source.exportDatabase(context.Background(), filepath.Join(t.TempDir(), "export.db"))
		source.Close()
		if polls == 0 && err != nil {
			t.Fatal(err)
		}
		if polls > 0 && (err == nil || !strings.Contains(err.Error(), lastImportRelease)) {
			t.Fatalf("offline backup left out the polls without saying so: %v", err)
		}
	}
}

// A start that stops between the copy and the binding finishes its own work.
func TestFirstBindingResumesAfterInterruptedSave(t *testing.T) {
	for _, polls := range []int{0, 5} {
		path := legacyStateFixture(t, polls)
		cfg, err := openRaw(path)
		if err != nil {
			t.Fatal(err)
		}
		defer cfg.Close()
		if _, err := cfg.Exec(`CREATE TRIGGER interrupt_binding BEFORE INSERT ON config
 WHEN NEW.key='history_sqlite_generation' BEGIN SELECT RAISE(ABORT,'interrupted binding'); END`); err != nil {
			t.Fatal(err)
		}
		if s, err := OpenForCore(path, ""); err == nil || !strings.Contains(err.Error(), "interrupted binding") {
			if s != nil {
				s.Close()
			}
			t.Fatal("binding was not interrupted", err)
		}
		if _, err := cfg.Exec(`DROP TRIGGER interrupt_binding`); err != nil {
			t.Fatal(err)
		}
		s, err := OpenForCore(path, "")
		if err != nil {
			t.Fatalf("restart must finish its own binding: %v", err)
		}
		defer s.Close()
		if got, err := s.LoadHistory(1000, 1000, 0); err != nil || len(got) != 1 {
			t.Fatalf("restart lost or repeated history: %+v, %v", got, err)
		}
		active, _ := s.historyConfig("history_sqlite_generation")
		pending, _ := s.historyConfig("history_sqlite_pending_generation")
		if active == "" || pending != "" || !historyMarkers(t, s)["generation:"+active] {
			t.Fatalf("binding not finished: active=%q pending=%q markers=%v", active, pending, historyMarkers(t, s))
		}
	}
}

// A full backup is one SQLite file. Its first start copies every history
// table into a new history.db, raw rows from older releases included.
func TestRestoredBackupKeepsItsHistory(t *testing.T) {
	for _, raw := range []bool{false, true} {
		path, hour, frozen := v0155Store(t)
		s, err := OpenForCore(path, "")
		if err != nil {
			t.Fatal(err)
		}
		if raw {
			// v0.131 to v0.154 kept raw rows in history.db.
			if err := s.RecordSamples([]Sample{{Driver: "meter", Metric: "soc", TsMs: 1000, Value: 5}}); err != nil {
				t.Fatal(err)
			}
		}
		backup := filepath.Join(t.TempDir(), "full.gz")
		if err := s.BackupToCompressed(backup); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		restored := filepath.Join(t.TempDir(), "state.db")
		gunzip(t, backup, restored)
		for start := 0; start < 2; start++ {
			s, err = OpenForCore(restored, filepath.Join(filepath.Dir(restored), "cold"))
			if err != nil {
				t.Fatal(err)
			}
			assertHistoryComplete(t, s, !raw)
			assertV0155History(t, s, hour, frozen)
			if !historyMarkers(t, s)[historyImported] {
				t.Fatal("a restored history is not marked as whole")
			}
			if got, err := s.LoadSeries("meter", "soc", 0, 2000, 0); err != nil || (len(got) == 1) != raw {
				t.Fatalf("raw=%t: restored raw rows = %+v, %v", raw, got, err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func gunzip(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A history.db that cannot be read, as on a failing card, says nothing of an
// old import. The page must not tell the owner to go back a release for it.
func TestOldHistoryIsUnknownWhileHistoryCannotBeRead(t *testing.T) {
	s := freshStore(t)
	if got := s.seriesHourStatus()["state"]; got == "unknown" {
		t.Fatalf("a fresh store: %v", got)
	}
	if err := s.history.Close(); err != nil {
		t.Fatal(err)
	}
	if got := s.seriesHourStatus()["state"]; got != "unknown" {
		t.Fatalf("history.db cannot be read: %v, want unknown", got)
	}
}
