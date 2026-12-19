package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// liveBackupTimeout bounds a live Core backup. A test shortens it.
var liveBackupTimeout = 2 * time.Hour

// errLiveBackupLimit names the limit in a failed backup's reason. A bare
// "context deadline exceeded" left the home box's failure unexplained.
var errLiveBackupLimit = errors.New("live backup reached its time limit")

const backupScratchHeadroom = 64 << 20

var backupDiskAvail = diskAvail

// backupShmDir is the tmpfs for raw scratch copies. A test moves it.
var backupShmDir = "/dev/shm"

// OfflineBackup reports whether this store is the read-only helper used by
// ftw-backup. Live Core backups keep their 100 ms yield; the helper does not.
func (s *Store) OfflineBackup() bool {
	return s != nil && s.offlineBackup
}

func (s *Store) backupWorkContext() (context.Context, context.CancelFunc) {
	return s.backupWorkContextParent(context.Background())
}

func (s *Store) backupWorkContextParent(parent context.Context) (context.Context, context.CancelFunc) {
	if s.OfflineBackup() {
		return context.WithCancel(parent)
	}
	return context.WithTimeoutCause(parent, liveBackupTimeout, fmt.Errorf("%w of %s", errLiveBackupLimit, liveBackupTimeout))
}

func (s *Store) backupCopyYield(ctx context.Context) func() error {
	if s.OfflineBackup() {
		return nil
	}
	pause := s.backupPause
	if pause == nil {
		pause = pauseMaintenance
	}
	last := time.Now()
	return func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A fixed sleep per 1,024 rows alone exceeded the two-hour budget
		// for the Pi's 161 million samples. Keep dirty commits bounded, but
		// pace wall time and give queued live measurements immediate priority.
		if s.backupPause != nil || time.Since(last) >= time.Second || s.HistoryWriterStatus().behind() {
			if err := pause(ctx); err != nil {
				return err
			}
			last = time.Now()
		}
		return nil
	}
}

// BackupCache writes a consistent copy of cache.db to dstPath. Savings history
// is costed from the past prices there, and providers send only today and
// tomorrow, so a restore needs them. It reports false when there is no cache.
func (s *Store) BackupCache(ctx context.Context, dstPath string) (bool, error) {
	if s == nil {
		return false, nil
	}
	db := s.cache
	if db == nil {
		// The offline helper opens no cache; read the one Core left behind.
		path := filepath.Join(filepath.Dir(s.mainDBPath), "cache.db")
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		ro, err := sql.Open("sqlite", ReadOnlyDatabaseURI(path))
		if err != nil {
			return false, err
		}
		defer ro.Close()
		db = ro
	}
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dstPath); err != nil {
		return false, fmt.Errorf("backup cache: %w", err)
	}
	return true, nil
}

// BackupForecastLongArchive writes a consistent, compact copy of
// forecast-archive.db. It reports false when the archive has not been
// created. The caller stages that copy and leaves the live file out of the
// archive, including its WAL.
func (s *Store) BackupForecastLongArchive(ctx context.Context, dstPath string) (bool, error) {
	if s == nil {
		return false, nil
	}
	s.forecastLongMu.Lock()
	arch := s.forecastLong
	s.forecastLongMu.Unlock()
	var db *sql.DB
	if arch != nil {
		db = arch.db
	} else {
		path := ForecastLongArchivePath(s.mainDBPath)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		ro, err := sql.Open("sqlite", ReadOnlyDatabaseURI(path))
		if err != nil {
			return false, err
		}
		defer ro.Close()
		db = ro
	}
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dstPath); err != nil {
		return false, fmt.Errorf("backup forecast archive: %w", err)
	}
	return true, nil
}

// BackupSourceBytes is the on-disk size of state and history files, including
// WAL and SHM. Used to preflight scratch space before a portable export.
func (s *Store) BackupSourceBytes() int64 {
	if s == nil {
		return 0
	}
	var n int64
	for _, p := range []string{s.mainDBPath, s.historyPath} {
		n += fileSizeOrZero(p) + fileSizeOrZero(p+"-wal") + fileSizeOrZero(p+"-shm")
	}
	return n
}

func fileSizeOrZero(path string) int64 {
	if path == "" {
		return 0
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// backupCopyScratch is raw export plus gzip of that file, which coexist.
func backupCopyScratch(sourceBytes int64) int64 {
	return 2*sourceBytes + backupScratchHeadroom
}

// At verification, the staged database gzip, outer archive, copied database
// gzip and extracted database coexist. Extra files also occupy the archive
// and one temporary copy while it is checked. Do not assume compression.
func BackupArchiveScratch(sourceBytes, extraBytes int64) int64 {
	return 4*sourceBytes + 2*extraBytes + backupScratchHeadroom
}

// backupScratchFile keeps the raw SQLite export off the data disk when a
// tmpfs can hold it. Scratch commits then do not queue behind a durable goal
// fsync on the same SD card. mq-deadline ignores IO priority, and shrinking
// the on-disk batch from 256 KiB to 16 KiB still left a goal save over the
// 2 s limit on homelab-rpi. The compressed archive stays on the destination
// filesystem and is what gets synced.
//
// The copy is memory there, so it goes there only when it takes at most half
// of what Core may still use. The service caps Core at 512 MB, and a 716 MB
// history in /dev/shm got Core killed for memory at each try.
func backupScratchFile(dstPath string, sourceBytes int64) (path string, cleanup func()) {
	need := sourceBytes + backupScratchHeadroom
	avail, err := diskAvail(backupShmDir)
	memory, memErr := backupMemoryAvail()
	if err == nil && avail >= need && memErr == nil && memory/2 >= need {
		// SQLite opens the empty 0600 file as an empty database. A file it
		// created itself would follow the umask, and other accounts can
		// read /dev/shm.
		f, err := os.CreateTemp(backupShmDir, "ftw-backup-*.raw")
		if err == nil {
			name := f.Name()
			_ = f.Close()
			return name, func() { _ = os.Remove(name) }
		}
	}
	switch {
	case err != nil:
	case avail < need:
		// A backup cut short by a restart leaves its scratch here until
		// reboot; on the home box that sent the next copy to the SD card.
		slog.Warn("backup scratch does not fit in /dev/shm; it goes beside the backup, which on the data disk is slower and delays history writes",
			"need_bytes", need, "free_bytes", avail, "backup_scratch_in_shm_bytes", shmBackupScratchBytes())
	default:
		slog.Info("backup scratch goes beside the backup: in /dev/shm it would take memory Core needs",
			"need_bytes", need, "memory_free_bytes", memory, "memory_err", memErr)
	}
	path = dstPath + ".raw.tmp"
	return path, func() { _ = os.Remove(path) }
}

func shmBackupScratchBytes() int64 {
	names, _ := filepath.Glob(filepath.Join(backupShmDir, "ftw-backup-*.raw*"))
	var n int64
	for _, name := range names {
		n += fileSizeOrZero(name)
	}
	return n
}

// EnsureDiskSpace refuses to start a backup when dir cannot hold needed bytes.
// A probe error (including Windows) does not block; the copy still fails if
// the filesystem fills.
func EnsureDiskSpace(dir string, needed int64) error {
	if needed <= 0 {
		return nil
	}
	avail, err := backupDiskAvail(dir)
	if err != nil {
		return nil
	}
	if avail < needed {
		return fmt.Errorf("backup: need %d bytes free in %s for the raw export, compressed archive and verification extract; have %d", needed, dir, avail)
	}
	return nil
}

// backupOnFAT replaces onFAT in tests.
var backupOnFAT = onFAT

// EnsureFileFits refuses a backup on a FAT disk when the copy of a database
// would be larger than any file there may be. Without it the backup runs for
// an hour and ends with "file too large".
func EnsureFileFits(dir string, largest int64) error {
	const fatMax = 1<<32 - 1
	if largest <= fatMax || !backupOnFAT(dir) {
		return nil
	}
	return fmt.Errorf("backup: %s is formatted as FAT32, which holds no file over 4 GB, and the databases are %d GB; format the disk as exFAT or ext4", dir, largest>>30)
}

// Copy one coherent state snapshot without recopying frozen legacy history.
// The selected history database is exported separately. The destination is
// temporary until the complete backup has passed verification and fsync.
func (s *Store) copyStateForBackup(ctx context.Context, path string) error {
	excluded := map[string]bool{}
	if s.history != nil {
		for _, name := range sqliteHistoryTables {
			excluded[name] = true
		}
	}
	return s.copyStateTables(ctx, path, excluded)
}

// copyStateTables copies one read snapshot of state.db, less the excluded
// tables and their indexes, into a new SQLite file at path. Rows go over in
// short synced batches that are checked against the source, and a live
// Store pauses between them so goal and history commits stay prompt.
func (s *Store) copyStateTables(ctx context.Context, path string, excluded map[string]bool) error {
	src, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer src.Rollback()
	rows, err := src.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 ELSE 1 END,name`)
	if err != nil {
		return err
	}
	var items []snapshotSchemaRow
	for rows.Next() {
		var item snapshotSchemaRow
		if err := rows.Scan(&item.objType, &item.name, &item.tblName, &item.sqlText); err != nil {
			rows.Close()
			return err
		}
		if !excluded[item.name] && !excluded[item.tblName] {
			items = append(items, item)
		}
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	dst, err := openBackupDestination(path)
	if err != nil {
		return err
	}
	defer dst.Close()
	dst.SetMaxOpenConns(1)
	for _, item := range items {
		if item.objType != "table" {
			continue
		}
		if _, err := dst.ExecContext(ctx, item.sqlText); err != nil {
			return fmt.Errorf("backup create %s: %w", item.name, err)
		}
		if err := copyVerifiedTable(ctx, src, dst, item.name, scanSQLiteBackupTable, s.backupCopyYield(ctx)); err != nil {
			return err
		}
	}
	// Preserve AUTOINCREMENT high-water marks, including IDs deleted earlier.
	var sequences int
	if err := src.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name='sqlite_sequence'`).Scan(&sequences); err != nil {
		return err
	}
	if sequences > 0 {
		var destinationSequences int
		if err := dst.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name='sqlite_sequence'`).Scan(&destinationSequences); err != nil {
			return err
		}
		if destinationSequences > 0 {
			rows, err := src.QueryContext(ctx, `SELECT name,seq FROM sqlite_sequence`)
			if err != nil {
				return err
			}
			for rows.Next() {
				var name string
				var sequence int64
				if err := rows.Scan(&name, &sequence); err != nil {
					rows.Close()
					return err
				}
				if excluded[name] {
					continue
				}
				if _, err := dst.ExecContext(ctx, `DELETE FROM sqlite_sequence WHERE name=?`, name); err != nil {
					rows.Close()
					return err
				}
				if _, err := dst.ExecContext(ctx, `INSERT INTO sqlite_sequence VALUES(?,?)`, name, sequence); err != nil {
					rows.Close()
					return err
				}
			}
			err = errors.Join(rows.Err(), rows.Close())
			if err != nil {
				return err
			}
		}
	}
	for _, item := range items {
		if item.objType != "table" {
			if _, err := dst.ExecContext(ctx, item.sqlText); err != nil {
				return fmt.Errorf("backup schema %s: %w", item.name, err)
			}
		}
	}
	return nil
}

// Flush each bounded batch before producing more backup IO. Leaving scratch
// writes unsynced can accumulate dirty pages in the kernel; a later fsync of
// a charging goal then waits for that backlog on the same SD card.
func openBackupDestination(path string) (*sql.DB, error) {
	return sql.Open("sqlite", path+"?_pragma=journal_mode(DELETE)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-2048)&_pragma=temp_store(FILE)")
}

func quoteHistoryIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func scanSQLiteBackupTable(ctx context.Context, db historyQueryer, table string, visit func([]any) error) (int64, error) {
	info, err := db.QueryContext(ctx, `PRAGMA table_info(`+quoteHistoryIdentifier(table)+`)`)
	if err != nil {
		return 0, err
	}
	type primaryKey struct {
		order int
		name  string
	}
	var keys []primaryKey
	for info.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue any
		if err := info.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			info.Close()
			return 0, err
		}
		if pk > 0 {
			keys = append(keys, primaryKey{pk, name})
		}
	}
	err = errors.Join(info.Err(), info.Close())
	if err != nil {
		return 0, err
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].order < keys[j].order })
	order := []string{"rowid"}
	if len(keys) > 0 {
		order = nil
		for _, key := range keys {
			order = append(order, quoteHistoryIdentifier(key.name))
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT * FROM `+quoteHistoryIdentifier(table)+` ORDER BY `+strings.Join(order, ","))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	values := make([]any, len(columns))
	pointers := make([]any, len(columns))
	for i := range values {
		pointers[i] = &values[i]
	}
	var n int64
	for rows.Next() {
		if err := rows.Scan(pointers...); err != nil {
			return n, err
		}
		if err := visit(values); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}
