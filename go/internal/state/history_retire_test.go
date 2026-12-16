package state

import "testing"

// state.db keeps its own history tables: backups fill them, and they seed a
// history.db that is new, lost or damaged.
func TestOpenKeepsTheHistoryTablesInStateDB(t *testing.T) {
	s := freshStore(t)
	for _, table := range historyTables {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s: %d tables, %v", table, n, err)
		}
	}
}
