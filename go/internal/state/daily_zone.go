package state

import (
	"context"
	"database/sql"
)

// dailyZonePrefix marks, in history_migrations, the household zone the cached
// local-day energy was computed on.
const dailyZonePrefix = "daily-zone:"

// KeepDailyZone ties the cached local-day energy to the household zone.
//
// Day keys are dates on the household clock, so a day cached on another clock
// covers other hours. A new zone clears the cache, and each day is computed
// again from the UTC buckets on its next read; cleared reports that. The
// first call on a box records the zone and keeps the rows, which were cached
// on the clock it already runs on.
func (s *Store) KeepDailyZone(ctx context.Context, zone string) (cleared bool, err error) {
	s.historyWriteMu.Lock()
	defer s.historyWriteMu.Unlock()
	err = s.changeHistory(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT name FROM history_migrations WHERE name LIKE ?`, dailyZonePrefix+"%")
		if err != nil {
			return err
		}
		defer rows.Close()
		var marks []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			marks = append(marks, name)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		want := dailyZonePrefix + zone
		if len(marks) == 1 && marks[0] == want {
			return nil
		}
		cleared = len(marks) > 0
		if cleared {
			for _, table := range []string{"energy_daily_partial", "history_daily_quality"} {
				if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM history_migrations WHERE name LIKE ?`, dailyZonePrefix+"%"); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO history_migrations(name) VALUES(?)`, want)
		return err
	})
	return cleared && err == nil, err
}
