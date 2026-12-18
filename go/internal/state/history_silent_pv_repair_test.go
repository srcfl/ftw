package state

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// History written before v0.200.2 while the inverter was silent: the meter
// read, PV was missing, and Home use was unknown. After the upgrade those
// minutes show Home use as an estimate and Solar as 0, as new ones do. A
// bucket that exported had PV producing and stays unknown.
func TestOldSilentPVGapsGetHomeUseBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s := openLifetimeStore(t, path)
	base := time.Now().UTC().Truncate(24*time.Hour).Add(-48 * time.Hour).UnixMilli()
	const tick, minute = int64(10000), int64(60000)
	for at := base; at <= base+20*minute; at += tick {
		grid := 800.0
		if at >= base+10*minute {
			grid = -300 // exports: PV is producing after all
		}
		sourceTick(t, s, at, HistorySources{GridW: grid, Missing: MissingPV})
	}
	if err := s.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	historyPath := s.historyPath
	s.Close()
	// What the older writer stored for those minutes.
	db, err := sql.Open("sqlite", historyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE history_quality SET missing=missing|? WHERE kind='source_energy'`, MissingPV|MissingLoad); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM history_migrations WHERE name=?`, silentPVRepairMigration); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s = openLifetimeStore(t, path)
	defer s.Close()
	d, err := s.DailyEnergy(base, base+10*minute)
	if err != nil {
		t.Fatal(err)
	}
	if d.MeasuredValue(MissingLoad, d.LoadWh) == nil || d.MeasuredValue(MissingPV, d.PVWh) == nil || d.Missing&EstimatedLoad == 0 {
		t.Fatalf("silent minutes: Home use %v, Solar %v, quality %s; want a known estimate", d.MeasuredValue(MissingLoad, d.LoadWh), d.MeasuredValue(MissingPV, d.PVWh), d.Missing.Quality())
	}
	near(t, "Home use Wh", d.LoadWh, 800*10.0/60)
	d, err = s.DailyEnergy(base+10*minute, base+20*minute)
	if err != nil {
		t.Fatal(err)
	}
	if d.Missing&MissingLoad == 0 {
		t.Fatal("minutes that exported got Home use")
	}
	intervals, _, err := s.HouseholdIntervals(context.Background(), base, base+20*minute, 5*minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(intervals) != 0 {
		t.Fatalf("training received %d repaired intervals", len(intervals))
	}
}
