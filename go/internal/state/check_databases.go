package state

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

// databaseCheckLimit ends the check of one database for this time. A history
// of 10 GB takes an SD card hours. A test may shorten it.
var databaseCheckLimit = time.Hour

var errCheckGoesOn = errors.New("too large for one run; the next one goes on from here")

// DatabaseCheck is what CheckDatabases found in one database.
type DatabaseCheck struct {
	// Name is the file's name, such as history.db.
	Name string
	// Damage says what is wrong, and is empty for a sound database.
	Damage string
	// Err is why the check could not finish. It is no proof of damage.
	Err error
}

// CheckDatabases runs quick_check on every open database while Core serves.
// Boot skips the check of state.db once the file was good (see openChecked),
// and nothing at boot reads all of history.db, so this is what finds damage
// that came later, such as a worn SD card. Nothing here repairs a file; for
// state.db it arms the full check and heal of the next boot.
//
// StopHistory ends it early.
func (s *Store) CheckDatabases(ctx context.Context) []DatabaseCheck {
	if s == nil || s.db == nil {
		return nil
	}
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.healMu.Lock()
	if s.verifyStopped {
		s.healMu.Unlock()
		return nil
	}
	s.verifyCancel = cancel
	s.verifyWG.Add(1)
	s.healMu.Unlock()
	defer s.verifyWG.Done()

	out := []DatabaseCheck{s.verifyOnce(ctx)}
	if s.history != nil {
		out = append(out, checkByTable(ctx, filepath.Base(s.historyPath), s.history, &s.bucketsRead))
	}
	if s.cache != nil {
		out = append(out, checkByTable(ctx, "cache.db", s.cache, nil))
	}
	if arch := s.openedForecastLongArchive(); arch != nil {
		out = append(out, checkByTable(ctx, filepath.Base(arch.path), arch.db, nil))
	}
	return out
}

// verifyOnce runs quick_check on state.db and, on failure, arms a heal for
// the next boot. A ctx cancellation (Close interrupting the scan on shutdown)
// is NOT a failure — the check simply didn't finish, so we leave the DB's
// clean status untouched.
func (s *Store) verifyOnce(ctx context.Context) DatabaseCheck {
	out := DatabaseCheck{Name: filepath.Base(s.mainDBPath)}
	t0 := time.Now()
	found, err := quickCheckFinding(ctx, s.db, "PRAGMA quick_check")
	if err == nil && found == "" {
		slog.Info("state: background integrity check passed",
			"elapsed", time.Since(t0).Round(time.Millisecond))
		return out
	}
	if ctx.Err() != nil {
		slog.Info("state: background integrity check aborted (shutdown)",
			"elapsed", time.Since(t0).Round(time.Millisecond))
		out.Err = ctx.Err()
		return out
	}
	// A malformed image surfaces as an error rather than an "ok != 'ok'" row, so
	// treat ANY non-clean result as corruption: arm a heal for the next boot
	// (don't leave a clean marker). The next boot's openChecked runs the full
	// check and restores from snapshot if the damage is real; a transient error
	// just costs one slower boot.
	slog.Error("state: BACKGROUND INTEGRITY CHECK FAILED — state.db is not clean; "+
		"it will be checked and healed from snapshot on the next restart", "found", found, "err", err)
	s.healMu.Lock()
	s.corrupt = true
	s.healMu.Unlock()
	if s.mainDBPath != "" {
		_ = os.Remove(cleanMarkerPath(s.mainDBPath))
	}
	out.Damage, out.Err = damageOf(found, err)
	return out
}

// checkByTable runs quick_check one table at a time with a pause between, so
// that no read stays open long and the WAL can start over behind it. A check
// of a table covers its rows and indexes; only the list of free pages is left
// out. ts_buckets comes last and goes on from bucketsRead.
//
// After databaseCheckLimit it stops and says so.
func checkByTable(parent context.Context, name string, db *sql.DB, bucketsRead *bucketPlace) DatabaseCheck {
	out := DatabaseCheck{Name: name}
	ctx, cancel := context.WithTimeout(parent, databaseCheckLimit)
	defer cancel()
	tables, err := storedTables(ctx, db)
	if err != nil {
		out.Damage, out.Err = damageOf("", err)
		return out
	}
	for read, table := range tables {
		var found string
		if table == "ts_buckets" {
			err = readBuckets(ctx, db, bucketsRead)
		} else {
			found, err = quickCheckFinding(ctx, db, `PRAGMA quick_check("`+strings.ReplaceAll(table, `"`, `""`)+`")`)
		}
		if err == nil && found == "" && read < len(tables)-1 {
			err = pauseMaintenance(ctx)
		}
		switch {
		case err == nil && found == "":
			continue
		case found == "" && ctx.Err() != nil && parent.Err() == nil:
			out.Err = errCheckGoesOn
		default:
			out.Damage, out.Err = damageOf(found, err)
		}
		return out
	}
	return out
}

// bucketPlace is how far readBuckets came: the last series it read, and then
// where in the index it goes on.
type bucketPlace struct {
	driver, metric    int64
	seriesDone        bool
	resolution, start int64
}

// readBuckets reads every page of ts_buckets and its index in short pieces. The
// table holds nearly all of a history.db that may be 10 GB, and while one
// quick_check of it ran, the WAL grew by 15 MB a minute behind that single
// read. A page that holds other data is no page of a b-tree, so the piece
// that meets it ends with SQLITE_CORRUPT.
//
// It goes on from at, and starts over once it has read all.
func readBuckets(ctx context.Context, db *sql.DB, at *bucketPlace) error {
	piece := func(query string, args ...any) error {
		start := time.Now()
		var rows int64
		var sum float64
		if err := db.QueryRowContext(ctx, query, args...).Scan(&rows, &sum); err != nil {
			return err
		}
		return restAsLong(ctx, time.Since(start))
	}
	for !at.seriesDone {
		// No series has the number 0.
		next := *at
		err := db.QueryRowContext(ctx, `SELECT driver_id,metric_id FROM ts_buckets
 WHERE (driver_id,metric_id)>(?,?) ORDER BY driver_id,metric_id LIMIT 1`, at.driver, at.metric).Scan(&next.driver, &next.metric)
		if errors.Is(err, sql.ErrNoRows) {
			at.seriesDone = true
			break
		}
		if err == nil {
			err = piece(`SELECT count(*),total(n) FROM ts_buckets WHERE driver_id=? AND metric_id=?`, next.driver, next.metric)
		}
		if err != nil {
			return err
		}
		*at = next
	}
	for {
		next := *at
		err := db.QueryRowContext(ctx, `SELECT resolution_ms,start_ms FROM ts_buckets INDEXED BY idx_bucket_age
 WHERE (resolution_ms,start_ms)>=(?,?) ORDER BY resolution_ms,start_ms LIMIT 1`, at.resolution, at.start).Scan(&next.resolution, &next.start)
		if errors.Is(err, sql.ErrNoRows) {
			*at = bucketPlace{}
			return nil
		}
		end := next.start + 360*max(next.resolution, 1) // an hour of 10-second buckets
		if err == nil {
			err = piece(`SELECT count(*),0 FROM ts_buckets INDEXED BY idx_bucket_age
 WHERE resolution_ms=? AND start_ms>=? AND start_ms<?`, next.resolution, next.start, end)
		}
		if err != nil {
			return err
		}
		next.start = end
		*at = next
	}
}

// restAsLong leaves the disk to others for as long as it was used.
func restAsLong(ctx context.Context, worked time.Duration) error {
	timer := time.NewTimer(worked)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func storedTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND rootpage>0 ORDER BY name='ts_buckets',rootpage`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// damageOf sorts a check's outcome into damage and a check that could not
// finish. A busy or closed database says nothing about the file; a malformed
// one or a failed read does. A card that refuses a write, such as the one of
// the shared-memory file a reader needs (SQLITE_IOERR_SHMOPEN, 4618), stops
// the check but says nothing of what the file holds.
func damageOf(found string, err error) (string, error) {
	if found != "" {
		return firstFinding(found), nil
	}
	var e *sqlite.Error
	if sqliteCorrupt(err) || (errors.As(err, &e) && readFailed(e.Code())) {
		return err.Error(), nil
	}
	return "", err
}

// readFailed reports a SQLite I/O error of a read: SQLITE_IOERR itself, and
// its READ and SHORT_READ forms.
func readFailed(code int) bool {
	switch code {
	case 10, 10 | 1<<8, 10 | 2<<8:
		return true
	}
	return false
}

// firstFinding drops SQLite's "*** in database main ***" heading and keeps
// one line.
func firstFinding(found string) string {
	for _, line := range strings.Split(found, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "***") {
			return line
		}
	}
	return strings.TrimSpace(found)
}
