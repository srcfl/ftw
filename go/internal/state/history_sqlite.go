package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"modernc.org/sqlite"
)

const HistoryFilename = "history.db"

var historyTables = []string{
	"history_hot", "history_warm", "history_cold", "ts_drivers", "ts_metrics", "ts_samples",
	"energy_daily", "energy_ledger_meta", "energy_assets", "energy_ledger_entries", "energy_ledger_cursors",
}
var sqliteHistoryBaseTables = append(append([]string{}, historyTables...), "ts_series_hour", "ts_archive_days", "ts_buckets", "ts_bucket_days", "ts_legacy_bucket_days", "ts_aggregate_hours", "ts_latest", "history_dashboard", "history_site_energy", "history_site_cursor")
var historyQualityTables = []string{"history_quality", "history_daily_quality", "history_dashboard_partial", "history_site_energy_partial", "history_partial_cursor", "energy_daily_partial"}
var sqliteHistoryTables = append(append(append([]string{}, sqliteHistoryBaseTables...), historyQualityTables...), "history_load_estimates", "history_load_estimate_pending", sourceEnergyTable, "history_source_cursor", "history_source_periods")

func ensureHistorySchema(exec func(string) error) error {
	for _, stmt := range historySchema {
		if err := exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

var errHistoryMissing = errors.New("primary SQLite history is missing")

// historyDamage marks a history.db that SQLite cannot read.
type historyDamage struct{ err error }

func (e *historyDamage) Error() string { return e.err.Error() }
func (e *historyDamage) Unwrap() error { return e.err }

// openHistory heals a damaged, empty or missing history.db instead of refusing
// to start: history holds charts and the ledger, never control state. The old
// files move aside as .corrupt-<ms>, a fresh file binds a new generation and
// /api/health reports the loss. A readable file with another generation is
// still refused, because that is a wrong file from a restore.
func (s *Store) openHistory() error {
	err := s.openHistoryOnce()
	var damage *historyDamage
	detail := "history.db was missing — started an empty history (charts and energy totals lost)"
	switch {
	case errors.As(err, &damage):
		detail = "history.db was damaged — moved aside and started an empty history (charts and energy totals lost)"
	case !errors.Is(err, errHistoryMissing):
		return err
	}
	nowMs := time.Now().UnixMilli()
	beta, _ := s.historyConfig("history_duckdb_generation")
	slog.Error("state: "+detail, "path", s.historyPath, "err", err, "beta_generation", beta)
	if err := quarantine(s.historyPath, nowMs); err != nil {
		return err
	}
	// Both heal paths need a bound SQLite generation, so a beta key here
	// belongs to a finished conversion. Left in place, the fresh file would
	// be refused as beta history that still needs conversion.
	if _, err := s.db.Exec(`DELETE FROM config WHERE key IN ('history_sqlite_generation','history_sqlite_pending_generation','history_duckdb_generation')`); err != nil {
		return err
	}
	s.healEvents = append(s.healEvents, HealEvent{Tier: tierHistory, Action: healRebuilt, Detail: detail, AtMs: nowMs})
	return s.openHistoryOnce()
}

// historyCorrupt reports whether err, or a quick_check after it, shows that
// SQLite cannot read the file. Busy, full or read-only errors are not damage.
func historyCorrupt(db *sql.DB, err error) bool {
	if sqliteCorrupt(err) {
		return true
	}
	ok, qerr := quickCheck(db)
	return (qerr == nil && !ok) || sqliteCorrupt(qerr)
}

func sqliteCorrupt(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && (e.Code()&0xff == 11 || e.Code()&0xff == 26) // SQLITE_CORRUPT, SQLITE_NOTADB
}

// Never reopen the frozen tables from before the DuckDB beta as current
// history.
func (s *Store) openHistoryOnce() error {
	s.historyPath = historyDatabasePath(s.mainDBPath)
	active, err := s.historyConfig("history_sqlite_generation")
	if err != nil {
		return err
	}
	beta, err := s.historyConfig("history_duckdb_generation")
	if err != nil {
		return err
	}
	restore, err := s.historyConfig("history_restore_generation")
	if err != nil {
		return err
	}
	pending, err := s.historyConfig("history_sqlite_pending_generation")
	if err != nil {
		return err
	}
	if beta != "" && active == "" && restore == "" {
		return errUnconvertedBeta
	}
	if _, err := os.Stat(s.historyPath); errors.Is(err, os.ErrNotExist) && active != "" && restore == "" {
		return errHistoryMissing
	}
	db, err := openDurableHistory(s.historyPath)
	if err != nil {
		return err
	}
	s.history = db
	ok := false
	defer func() {
		if !ok {
			// RetireRawHistory may have swapped in a new handle.
			if s.history != nil && s.history != db {
				s.history.Close()
			}
			db.Close()
			s.history = nil
		}
	}()
	// current is the open history.db handle. After a failed swap it is the
	// closed old one, whose check fails without reporting damage.
	current := func() *sql.DB {
		if s.history != nil {
			return s.history
		}
		return db
	}
	damaged := func(err error) error {
		if err != nil && restore == "" && historyCorrupt(current(), err) {
			return &historyDamage{err}
		}
		return err
	}
	// Steps that also read state.db or other files must not take their
	// error code as proof: only a failed check of history.db itself counts.
	checkedDamage := func(err error) error {
		if err == nil || restore != "" {
			return err
		}
		if ok, qerr := quickCheck(current()); (qerr == nil && !ok) || sqliteCorrupt(qerr) {
			return &historyDamage{err}
		}
		return err
	}
	var sourceTables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('history_source_energy','history_source_cursor','history_source_periods')`).Scan(&sourceTables); err != nil {
		return damaged(err)
	}
	if sourceTables != 0 && sourceTables != 3 {
		return errors.New("incomplete history source tables; restore a verified full backup")
	}
	if err := ensureHistorySchema(func(stmt string) error { _, err := db.Exec(stmt); return err }); err != nil {
		return damaged(fmt.Errorf("history schema: %w", err))
	}
	var generation string
	err = db.QueryRow(`SELECT name FROM history_migrations WHERE name LIKE 'generation:%'`).Scan(&generation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return damaged(err)
	}
	generation = strings.TrimPrefix(generation, "generation:")
	if restore != "" && generation != "" && generation != restore {
		db.Close()
		suffix := ".before-restore-" + uuid.NewString()
		for _, path := range []string{s.historyPath, s.historyPath + "-wal", s.historyPath + "-shm"} {
			if err := os.Rename(path, path+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		s.history = nil
		ok = true
		return s.openHistory()
	}
	if active != "" && restore == "" && generation == "" {
		// No marker of any kind means an empty file, such as a 0-byte
		// history.db after power loss. A wrong file from a restore has one.
		var markers int
		if err := db.QueryRow(`SELECT COUNT(*) FROM history_migrations`).Scan(&markers); err != nil {
			return damaged(err)
		}
		if markers == 0 {
			return &historyDamage{errors.New("history.db has no generation marker")}
		}
	}
	if active != "" && restore == "" && active != generation {
		return errors.New("state and history generations differ; restore a full backup")
	}
	if generation == "" {
		generation = restore
		if generation == "" {
			generation = pending
			if generation == "" {
				generation = uuid.NewString()
			}
			// Persist ownership before the destination can commit its marker.
			// A restart may bind only this generation, never an unrelated file.
			if err := s.SaveConfig("history_sqlite_pending_generation", generation); err != nil {
				return err
			}
		}
		if err := s.migrateSQLiteHistory(context.Background(), generation); err != nil {
			return err
		}
	} else if active == "" && restore == "" && pending != generation {
		return errors.New("unbound SQLite history; complete its migration before starting")
	}
	var complete int
	if err := db.QueryRow(`SELECT COUNT(*) FROM history_migrations WHERE name='sqlite-v1'`).Scan(&complete); err != nil {
		return damaged(err)
	}
	if complete == 0 && s.historyMigration == nil {
		return errors.New("history import is incomplete; start Core to resume")
	}

	if err := s.SaveConfig("history_sqlite_generation", generation); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM config WHERE key IN ('history_restore_generation','history_migration_generation','history_sqlite_pending_generation')`); err != nil {
		return err
	}
	if err := s.ensureEnergyLedgerVersion(); err != nil {
		return damaged(err)
	}
	if err := os.Chmod(s.historyPath, 0600); err != nil {
		return err
	}
	if RetireRawOnOpen {
		if err := s.recoverLegacyCharts(context.Background(), generation); err != nil {
			return checkedDamage(err)
		}
		if err := s.RetireRawHistory(context.Background()); err != nil {
			return checkedDamage(err)
		}
	}
	// A process stop has no continuous sampling proof, even when it was brief.
	// Keep completed energy and quality. Source history may bridge a brief
	// stop only as a marked estimate; the older paths never bridge it.
	if _, err := s.history.Exec(`DELETE FROM history_load_estimate_pending;
 INSERT INTO history_source_cursor VALUES('stopped','1') ON CONFLICT(key) DO UPDATE SET value=excluded.value;
 UPDATE history_partial_cursor SET value=0 WHERE key IN ('last','residual_eligible');
 UPDATE history_site_cursor SET value=0 WHERE key='last'`); err != nil {
		return damaged(err)
	}
	if err := s.refreshSourceDayCache(context.Background()); err != nil {
		return damaged(err)
	}
	ok = true
	return nil
}

func (s *Store) migrateSQLiteHistory(ctx context.Context, generation string) error {
	for _, table := range sqliteHistoryTables {
		if s.historyMigration != nil && table == "ts_samples" {
			continue
		}
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			continue
		}
		if _, err := s.history.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return err
		}
		if err := copyHistoryTable(ctx, s.db, s.history, table); err != nil {
			return err
		}
	}
	marker := "sqlite-v1"
	if s.historyMigration != nil {
		marker = "sqlite-seed-v1"
	}
	_, err := s.history.ExecContext(ctx, `INSERT INTO history_migrations(name) VALUES (?), (?)`, "generation:"+generation, marker)
	return err
}

// Source is frozen or a read snapshot. The destination is not selected until
// every row has passed a type-aware digest comparison. Commits are bounded.
func copyHistoryTable(ctx context.Context, source historyQueryer, dest *sql.DB, table string) error {
	return copyVerifiedTable(ctx, source, dest, table, scanHistoryTable, nil)
}

type historyScanner func(context.Context, historyQueryer, string, func([]any) error) (int64, error)

func copyVerifiedTable(ctx context.Context, source historyQueryer, dest *sql.DB, table string, scan historyScanner, yield func() error) error {
	expected := sha256.New()
	batchBytes := 1 << 20
	if yield != nil {
		batchBytes = 256 << 10
	}
	var tx *sql.Tx
	var stmt *sql.Stmt
	var pending, pendingBytes int
	var copied int64
	defer func() {
		if stmt != nil {
			stmt.Close()
		}
		if tx != nil {
			tx.Rollback()
		}
	}()
	count, err := scan(ctx, source, table, func(values []any) error {
		if tx == nil {
			var err error
			tx, err = dest.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			marks := strings.TrimSuffix(strings.Repeat("?,", len(values)), ",")
			stmt, err = tx.PrepareContext(ctx, `INSERT INTO `+quoteHistoryIdentifier(table)+` VALUES (`+marks+`)`)
			if err != nil {
				return err
			}
		}
		if err := hashHistoryRow(expected, values); err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, values...); err != nil {
			return err
		}
		pending++
		copied++
		pendingBytes += historyRowBytes(values)
		if pending == 1024 || pendingBytes >= batchBytes {
			stmt.Close()
			stmt = nil
			if err := tx.Commit(); err != nil {
				return err
			}
			tx = nil
			reportBackupRows(ctx, BackupPhaseCopying, table, copied)
			pending, pendingBytes = 0, 0
			if yield != nil {
				if err := yield(); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("copy %s: %w", table, withContextErr(ctx, err))
	}
	if tx != nil {
		stmt.Close()
		stmt = nil
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("copy %s: %w", table, withContextErr(ctx, err))
		}
		tx = nil
	}
	actual := sha256.New()
	var checked int64
	got, err := scan(ctx, dest, table, func(v []any) error {
		checked++
		if checked%8192 == 0 {
			reportBackupRows(ctx, "verifying_database", table, checked)
		}
		return hashHistoryRow(actual, v)
	})
	if err != nil {
		return err
	}
	if got != count || fmt.Sprintf("%x", actual.Sum(nil)) != fmt.Sprintf("%x", expected.Sum(nil)) {
		return fmt.Errorf("history verification failed for %s", table)
	}
	return nil
}

// withContextErr puts the context's error in front of err once the context
// has ended. database/sql rolls back a cancelled transaction and closes its
// statements, so the copy can fail with "statement is closed" or "transaction
// has already been committed or rolled back", which hides the deadline.
func withContextErr(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return fmt.Errorf("%w: %w", ctxErr, err)
	}
	return err
}

func appendHistoryRows(conn *sql.Conn, points []HistoryPoint) error {
	stmt, err := conn.PrepareContext(context.Background(), `INSERT OR REPLACE INTO history_hot VALUES (?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, p := range points {
		p, err = normalizeHistoryPoint(p)
		if err != nil {
			return err
		}
		if _, err = stmt.Exec(p.TsMs, p.GridW, p.PVW, p.BatW, p.LoadW, p.BatSoC, p.JSON); err != nil {
			return err
		}
	}
	return nil
}

func historyRowBytes(row []any) int {
	n := 0
	for _, value := range row {
		switch x := value.(type) {
		case string:
			n += len(x)
		case []byte:
			n += len(x)
		default:
			n += 8
		}
	}
	return n
}

func historyFileHash(path string) (string, error) {
	return historyFileHashContext(context.Background(), path)
}
func historyFileHashContext(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// Signed zero carries no energy. SQLite normalizes it too; every other finite
// float keeps its bits. Non-finite values fail the persistence contract.
func historyFloatBits(value float64) uint64 {
	if value == 0 {
		return 0
	}
	return math.Float64bits(value)
}

func (s *Store) HistoryBackend() map[string]any {
	info := map[string]any{"engine": "sqlite", "archive": "sqlite", "file": filepath.Base(s.historyPath), "writer": s.HistoryWriterStatus(), "migration": s.HistoryMigrationStatus(), "series_hour": s.SeriesHourBackfillStatus()}
	info["maintenance"] = s.HistoryMaintenanceStatus()
	s.maintenanceStatusMu.Lock()
	if len(s.coldUnreadable) > 0 {
		info["unreadable_cold_files"] = slices.Clone(s.coldUnreadable)
	}
	s.maintenanceStatusMu.Unlock()
	if s.aggregateHistory.Load() {
		info["policy"] = map[string]any{"id": "sqlite-v1", "recent_resolution_ms": HistoryResolutionMS, "recent_retention_hours": int(plainTenSecondKeep.Hours()), "archive_resolution_ms": ArchiveResolutionMS, "archive_minute_days": int(plainMinuteKeep.Hours() / 24), "older_resolution_ms": HistoryHourResolutionMS, "detailed_retention_days": int(plainHourKeep.Hours() / 24)}
	}
	for key, path := range map[string]string{"file_bytes": s.historyPath, "wal_bytes": s.historyPath + "-wal"} {
		if stat, err := os.Stat(path); err == nil {
			info[key] = stat.Size()
		}
	}
	return info
}

func (s *Store) CheckpointHistory(ctx context.Context) error {
	if s.history == nil {
		return nil
	}
	_, err := s.history.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
	return err
}

func historyOrder(table string) string {
	switch table {
	case "history_hot", "history_warm", "history_cold":
		return " ORDER BY ts_ms"
	case "ts_drivers", "ts_metrics":
		return " ORDER BY id"
	case "ts_archive_days":
		return " ORDER BY path"
	case "ts_latest":
		return " ORDER BY driver_id, metric_id"
	case "history_load_estimates", "history_dashboard", "history_site_energy", "history_dashboard_partial", "history_site_energy_partial", sourceEnergyTable:
		return " ORDER BY start_ms, resolution_ms"
	case "history_source_periods":
		return " ORDER BY start_ms"
	case "history_load_estimate_pending":
		return " ORDER BY from_ms"
	case "ts_buckets":
		return " ORDER BY driver_id, metric_id, start_ms, resolution_ms"
	case "ts_bucket_days", "ts_legacy_bucket_days":
		return " ORDER BY day_ms"
	case "ts_series_hour", "ts_aggregate_hours":
		return " ORDER BY driver_id, metric_id, hour_ms"
	case "ts_samples":
		return " ORDER BY driver_id, metric_id, ts_ms"
	case "history_quality":
		return " ORDER BY kind, start_ms, resolution_ms"
	case "energy_daily", "history_daily_quality", "energy_daily_partial":
		return " ORDER BY day"
	case "energy_assets":
		return " ORDER BY asset_id"
	case "energy_ledger_entries":
		return " ORDER BY schema_version, asset_id, flow, bucket_start_ms, bucket_len_ms, source, quality, provenance"
	case "energy_ledger_cursors":
		return " ORDER BY asset_id, flow, cursor_kind"
	default:
		return " ORDER BY key"
	}
}

func hashHistoryRow(h hash.Hash, values []any) error {
	var b [8]byte
	for _, v := range values {
		switch v := v.(type) {
		case nil:
			h.Write([]byte{0})
		case int64:
			h.Write([]byte{1})
			binary.LittleEndian.PutUint64(b[:], uint64(v))
			h.Write(b[:])
		case float64:
			h.Write([]byte{2})
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return errors.New("non-finite history value")
			}
			binary.LittleEndian.PutUint64(b[:], historyFloatBits(v))
			h.Write(b[:])
		case []byte:
			h.Write([]byte{4})
			binary.LittleEndian.PutUint64(b[:], uint64(len(v)))
			h.Write(b[:])
			h.Write(v)
		case string:
			h.Write([]byte{3})
			binary.LittleEndian.PutUint64(b[:], uint64(len(v)))
			h.Write(b[:])
			h.Write([]byte(v))
		default:
			return fmt.Errorf("unexpected history column type %T", v)
		}
	}
	return nil
}

func hashHistoryRows(rows *sql.Rows) (string, int64, error) {
	columns, err := rows.Columns()
	if err != nil {
		return "", 0, err
	}
	vals := make([]any, len(columns))
	ptrs := make([]any, len(columns))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	h := sha256.New()
	var n int64
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return "", n, err
		}
		if err := hashHistoryRow(h, vals); err != nil {
			return "", n, err
		}
		n++
	}
	return fmt.Sprintf("%x", h.Sum(nil)), n, rows.Err()
}

// exportDatabase makes path one database of state.db and the history, as every
// full backup holds them. The history comes first: its copy replaces the file.
func (s *Store) exportDatabase(ctx context.Context, path string) error {
	if err := s.exportHistoryToSQLite(ctx, path); err != nil {
		return fmt.Errorf("backup history: %w", err)
	}
	if err := s.copyStateForBackup(ctx, path); err != nil {
		return fmt.Errorf("backup state: %w", err)
	}
	if s.history == nil {
		return nil
	}
	if err := bindExportedHistory(ctx, path); err != nil {
		return fmt.Errorf("backup history: %w", err)
	}
	return nil
}

func (s *Store) exportHistoryToSQLite(ctx context.Context, path string) error {
	if s.history == nil {
		return nil
	}
	if err := s.FlushHistory(ctx); err != nil {
		return err
	}

	src, err := s.history.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer src.Rollback()
	var sqliteComplete int
	if err := src.QueryRowContext(ctx, `SELECT COUNT(*) FROM history_migrations WHERE name='sqlite-v1'`).Scan(&sqliteComplete); err != nil {
		return err
	}
	if sqliteComplete == 0 || !s.HistoryMigrationStatus().HistoryComplete {
		return errors.New("finish historical import before exporting a full backup; keep the verified pre-update backup")
	}
	// Published older split-history databases have none of the additive quality
	// tables. Copy that source without upgrading it. A partial set is unsafe:
	// exporting its rows without their masks could turn unknown values into zero.
	qualityTables := 0
	for _, table := range historyQualityTables {
		var kind string
		err := src.QueryRowContext(ctx, `SELECT type FROM sqlite_master WHERE name=?`, table).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if kind != "table" {
			return fmt.Errorf("backup history: %s is not a table", table)
		}
		qualityTables++
	}
	tables := append(append([]string{}, sqliteHistoryBaseTables...), historyQualityTables...)
	if qualityTables == 0 {
		tables = sqliteHistoryBaseTables
	} else if qualityTables != len(historyQualityTables) {
		return errors.New("incomplete history quality tables; keep the source and restore a verified full backup")
	}
	// Estimates are additive and optional in published older backups.
	var sourceTables int
	if err := src.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('history_source_energy','history_source_cursor','history_source_periods')`).Scan(&sourceTables); err != nil {
		return err
	}
	if sourceTables != 0 && sourceTables != 3 {
		return errors.New("incomplete history source tables; keep the source and restore a verified full backup")
	}
	for _, table := range []string{"history_load_estimates", "history_load_estimate_pending", sourceEnergyTable, "history_source_cursor", "history_source_periods"} {
		var exists int
		if err := src.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&exists); err != nil {
			return err
		}
		if exists != 0 {
			tables = append(append([]string{}, tables...), table)
		}
	}
	// A copy of the pages would bring the hole along.
	for _, table := range sqliteHistoryBaseTables {
		var exists int
		if err := src.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return fmt.Errorf("history table %s is missing; keep the source and restore a verified full backup", table)
		}
	}
	if err := src.Rollback(); err != nil {
		return err
	}
	if err := s.copyHistoryPages(ctx, path); err != nil {
		return fmt.Errorf("copy history: %w", withContextErr(ctx, err))
	}
	dest, err := openBackupDestination(path)
	if err != nil {
		return err
	}
	defer dest.Close()
	dest.SetMaxOpenConns(1)
	if err := ensureHistorySchema(func(q string) error { _, err := dest.ExecContext(ctx, q); return err }); err != nil {
		return err
	}
	// What only this box's history.db needs, such as its generation.
	own, err := storedTables(ctx, dest)
	if err != nil {
		return err
	}
	for _, table := range own {
		if slices.Contains(tables, table) || strings.HasPrefix(table, "sqlite_") {
			continue
		}
		if _, err := dest.ExecContext(ctx, `DELETE FROM `+quoteHistoryIdentifier(table)); err != nil {
			return err
		}
	}
	return nil
}

const (
	// historyCopyPages is how much of history.db is copied between rests.
	historyCopyPages = 256
	// historyCopySync is how many such pieces may wait in the kernel. A later
	// fsync of a charging goal on the same card waits for all of them.
	historyCopySync = 8
)

// copyHistoryPages makes path a copy of history.db as one read transaction
// sees it. Row by row, with the indexes built along the way, a 10 GB history
// took a Raspberry Pi longer than liveBackupTimeout and wrote many times its
// size. A page the disk lost fails the copy or the quick_check of the archive.
func (s *Store) copyHistoryPages(ctx context.Context, path string) error {
	conn, err := s.history.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
		return err
	}
	defer conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
	// The first read fixes what the transaction sees. Without it the copy
	// starts over each time Core commits a measurement.
	var pageSize int64
	if err := conn.QueryRowContext(ctx, `SELECT page_size FROM pragma_page_size,(SELECT count(*) FROM sqlite_master)`).Scan(&pageSize); err != nil {
		return err
	}
	report, _ := ctx.Value(backupReportKey{}).(func(BackupProgress))
	return conn.Raw(func(raw any) (err error) {
		source, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return fmt.Errorf("no page copy from a %T", raw)
		}
		copying, err := source.NewBackup(path)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, copying.Finish()) }()
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer file.Close()
		for n, more := 1, true; more; n++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			start := time.Now()
			if more, err = copying.Step(historyCopyPages); err != nil {
				return err
			}
			if n%historyCopySync == 0 {
				if err := file.Sync(); err != nil {
					return err
				}
			}
			total, left := int64(copying.PageCount()), int64(copying.Remaining())
			reportBackupProgress(report, BackupProgress{Phase: BackupPhaseCopying, Table: HistoryFilename,
				CompletedBytes: (total - left) * pageSize, TotalBytes: total * pageSize})
			if err := s.backupRest(ctx, time.Since(start)); err != nil {
				return err
			}
		}
		return nil
	})
}

// backupRest gives a live Core the disk for as long as a copy just had it.
func (s *Store) backupRest(ctx context.Context, worked time.Duration) error {
	switch {
	case s.OfflineBackup():
		return nil
	case s.backupPause != nil:
		return s.backupPause(ctx)
	}
	return restAsLong(ctx, worked)
}

// bindExportedHistory makes the Core that restores path take the history in
// it for its own, under a generation of its own.
func bindExportedHistory(ctx context.Context, path string) error {
	dest, err := openBackupDestination(path)
	if err != nil {
		return err
	}
	defer dest.Close()
	dest.SetMaxOpenConns(1)
	tx, err := dest.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM config WHERE key IN ('history_duckdb_generation','history_sqlite_generation','history_sqlite_pending_generation','history_migration_generation',?)`, historyLegacySourcesRetiredKey); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO config VALUES ('history_restore_generation',?)`, uuid.NewString()); err != nil {
		return err
	}
	return tx.Commit()
}

func historyDatabasePath(statePath string) string {
	name := filepath.Base(statePath)
	if name == "state.db" {
		return filepath.Join(filepath.Dir(statePath), HistoryFilename)
	}
	return filepath.Join(filepath.Dir(statePath), strings.TrimSuffix(name, filepath.Ext(name))+".history.db")
}

func (s *Store) historyConfig(key string) (string, error) {
	var value string
	err := s.db.QueryRow(`SELECT value FROM config WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// HistoryDatabasePath identifies the primary file for backup inventory only.
func HistoryDatabasePath(statePath string) string { return historyDatabasePath(statePath) }

// BetaHistoryDatabasePath is where the DuckDB betas kept history. Backups
// leave the file out and on disk.
func BetaHistoryDatabasePath(statePath string) string {
	if filepath.Base(statePath) == "state.db" {
		return filepath.Join(filepath.Dir(statePath), "history.duckdb")
	}
	return strings.TrimSuffix(statePath, filepath.Ext(statePath)) + ".history.duckdb"
}

func canonicalHistoryFloat(value float64) float64 {
	if value == 0 {
		return 0
	}
	return value
}

func validateHistorySamples(samples []Sample) error {
	for _, sm := range samples {
		if math.IsNaN(sm.Value) || math.IsInf(sm.Value, 0) {
			return fmt.Errorf("non-finite sample %s/%s", sm.Driver, sm.Metric)
		}
	}
	return nil
}

func normalizeHistoryPoint(p HistoryPoint) (HistoryPoint, error) {
	if p.Sources != nil {
		for _, v := range []float64{p.Sources.GridW, p.Sources.PVW, p.Sources.BatteryW, p.Sources.EVW, p.Sources.V2XW} {
			if !finiteHistoryValue(v) {
				return p, errors.New("non-finite history source")
			}
		}
	}
	for _, v := range []*float64{&p.GridW, &p.PVW, &p.BatW, &p.LoadW, &p.BatSoC} {
		if math.IsNaN(*v) || math.IsInf(*v, 0) {
			return p, errors.New("non-finite history point")
		}
		*v = canonicalHistoryFloat(*v)
	}
	return p, nil
}

// Bounded keyset queries keep backup and migration memory independent of history size.
// The caller owns the read transaction when concurrent writes are possible.
type historyQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func scanHistoryTable(ctx context.Context, db historyQueryer, table string, visit func([]any) error) (int64, error) {
	if table != "ts_samples" {
		return scanHistoryPages(ctx, db, table, "", nil, strings.Split(strings.TrimPrefix(historyOrder(table), " ORDER BY "), ", "), visit)
	}
	// Samples are physically grouped by series after migration. Equality on
	// driver/metric plus a timestamp bound uses the SQLite primary key and
	// permits the offline beta reader to prune its source row groups.
	groups, err := db.QueryContext(ctx, `SELECT DISTINCT driver_id,metric_id FROM ts_samples ORDER BY driver_id,metric_id`)
	if err != nil {
		return 0, err
	}
	var series [][2]int64
	for groups.Next() {
		var pair [2]int64
		if err := groups.Scan(&pair[0], &pair[1]); err != nil {
			groups.Close()
			return 0, err
		}
		series = append(series, pair)
	}
	err = errors.Join(groups.Err(), groups.Close())
	if err != nil {
		return 0, err
	}
	var total int64
	for _, pair := range series {
		n, err := scanHistoryPages(ctx, db, table, "driver_id=? AND metric_id=?", []any{pair[0], pair[1]}, []string{"ts_ms"}, visit)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func scanHistoryPages(ctx context.Context, db historyQueryer, table, filter string, args []any, keys []string, visit func([]any) error) (int64, error) {
	var total int64
	var cursor []any
	for {
		predicate := filter
		queryArgs := append([]any(nil), args...)
		if cursor != nil {
			if predicate != "" {
				predicate += " AND "
			}
			if len(keys) == 1 {
				predicate += keys[0] + " > ?"
			} else {
				predicate += "(" + strings.Join(keys, ",") + ") > (" + strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",") + ")"
			}
			queryArgs = append(queryArgs, cursor...)
		}
		q := `SELECT * FROM ` + table
		if predicate != "" {
			q += " WHERE " + predicate
		}
		q += " ORDER BY " + strings.Join(keys, ",") + " LIMIT 2048"
		rows, err := db.QueryContext(ctx, q, queryArgs...)
		if err != nil {
			return total, err
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return total, err
		}
		positions := make([]int, len(keys))
		for k, key := range keys {
			positions[k] = -1
			for i, col := range cols {
				if col == key {
					positions[k] = i
					break
				}
			}
			if positions[k] < 0 {
				rows.Close()
				return total, fmt.Errorf("missing history key %s", key)
			}
		}
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		count := 0
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return total, err
			}
			// Some SQLite drivers expose a zero-length BLOB as []byte(nil).
			// Passing that back as a parameter means SQL NULL, which loses its type.
			for i, v := range values {
				if b, ok := v.([]byte); ok && b == nil {
					values[i] = []byte{}
				}
			}

			if err := visit(values); err != nil {
				rows.Close()
				return total, err
			}
			count++
			total++
		}
		if count > 0 {
			cursor = make([]any, len(keys))
			for i, pos := range positions {
				cursor[i] = values[pos]
			}
		}
		err = errors.Join(rows.Err(), rows.Close())
		if err != nil {
			return total, err
		}
		if count < 2048 {
			return total, nil
		}
	}
}

// Betas 3.2 to 3.4 kept history in DuckDB. Release v0.142.1-beta.1 was the
// last one with the tool that converts it.
var errUnconvertedBeta = errors.New("this box still has DuckDB beta history: install release v0.142.1-beta.1, run its ftw-history-migrate with Core stopped, start that release once, then update; the old files are unchanged")

const convertedChartSummaries = "beta-chart-summaries-v1"

var errIncompleteConvertedCharts = errors.New("the converted beta history lacks chart summaries: keep this directory, restore the full backup from before the conversion and convert it with ftw-history-migrate from release v0.142.1-beta.1")

// A box with DuckDB history that was never converted must fail before
// migration or healing can change its frozen source. A box that has run
// v0.142.1 or later since the conversion always passes. Corruption still goes
// through the usual gate.
func requireConvertedBeta(path string) error {
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", ReadOnlyDatabaseURI(path))
	if err != nil {
		return nil
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var beta, selected, restore string
	err = db.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM config WHERE key='history_duckdb_generation'),''),COALESCE((SELECT value FROM config WHERE key='history_sqlite_generation'),''),COALESCE((SELECT value FROM config WHERE key='history_restore_generation'),'')`).Scan(&beta, &selected, &restore)
	if err == nil && beta != "" && selected == "" && restore == "" {
		return errUnconvertedBeta
	}
	if err == nil && beta != "" {
		// An older converter may already have selected SQLite. Check its
		// summaries before Open can upgrade config or retire raw history.
		// A missing, empty or unreadable file has nothing left to retire;
		// openHistory moves it aside and starts an empty history.
		if _, err := os.Stat(historyDatabasePath(path)); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return fmt.Errorf("converted beta history is unavailable; preserve the originals and restore a full backup: %w", err)
		}
		history, err := sql.Open("sqlite", ReadOnlyDatabaseURI(historyDatabasePath(path)))
		if err != nil {
			return err
		}
		defer history.Close()
		var tables int
		if err := history.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='history_migrations'`).Scan(&tables); err != nil {
			if sqliteCorrupt(err) {
				return nil
			}
			return fmt.Errorf("check converted chart summaries: %w", err)
		}
		if tables == 0 {
			return nil
		}
		var summarized int
		if err := history.QueryRowContext(ctx, `SELECT COUNT(*) FROM history_migrations WHERE name=?`, convertedChartSummaries).Scan(&summarized); err != nil {
			if sqliteCorrupt(err) {
				return nil
			}
			return fmt.Errorf("check converted chart summaries: %w", err)
		}
		if summarized == 0 {
			var raw int
			if err := history.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ts_samples)`).Scan(&raw); err != nil {
				if sqliteCorrupt(err) {
					return nil
				}
				return fmt.Errorf("check remaining converted raw history: %w", err)
			}
			if raw != 0 {
				return errIncompleteConvertedCharts
			}
		}
	}
	return nil
}
