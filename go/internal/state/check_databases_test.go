package state

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func checksByName(checks []DatabaseCheck) map[string]DatabaseCheck {
	out := map[string]DatabaseCheck{}
	for _, c := range checks {
		out[c.Name] = c
	}
	return out
}

func TestCheckDatabasesReadsEveryOpenDatabase(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.OpenForecastLongArchive(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := checksByName(st.CheckDatabases(context.Background()))
	for _, name := range []string{"state.db", "history.db", "cache.db", "forecast-archive.db"} {
		c, ok := got[name]
		if !ok || c.Damage != "" || c.Err != nil {
			t.Errorf("%s: checked %v, %+v", name, ok, c)
		}
	}
}

// Nothing at boot reads all of history.db, so damage in it was first seen
// when a chart or the roll-up hit the page.
func TestCheckDatabasesFindsDamageInHistory(t *testing.T) {
	dir := t.TempDir()
	statePath, historyPath := filepath.Join(dir, "state.db"), filepath.Join(dir, "history.db")
	writePopulated(t, statePath, 20)
	writePopulated(t, historyPath, 400)
	corruptAt(t, historyPath, 5*4096)
	db, err := openRaw(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	history, err := openRaw(historyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer history.Close()
	writeCleanMarker(statePath)
	s := &Store{db: db, history: history, mainDBPath: statePath, historyPath: historyPath}

	got := checksByName(s.CheckDatabases(context.Background()))
	if got["history.db"].Damage == "" || got["history.db"].Err != nil {
		t.Errorf("history.db: %+v, want damage", got["history.db"])
	}
	if got["state.db"].Damage != "" || !markerPresent(statePath) {
		t.Errorf("state.db: %+v, marker %v", got["state.db"], markerPresent(statePath))
	}
}

// ts_buckets is read in pieces, not by quick_check. Every piece of it, and
// of its index, must still be read.
func TestEveryPageOfTheBucketsIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range historySchema {
		if strings.Contains(statement, "ts_buckets") || strings.Contains(statement, "idx_bucket_age") {
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, resolution := range []int64{10_000, 60_000, 3_600_000} {
		if _, err := db.Exec(`WITH RECURSIVE i(x) AS (SELECT 0 UNION ALL SELECT x+1 FROM i WHERE x<999)
 INSERT INTO ts_buckets SELECT m.x%3,m.x,1700000000000+i.x*?1,?1,0,0,1,1,1,1,1,X'' FROM i,(SELECT x FROM i WHERE x<7) m`, resolution); err != nil {
			t.Fatal(err)
		}
	}
	at := bucketPlace{}
	if err := readBuckets(context.Background(), db, &at); err != nil || at != (bucketPlace{}) {
		t.Fatalf("sound: %v, ended at %+v", err, at)
	}
	// Cut short again and again, it goes on until all is read.
	runs := 0
	for patience := time.Millisecond; ; runs++ {
		before := at
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		err := readBuckets(ctx, db, &at)
		cancel()
		if err == nil {
			break
		}
		if at == before {
			patience *= 2
		}
	}
	if runs == 0 || at != (bucketPlace{}) {
		t.Errorf("%d runs cut short, ended at %+v", runs, at)
	}
	// A leaf in the middle of the table, and one of the index.
	pages := map[string]int64{}
	for _, name := range []string{"ts_buckets", "idx_bucket_age"} {
		var page int64
		if err := db.QueryRow(`SELECT pageno FROM dbstat WHERE name=? AND pagetype='leaf' ORDER BY path LIMIT 1 OFFSET 20`, name).Scan(&page); err != nil {
			t.Fatal(err)
		}
		pages[name] = page
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	sound, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, page := range pages {
		damaged := bytes.Clone(sound)
		copy(damaged[(page-1)*4096:page*4096], bytes.Repeat([]byte("other file's text "), 300))
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		db, err := openRaw(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := checkByTable(context.Background(), "history.db", db, &bucketPlace{}); got.Damage == "" {
			t.Errorf("page %d of %s holds other data and was not found: %+v", page, name, got)
		}
		db.Close()
	}
}

func TestDamageIsNotABusyOrClosedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	writePopulated(t, path, 5)
	db, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if got := checkByTable(context.Background(), "history.db", db, &bucketPlace{}); got.Damage != "" || got.Err == nil {
		t.Errorf("closed: %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	db, err = openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := checkByTable(ctx, "history.db", db, &bucketPlace{}); got.Damage != "" || !errors.Is(got.Err, context.Canceled) {
		t.Errorf("stopped: %+v", got)
	}
}

// A history too large for the night is not a damaged one, and the owner reads
// that it was not read to the end.
func TestACheckThatRunsOutOfTimeSaysSo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	writePopulated(t, path, 5)
	db, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer func(d time.Duration) { databaseCheckLimit = d }(databaseCheckLimit)
	databaseCheckLimit = maintenancePause / 2
	if _, err := db.Exec(`CREATE TABLE second(x)`); err != nil {
		t.Fatal(err)
	}
	got := checkByTable(context.Background(), "history.db", db, &bucketPlace{})
	if got.Damage != "" || !errors.Is(got.Err, errCheckGoesOn) {
		t.Errorf("%+v", got)
	}
}

func TestFirstFindingDropsTheHeading(t *testing.T) {
	got := firstFinding("*** in database main ***\nTree 5 page 12: btreeInitPage() returns error code 11\nTree 5 page 13: x")
	if got != "Tree 5 page 12: btreeInitPage() returns error code 11" {
		t.Errorf("%q", got)
	}
}

// A card that refuses a write stops a check, but it is no proof that the file
// is damaged. A read that fails is.
func TestCheckTellsAFailedWriteFromDamage(t *testing.T) {
	for code, damage := range map[int]bool{
		10:   true,  // SQLITE_IOERR
		266:  true,  // SQLITE_IOERR_READ
		522:  true,  // SQLITE_IOERR_SHORT_READ
		778:  false, // SQLITE_IOERR_WRITE
		1034: false, // SQLITE_IOERR_FSYNC
		4618: false, // SQLITE_IOERR_SHMOPEN
		4874: false, // SQLITE_IOERR_SHMSIZE
		3850: false, // SQLITE_IOERR_LOCK
	} {
		if readFailed(code) != damage {
			t.Errorf("code %d: damage %v, want %v", code, !damage, damage)
		}
	}
}
