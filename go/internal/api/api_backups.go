package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/backup"
	"github.com/srcfl/ftw/go/internal/components"
	"github.com/srcfl/ftw/go/internal/state"
)

type backupListEntry struct {
	backup.Info
	DownloadURL string `json:"download_url"`
	OnDevice    bool   `json:"on_device"`
}

func (s *Server) handleBackups(w http.ResponseWriter, _ *http.Request) {
	dir, ok := s.backupConfig(w)
	if !ok {
		return
	}
	archives, err := listBackups(dir)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	onDevice := s.onDataDisk(dir)
	backups := make([]backupListEntry, 0, len(archives))
	for _, info := range archives {
		backups = append(backups, backupListEntry{Info: info, DownloadURL: "/api/backups/" + info.ID, OnDevice: onDevice})
	}
	resp := map[string]any{
		"enabled": true, "backups": backups, "dir": dir,
		"on_device": onDevice,
		"schedule":  s.backupSchedule(time.Now()),
		"progress":  s.deps.State.BackupProgress(),
	}
	// The space left beside the archives, so an owner sees a full disk
	// before a backup or an update runs into it.
	if free, err := state.DiskAvail(dir); err == nil {
		resp["free_bytes"] = free
	} else if free, err := state.DiskAvail(filepath.Dir(dir)); err == nil {
		resp["free_bytes"] = free
	}
	writeJSON(w, 200, resp)
}

// listBackups returns the archives in dir, newest first.
func listBackups(dir string) ([]backup.Info, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []backup.Info
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".ftwbak") || !validBackupID(entry.Name()) {
			continue
		}
		archivePath := filepath.Join(dir, entry.Name())
		stat, err := entry.Info()
		if err != nil {
			continue
		}
		info := backup.Info{ID: entry.Name(), CreatedAt: stat.ModTime().UTC(), SizeBytes: stat.Size()}
		if verified, ok := readVerification(archivePath); ok && verified.SizeBytes == info.SizeBytes {
			info = verified
		}
		info.Path = archivePath
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// onDataDisk reports whether what lies in dir is lost with FTW's own disk.
func (s *Server) onDataDisk(dir string) bool {
	if s.deps.DataDir == "" {
		return false
	}
	if pathWithin(s.deps.DataDir, dir) {
		return true
	}
	another, err := s.anotherDisk(dir, s.deps.DataDir)
	return err == nil && !another
}

// withoutWriteDeadline lifts the server's write timeout for one response. A
// full backup takes many minutes on an SD card and answers only when it is
// done; a large download can outlast the timeout too. Without this the
// client sees the connection drop although the archive was made.
func withoutWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
}

func readBackupRequestBody(w http.ResponseWriter, r *http.Request) bool {
	// HTTP/1 detects a disconnected client only after the request body has
	// been read. Backup creation and verification take no body options.
	// Consume it before starting work so a disconnect cancels the context.
	if _, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxJSONBody)); err != nil {
		status := http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeJSON(w, status, map[string]string{"error": "could not read backup request body"})
		return false
	}
	return true
}

func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	withoutWriteDeadline(w)
	if !readBackupRequestBody(w, r) {
		return
	}
	dir, ok := s.backupConfig(w)
	if !ok {
		return
	}
	info, warning, err := s.makeBackup(r.Context(), dir, false)
	if err != nil {
		status := http.StatusInternalServerError
		var refused *backupRefusal
		if errors.As(err, &refused) {
			status = refused.status
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 201, map[string]any{
		"status": "created", "backup": backupListEntry{
			Info: info, DownloadURL: "/api/backups/" + info.ID, OnDevice: s.onDataDisk(dir),
		}, "warning": warning,
	})
}

// backupRefusal is why no backup was started. Nothing was written.
type backupRefusal struct {
	status int
	reason string
	busy   bool // another try soon may work
}

func (e *backupRefusal) Error() string { return e.reason }

// makeBackup makes one verified backup in dir, for the owner or for the
// schedule. warning names what went wrong after the archive was safe.
func (s *Server) makeBackup(ctx context.Context, dir string, scheduled bool) (info backup.Info, warning string, err error) {
	if s.deps.State == nil || s.deps.StatePath == "" || s.deps.DataDir == "" {
		return info, "", &backupRefusal{status: 503, reason: "full backup is not wired to persistent state"}
	}
	for label, persistentPath := range map[string]string{
		"config": s.deps.ConfigPath, "cold history": s.deps.ColdDir, "custom drivers": s.deps.UserDriverDir,
	} {
		if persistentPath != "" && !pathWithin(s.deps.DataDir, persistentPath) {
			return info, "", &backupRefusal{status: 409, reason: fmt.Sprintf("%s path %s is outside the data directory; refusing to label an incomplete archive as a full backup", label, persistentPath)}
		}
	}
	if s.deps.DriverRepository != nil {
		root := s.deps.DriverRepository.Status().RootDir
		if root != "" && !pathWithin(s.deps.DataDir, root) {
			return info, "", &backupRefusal{status: 409, reason: fmt.Sprintf("managed driver repository %s is outside the data directory; refusing an incomplete full backup", root)}
		}
	}
	if !s.backupMu.TryLock() {
		return info, "", &backupRefusal{status: 409, reason: "backup already in progress", busy: true}
	}
	defer s.backupMu.Unlock()
	// A Core restart/update can terminate this process mid-archive. Share the
	// component-operation mutex and inspect the update status so a full backup
	// is either completely published or never started.
	if !s.versionUpdateMu.TryLock() {
		return info, "", &backupRefusal{status: 409, reason: "component update or rollback already in progress", busy: true}
	}
	defer s.versionUpdateMu.Unlock()
	if s.deps.SelfUpdate != nil && versionUpdateInFlight(s.deps.SelfUpdate.Status().State) {
		return info, "", &backupRefusal{status: 409, reason: "component update or rollback already in progress", busy: true}
	}
	// The caller may be gone when this ends; the journal keeps the outcome.
	started := time.Now()
	slog.Info("full backup started", "dir", dir, "scheduled", scheduled)
	s.deps.State.ReportBackupProgress(state.BackupProgress{})
	info, err = backup.Create(ctx, backup.CreateOptions{
		ConfigPath: s.deps.ConfigPath, State: s.deps.State, StatePath: s.deps.StatePath, DataDir: s.deps.DataDir,
		OutputDir: dir, Components: s.backupComponentInventory(ctx),
		Maintenance: s.deps.DataMaintenanceMu,
		Progress:    s.deps.State.ReportBackupProgress,
	})
	elapsed := time.Since(started).Round(time.Second)
	if err != nil {
		last := s.deps.State.BackupProgress()
		slog.Error("full backup failed", "err", err, "phase", last.Phase, "table", last.Table, "rows_done", last.RowsDone, "elapsed", elapsed)
		s.deps.State.ReportBackupProgress(state.BackupProgress{Phase: "failed", Table: last.Table, RowsDone: last.RowsDone, Error: err.Error()})
		return info, "", err
	}
	info.Scheduled = scheduled
	slog.Info("full backup created", "id", info.ID, "size_bytes", info.SizeBytes, "elapsed", elapsed)
	s.deps.State.ReportBackupProgress(state.BackupProgress{Phase: "complete", CompletedBytes: info.SizeBytes, TotalBytes: info.SizeBytes})
	if err := writeVerification(info.Path, info); err != nil {
		warning = "backup verified, but verification metadata could not be saved: " + err.Error()
	}
	return info, warning, nil
}

func (s *Server) handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	withoutWriteDeadline(w)
	if !readBackupRequestBody(w, r) {
		return
	}
	dir, ok := s.backupConfig(w)
	if !ok {
		return
	}
	if !s.backupMu.TryLock() {
		writeJSON(w, 409, map[string]string{"error": "backup already in progress"})
		return
	}
	defer s.backupMu.Unlock()
	id := r.PathValue("id")
	if !validBackupID(id) {
		writeJSON(w, 400, map[string]string{"error": "invalid backup id"})
		return
	}
	archivePath := filepath.Join(dir, id)
	_, info, err := backup.Inspect(r.Context(), archivePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, 404, map[string]string{"error": "backup not found"})
		} else {
			writeJSON(w, 422, map[string]string{"error": err.Error()})
		}
		return
	}
	before, _ := readVerification(archivePath)
	info.Scheduled = before.Scheduled
	if err := writeVerification(archivePath, info); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "verified", "backup": info})
}

func (s *Server) handleBackupDownload(w http.ResponseWriter, r *http.Request) {
	withoutWriteDeadline(w)
	dir, ok := s.backupConfig(w)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validBackupID(id) {
		writeJSON(w, 400, map[string]string{"error": "invalid backup id"})
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", id))
	http.ServeFile(w, r, filepath.Join(dir, id))
}

func (s *Server) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	dir, ok := s.backupConfig(w)
	if !ok {
		return
	}
	if !s.backupMu.TryLock() {
		writeJSON(w, 409, map[string]string{"error": "backup already in progress"})
		return
	}
	defer s.backupMu.Unlock()
	id := r.PathValue("id")
	if !validBackupID(id) {
		writeJSON(w, 400, map[string]string{"error": "invalid backup id"})
		return
	}
	archivePath := filepath.Join(dir, id)
	if err := os.Remove(archivePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, 404, map[string]string{"error": "backup not found"})
		} else {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
		}
		return
	}
	_ = os.Remove(verificationPath(archivePath))
	writeJSON(w, 200, map[string]any{"ok": true, "deleted": id})
}

func (s *Server) backupConfig(w http.ResponseWriter) (string, bool) {
	dir, _ := s.backupSettings()
	if dir == "" {
		writeJSON(w, 503, map[string]string{"error": "full backups disabled (no BackupDir)"})
		return "", false
	}
	return dir, true
}

func (s *Server) backupComponentInventory(ctx context.Context) backup.ComponentInventory {
	coreVersion := s.deps.Version
	if s.deps.SelfUpdate != nil && s.deps.SelfUpdate.Info().Current != "" {
		coreVersion = s.deps.SelfUpdate.Info().Current
	}
	inventory := backup.ComponentInventory{Core: backup.ComponentVersion{Version: coreVersion}}
	// A shadow optimizer is still an installed component: a restore has to put
	// back the version this site was running, whichever role it held.
	if worker := s.deps.MPC.ConfiguredOptimizer(); worker != nil {
		optimizer := backup.ComponentVersion{Version: "unknown", Protocol: components.OptimizerProtocolVersion}
		if health, ok := worker.(optimizerHealth); ok {
			healthCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			if runtime, err := health.Health(healthCtx); err == nil {
				optimizer.Version = runtime.Version
				optimizer.Protocol = runtime.ProtocolVersion
			}
			cancel()
		}
		inventory.Optimizer = &optimizer
	}
	if s.deps.DriverRepository != nil {
		for _, installed := range s.deps.DriverRepository.Status().Active {
			inventory.Drivers = append(inventory.Drivers, backup.DriverVersion{
				ID: installed.DriverID, Version: installed.Version, SHA256: installed.SHA256,
			})
		}
		sort.Slice(inventory.Drivers, func(i, j int) bool { return inventory.Drivers[i].ID < inventory.Drivers[j].ID })
	}
	return inventory
}

func validBackupID(id string) bool {
	return id != "" && filepath.Base(id) == id && strings.HasPrefix(id, "ftw-full-backup-") && strings.HasSuffix(id, ".ftwbak") && !strings.ContainsAny(id, `/\\`)
}

func verificationPath(archivePath string) string { return archivePath + ".verified.json" }

// readVerification returns what was written down when the archive was checked.
func readVerification(archivePath string) (backup.Info, bool) {
	var info backup.Info
	raw, err := os.ReadFile(verificationPath(archivePath))
	if err != nil || json.Unmarshal(raw, &info) != nil || info.ID != filepath.Base(archivePath) {
		return backup.Info{}, false
	}
	return info, true
}

func writeVerification(archivePath string, info backup.Info) error {
	body, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	tmp := verificationPath(archivePath) + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, verificationPath(archivePath)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
