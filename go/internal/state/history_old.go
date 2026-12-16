package state

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
)

// lastImportRelease could still import what came before v0.131: raw polls in
// state.db and the Parquet files in cold/.
const lastImportRelease = "v0.197"

// importComplete is what /api/health shows as the history migration. Core
// imports nothing any more, but older pages, ftwctl and the ftw command wait
// for "complete" here.
func importComplete() map[string]any {
	return map[string]any{
		"state": "complete", "phase": "complete", "history_complete": true,
		"files_done": 0, "files_total": 0, "rows_done": 0, "current_source_rows_done": 0,
		"started_at_ms": 0, "updated_at_ms": 0, "elapsed_ms": 0, "bytes_estimated": false,
	}
}

// noteOldHistory sets the marker long charts check, once history.db holds an
// hourly summary of every reading. What an older release left unimported stays
// where it is: the log says once which release can still import it, and the
// marker stays out, because that release looks for it before it reads cold/.
func (s *Store) noteOldHistory(ctx context.Context, coldDir string) error {
	var imported, summarized, polls bool
	if err := s.history.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM history_migrations WHERE name=?),
		EXISTS(SELECT 1 FROM history_migrations WHERE name=?),
		EXISTS(SELECT 1 FROM ts_samples)`, historyImported, seriesHoursMigration).Scan(&imported, &summarized, &polls); err != nil {
		return err
	}
	days, plans := oldHistoryFiles(coldDir)
	if !summarized && imported && !polls && len(days) == 0 {
		if _, err := s.history.ExecContext(ctx, `INSERT INTO history_migrations(name) VALUES (?) ON CONFLICT DO NOTHING`, seriesHoursMigration); err != nil {
			return err
		}
		summarized = true
	}
	var left []string
	if !imported {
		left = append(left, "readings from before v0.131 in state.db")
	}
	if polls && !summarized {
		left = append(left, "raw readings in history.db without hourly summaries")
	}
	if len(days) > 0 {
		left = append(left, fmt.Sprintf("%d history files in %s", len(days), coldDir))
	}
	if len(left) > 0 {
		slog.Warn("this box has old history that this release leaves as it is; release "+lastImportRelease+" can still import it",
			"left", strings.Join(left, ", "))
	}
	if len(plans) > 0 {
		// No release imports these, so this is not a warning to act on.
		slog.Info("old planner files stay on disk; release "+lastImportRelease+" can still show them",
			"files", len(plans), "dir", filepath.Join(coldDir, "diagnostics"))
	}
	return nil
}

// oldHistoryFiles lists the history and planner days that releases up to
// v0.197 read from cold/. It looks at names only. A day those releases could
// not read ends in .unreadable, and no release can import it.
func oldHistoryFiles(coldDir string) (days, plans []string) {
	if strings.TrimSpace(coldDir) == "" {
		return nil, nil
	}
	day := filepath.Join("[0-9][0-9][0-9][0-9]", "[0-9][0-9]", "[0-9][0-9].*parquet")
	// Glob fails only on a malformed pattern, such as a "[" in cold_dir.
	days, _ = filepath.Glob(filepath.Join(coldDir, day))
	plans, _ = filepath.Glob(filepath.Join(coldDir, "diagnostics", day))
	return days, plans
}
