package state

import (
	"context"
	"database/sql"
)

const silentPVRepairMigration = "source-energy-silent-pv-v1"

// repairSilentPVGaps gives Home use back to source history that releases
// before v0.200.2 left unknown while a PV source was silent, such as an
// inverter under snow after a restart. The site meter read through those
// minutes and only PV was missing, which was stored as 0 Wh. They now get
// what the writer gives them today: PV as 0 W and Home use as a marked
// estimate, which training leaves out. A bucket that exported, or whose
// balance would make the household feed the site, had PV producing and stays
// unknown, as does any other missing flow. It runs once.
func (s *Store) repairSilentPVGaps(ctx context.Context) error {
	tx, err := s.history.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM history_migrations WHERE name=?)`, silentPVRepairMigration).Scan(&done); err != nil || done {
		return err
	}
	silent := MissingPV | MissingLoad
	other := MissingGrid | MissingBattery | MissingEV | MissingV2X | BalanceMismatch
	const repairable = `kind='source_energy' AND missing&?=? AND missing&?=0 AND EXISTS(SELECT 1 FROM history_source_energy e
 WHERE e.start_ms=history_quality.start_ms AND e.resolution_ms=history_quality.resolution_ms AND e.export_wh<=0
 AND e.import_wh-e.export_wh+e.pv_wh-e.bat_charge_wh+e.bat_discharge_wh-e.ev_wh>=0)`
	var first sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MIN(start_ms) FROM history_quality WHERE `+repairable, silent, silent, other).Scan(&first); err != nil {
		return err
	}
	if first.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE history_quality SET missing=(missing&~?)|? WHERE `+repairable, silent, EstimatedLoad, silent, silent, other); err != nil {
			return err
		}
		// Day keys are local dates; a day of margin covers any time zone.
		for _, table := range []string{"energy_daily_partial", "history_daily_quality"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE day>=date(?/1000,'unixepoch','-1 day')`, first.Int64); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO history_migrations(name) VALUES(?)`, silentPVRepairMigration); err != nil {
		return err
	}
	return tx.Commit()
}
