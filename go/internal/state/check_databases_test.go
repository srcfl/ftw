package state

import (
	"context"
	"errors"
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

func TestDamageIsNotABusyOrClosedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	writePopulated(t, path, 5)
	db, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if got := checkByTable(context.Background(), "history.db", db); got.Damage != "" || got.Err == nil {
		t.Errorf("closed: %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	db, err = openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := checkByTable(ctx, "history.db", db); got.Damage != "" || !errors.Is(got.Err, context.Canceled) {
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
	got := checkByTable(context.Background(), "history.db", db)
	if got.Damage != "" || got.Err == nil || !strings.Contains(got.Err.Error(), "stopped after") {
		t.Errorf("%+v", got)
	}
}

func TestFirstFindingDropsTheHeading(t *testing.T) {
	got := firstFinding("*** in database main ***\nTree 5 page 12: btreeInitPage() returns error code 11\nTree 5 page 13: x")
	if got != "Tree 5 page 12: btreeInitPage() returns error code 11" {
		t.Errorf("%q", got)
	}
}
