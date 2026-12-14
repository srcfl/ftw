package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

// databaseCheckLimit ends the check of one database. A history of many
// gigabytes on an SD card must not keep a read open, and the WAL growing
// behind it, through the morning. A test may shorten it.
var databaseCheckLimit = time.Hour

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
		out = append(out, checkByTable(ctx, filepath.Base(s.historyPath), s.history))
	}
	if s.cache != nil {
		out = append(out, checkByTable(ctx, "cache.db", s.cache))
	}
	if arch := s.openedForecastLongArchive(); arch != nil {
		out = append(out, checkByTable(ctx, filepath.Base(arch.path), arch.db))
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

// checkByTable runs quick_check one table at a time with a pause between.
// One check of a whole history.db holds a read transaction for minutes on an
// SD card, and the WAL grows behind it for as long. A check of a table covers
// its rows and indexes; only the list of free pages is left out.
//
// After databaseCheckLimit it stops and says how far it came.
func checkByTable(parent context.Context, name string, db *sql.DB) DatabaseCheck {
	out := DatabaseCheck{Name: name}
	ctx, cancel := context.WithTimeout(parent, databaseCheckLimit)
	defer cancel()
	tables, err := storedTables(ctx, db)
	if err != nil {
		out.Damage, out.Err = damageOf("", err)
		return out
	}
	for read, table := range tables {
		found, err := quickCheckFinding(ctx, db, `PRAGMA quick_check("`+strings.ReplaceAll(table, `"`, `""`)+`")`)
		if err == nil && found == "" && read < len(tables)-1 {
			err = pauseMaintenance(ctx)
		}
		switch {
		case err == nil && found == "":
			continue
		case found == "" && ctx.Err() != nil && parent.Err() == nil:
			out.Err = fmt.Errorf("stopped after %s at table %d of %d", databaseCheckLimit, read+1, len(tables))
		default:
			out.Damage, out.Err = damageOf(found, err)
		}
		return out
	}
	return out
}

func storedTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND rootpage>0 ORDER BY rootpage`)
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
// one or a failed read does.
func damageOf(found string, err error) (string, error) {
	if found != "" {
		return firstFinding(found), nil
	}
	var e *sqlite.Error
	if sqliteCorrupt(err) || (errors.As(err, &e) && e.Code()&0xff == 10) { // SQLITE_IOERR
		return err.Error(), nil
	}
	return "", err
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
