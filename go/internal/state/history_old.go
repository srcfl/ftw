package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// lastImportRelease could still import what came before v0.131: raw polls in
// state.db and the Parquet files in cold/.
const lastImportRelease = "v0.198"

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
// where it is: the log says once which release can still import it, and
// seriesHourStatus shows it. The marker stays out as long as readings or
// sample days wait, because that release looks for it before it reads them.
func (s *Store) noteOldHistory(ctx context.Context, coldDir string) error {
	var imported, summarized, polls bool
	if err := s.history.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM history_migrations WHERE name=?),
		EXISTS(SELECT 1 FROM history_migrations WHERE name=?),
		EXISTS(SELECT 1 FROM ts_samples)`, historyImported, seriesHoursMigration).Scan(&imported, &summarized, &polls); err != nil {
		return err
	}
	old := findOldHistory(coldDir)
	var days []string
	// That release read every sample day before it set the marker, and reads
	// none after. A day still there is imported, or could not be read.
	if !summarized {
		var err error
		if days, err = s.unimportedSampleDays(ctx, old.samples); err != nil {
			return err
		}
	}
	buckets, err := s.unimportedBucketDays(ctx, old.buckets)
	if err != nil {
		return err
	}
	days = append(days, buckets...)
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
		left = append(left, fmt.Sprintf("history files in %s: %d", coldDir, len(days)))
	}
	s.oldHistoryLeft = len(left) > 0
	if s.oldHistoryLeft {
		slog.Warn("this box has old history that this release leaves as it is; release "+lastImportRelease+" can still import it",
			"left", strings.Join(left, ", "))
	}
	if len(old.plans) > 0 {
		// No release imports these, so this is not a warning to act on.
		slog.Info("old planner files stay on disk; release "+lastImportRelease+" can still show them",
			"files", len(old.plans), "dir", filepath.Join(coldDir, "diagnostics"))
	}
	return nil
}

type oldHistory struct {
	samples []string // a day of raw readings, DD.parquet
	buckets []string // a day of summaries, DD.buckets.parquet or its legacy copy
	plans   []string // planner days; no release imports them
}

// findOldHistory lists by name what releases up to v0.198 read from cold/.
func findOldHistory(coldDir string) (old oldHistory) {
	if strings.TrimSpace(coldDir) == "" {
		return old
	}
	month := filepath.Join("[0-9][0-9][0-9][0-9]", "[0-9][0-9]")
	list := func(dir, name string) []string {
		// Glob fails only on a malformed pattern, such as a "[" in cold_dir.
		paths, _ := filepath.Glob(filepath.Join(dir, month, name))
		return paths
	}
	old.samples = list(coldDir, "[0-9][0-9].parquet")
	old.buckets = append(list(coldDir, "[0-9][0-9].buckets.parquet"), list(coldDir, "[0-9][0-9].legacy-buckets.parquet")...)
	old.plans = list(filepath.Join(coldDir, "diagnostics"), "[0-9][0-9].*parquet")
	return old
}

// unimportedSampleDays leaves out the days with a receipt in ts_archive_days,
// and files no release can read. A receipt holds the hash of the file it was
// written for. The hashes are read only when every day has a receipt, so a box
// with days left does not read all of its files at every start.
func (s *Store) unimportedSampleDays(ctx context.Context, paths []string) (left []string, err error) {
	receipts := map[string]string{}
	for _, path := range paths {
		day := filepath.Base(filepath.Dir(filepath.Dir(path))) + "/" + filepath.Base(filepath.Dir(path)) + "/" + filepath.Base(path)
		var receipt string
		err := s.history.QueryRowContext(ctx, `SELECT sha256 FROM ts_archive_days WHERE path=?`, day).Scan(&receipt)
		switch {
		case err == nil:
			receipts[path] = receipt
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		case looksLikeParquet(path):
			left = append(left, path)
		}
	}
	if len(left) > 0 {
		return left, nil
	}
	for path, receipt := range receipts {
		if fileSHA256(path) != receipt && looksLikeParquet(path) {
			left = append(left, path)
		}
	}
	return left, nil
}

// unimportedBucketDays leaves out the days whose hash is in a receipt, files
// no release can read, and a legacy copy that stands beside its original:
// v0.198 imports only the original then.
func (s *Store) unimportedBucketDays(ctx context.Context, paths []string) (left []string, err error) {
	if len(paths) == 0 {
		return nil, nil
	}
	const receipt = "plain-archive:"
	var receipts bool
	if err := s.history.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM history_migrations WHERE name LIKE ?)`, receipt+"%").Scan(&receipts); err != nil {
		return nil, err
	}
	for _, path := range paths {
		if original, legacy := strings.CutSuffix(path, ".legacy-buckets.parquet"); legacy {
			original += ".buckets.parquet"
			if fileExists(original) || fileExists(original+".unreadable") {
				continue
			}
		}
		if !looksLikeParquet(path) {
			continue
		}
		var imported bool
		if receipts {
			if err := s.history.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM history_migrations WHERE name=?)`, receipt+fileSHA256(path)).Scan(&imported); err != nil {
				return nil, err
			}
		}
		if !imported {
			left = append(left, path)
		}
	}
	return left, nil
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// looksLikeParquet checks the four bytes a Parquet file starts and ends with.
// No release can read a file without them.
func looksLikeParquet(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head, tail [4]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return false
	}
	if _, err := f.Seek(-int64(len(tail)), io.SeekEnd); err != nil {
		return false
	}
	if _, err := io.ReadFull(f, tail[:]); err != nil {
		return false
	}
	return string(head[:]) == "PAR1" && string(tail[:]) == "PAR1"
}

// fileSHA256 is empty for a file that cannot be read.
func fileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
