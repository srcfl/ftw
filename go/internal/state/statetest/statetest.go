// Package statetest makes state.db fail on purpose, so tests in other
// packages need no SQL of their own.
package statetest

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

// RefuseConfigWrites makes every write of one config key in the state.db at
// path fail, as a full disk could.
func RefuseConfigWrites(t testing.TB, path, key string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, event := range []string{"INSERT", "UPDATE"} {
		if _, err := db.Exec(`CREATE TRIGGER refuse_config_` + event + ` BEFORE ` + event +
			` ON config WHEN NEW.key='` + key + `' BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
			t.Fatal(err)
		}
	}
}
