package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	lua "github.com/yuin/gopher-lua"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
)

// Editing a driver on a live battery should not be a decision you make once
// and forget. A draft runs for a fixed window and puts the old file back on its
// own unless it is kept, so the failure mode of walking away is the driver you
// started with.
const (
	draftDirName       = ".ftw-draft"
	draftMinWindow     = time.Minute
	draftMaxWindow     = 60 * time.Minute
	draftDefaultWindow = 10 * time.Minute
)

// draftRecord is written next to the saved original so a restart can undo a
// draft whose timer died with the process. The Trial fields mark a draft an
// assistant started on one device.
type draftRecord struct {
	DriverID     string `json:"driver_id"`
	Filename     string `json:"filename"`
	ExpiresAtMS  int64  `json:"expires_at_ms"`
	HadOriginal  bool   `json:"had_original"`
	TrialTarget  string `json:"trial_target,omitempty"`
	TrialSHA     string `json:"trial_sha256,omitempty"`
	TrialOwner   string `json:"trial_owner,omitempty"`
	TrialStartMS int64  `json:"trial_started_at_ms,omitempty"`
	OriginalLua  string `json:"original_lua,omitempty"`
}

// draftTrial names the assistant, device and exact source of a trial.
type draftTrial struct {
	owner, device, sha string
	originalLua        string
	started            time.Time
}

// draftError carries the HTTP status and stable code of a refused draft.
type draftError struct {
	status        int
	code, message string
}

func (e *draftError) Error() string { return e.message }

type driverDrafts struct {
	mu     sync.Mutex
	timers map[string]*time.Timer
}

func newDriverDrafts() *driverDrafts {
	return &driverDrafts{timers: map[string]*time.Timer{}}
}

func (d *driverDrafts) arm(filename string, in time.Duration, revert func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if existing, ok := d.timers[filename]; ok {
		existing.Stop()
	}
	d.timers[filename] = time.AfterFunc(in, revert)
}

func (d *driverDrafts) disarm(filename string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if existing, ok := d.timers[filename]; ok {
		existing.Stop()
		delete(d.timers, filename)
	}
}

func (s *Server) draftDir() string {
	if s.deps.UserDriverDir == "" {
		return ""
	}
	return filepath.Join(s.deps.UserDriverDir, draftDirName)
}

// draftPaths names the three files a draft touches: the live overlay copy, the
// saved original, and the record describing it.
func (s *Server) draftPaths(filename string) (live, original, record string) {
	return filepath.Join(s.deps.UserDriverDir, filename),
		filepath.Join(s.draftDir(), filename+".original"),
		filepath.Join(s.draftDir(), filename+".json")
}

func (s *Server) handleDriverDraft(w http.ResponseWriter, r *http.Request) {
	if s.deps.UserDriverDir == "" || s.deps.Registry == nil {
		writeJSON(w, 503, map[string]string{"error": "custom drivers are not enabled on this gateway"})
		return
	}
	var body struct {
		Lua     string `json:"lua"`
		Minutes int    `json:"minutes,omitempty"`
	}
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if strings.TrimSpace(body.Lua) == "" {
		writeJSON(w, 400, map[string]string{"error": "the draft is empty"})
		return
	}
	if len(body.Lua) > maxDriverSourceBytes {
		writeJSON(w, 400, map[string]string{"error": errDriverSourceTooLarge.Error()})
		return
	}
	window := draftDefaultWindow
	if body.Minutes > 0 {
		window = time.Duration(body.Minutes) * time.Minute
	}
	if window < draftMinWindow || window > draftMaxWindow {
		writeJSON(w, 400, map[string]string{"error": "the window must be between 1 and 60 minutes"})
		return
	}

	id := r.PathValue("id")
	entry, err := s.catalogEntryByID(id)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	// A draft that does not compile, or that renames itself into another
	// driver's slot, never reaches the overlay.
	if _, err := validateDraftSource(body.Lua, entry); err != nil {
		writeJSON(w, 422, map[string]string{"error": err.Error()})
		return
	}
	if !s.driverUpdateMu.TryLock() {
		writeJSON(w, 409, map[string]string{"error": "another driver update is in progress"})
		return
	}
	defer s.driverUpdateMu.Unlock()
	expiresAt, err := s.startDraft(r.Context(), entry.ID, driverFilename(entry), body.Lua, window, nil)
	if err != nil {
		failed := err.(*draftError)
		writeJSON(w, failed.status, map[string]string{"error": failed.message})
		return
	}
	writeJSON(w, 200, map[string]any{
		"status":        "running",
		"driver_id":     entry.ID,
		"expires_at_ms": expiresAt.UnixMilli(),
		"minutes":       int(window / time.Minute),
	})
}

// startDraft puts source in the user overlay for window and restarts the
// devices that use filename. The caller holds driverUpdateMu.
//
// Only one draft runs per file: a second one would save the first as the
// original, and reverting would then make it permanent. The one exception is
// an assistant replacing its own trial on the same device, which keeps the
// original that trial saved and its deadline: replacing never extends a
// trial.
func (s *Server) startDraft(ctx context.Context, driverID, filename, source string, window time.Duration, trial *draftTrial) (time.Time, error) {
	live, original, record := s.draftPaths(filename)
	now := time.Now()
	expiresAt := now.Add(window)
	startedMS := now.UnixMilli()
	if trial != nil && !trial.started.IsZero() {
		startedMS = trial.started.UnixMilli()
	}
	running, replacing := readDraftRecord(record)
	if replacing || fileExists(record) {
		if trial == nil || !replacing || running.TrialOwner != trial.owner || running.TrialTarget != trial.device {
			return time.Time{}, &draftError{409, "busy", "A trial is already running on this driver. Revert or keep it first."}
		}
		if deadline := time.UnixMilli(running.ExpiresAtMS); deadline.Before(expiresAt) {
			expiresAt = deadline
		}
		if !now.Before(expiresAt) {
			return time.Time{}, &draftError{409, "busy", "The trial on this driver has ended. Start a new one."}
		}
		startedMS = running.TrialStartMS
	}
	meta := draftRecord{DriverID: driverID, Filename: filename, ExpiresAtMS: expiresAt.UnixMilli()}
	if replacing {
		meta.HadOriginal, meta.OriginalLua = running.HadOriginal, running.OriginalLua
	} else {
		if err := os.MkdirAll(s.draftDir(), 0o750); err != nil {
			return time.Time{}, &draftError{500, "", err.Error()}
		}
		// Save whatever the overlay held, so reverting restores an operator's
		// own override rather than merely deleting the draft on top of it.
		if existing, err := os.ReadFile(live); err == nil {
			if err := replaceFileMode(original, existing, 0o600); err != nil {
				return time.Time{}, &draftError{500, "", err.Error()}
			}
			meta.HadOriginal = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return time.Time{}, &draftError{500, "", err.Error()}
		}
		if trial != nil {
			meta.OriginalLua = trial.originalLua
		}
	}
	selected := ""
	if trial != nil {
		selected = trial.device
		meta.TrialTarget, meta.TrialSHA, meta.TrialOwner, meta.TrialStartMS = trial.device, trial.sha, trial.owner, startedMS
	}
	if err := writeDraftRecordFile(record, meta); err != nil {
		return time.Time{}, &draftError{500, "", err.Error()}
	}
	if err := replaceFile(live, []byte(source)); err != nil {
		if replacing {
			_ = s.endDraft(context.WithoutCancel(ctx), filename)
		} else if _, revertErr := s.revertDraft(filename); revertErr != nil {
			slog.Error("driver draft could not be undone", "filename", filename, "err", revertErr)
			s.retryRevert(filename, meta.ExpiresAtMS, revertErr)
		}
		return time.Time{}, &draftError{500, "", err.Error()}
	}
	if err := s.restartSelectedDriverUsing(ctx, filename, selected); err != nil {
		// A failed restart can already have repointed the configured
		// instance. Restore its file and restart it before replying.
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if rollbackErr := s.endDraft(rollback, filename); rollbackErr != nil {
			slog.Error("driver trial rollback could not restart the previous driver", "driver", driverID, "err", rollbackErr)
			return time.Time{}, &draftError{502, "", "The draft failed and FTW could not restart the previous driver. Check Devices before trying again."}
		}
		return time.Time{}, &draftError{502, "start_failed", err.Error()}
	}
	armed := expiresAt.UnixMilli()
	s.drafts.arm(filename, time.Until(expiresAt), func() { s.expireDraftArmed(filename, armed) })
	return expiresAt, nil
}

// handleDriverDraftKeep stops the clock. The draft stays as an ordinary local
// override, which already shadows the channel and already reports when a newer
// version exists.
//
// It waits for an expiry already in flight, so "kept" is only reported for a
// draft that is still there. The record goes first: once it is gone no revert
// touches the live file, even one that has not taken the lock yet.
func (s *Server) handleDriverDraftKeep(w http.ResponseWriter, r *http.Request) {
	entry, err := s.catalogEntryByID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	s.driverUpdateMu.Lock()
	defer s.driverUpdateMu.Unlock()
	if _, err := s.keepDraft(driverFilename(entry), nil); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "kept", "driver_id": entry.ID})
}

// keepDraft makes the running draft an ordinary local override. check may
// refuse the running record. The caller holds driverUpdateMu.
func (s *Server) keepDraft(filename string, check func(draftRecord) error) (draftRecord, error) {
	_, original, record := s.draftPaths(filename)
	running, ok := readDraftRecord(record)
	if !ok {
		return running, errors.New("no draft is running for this driver")
	}
	if check != nil {
		if err := check(running); err != nil {
			return running, err
		}
	}
	s.drafts.disarm(filename)
	if err := os.Remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
		return running, err
	}
	_ = os.Remove(original)
	if running.TrialOwner != "" {
		s.closeTrialBudget(filename, running.TrialStartMS, time.Now())
	}
	return running, nil
}

func (s *Server) handleDriverDraftRevert(w http.ResponseWriter, r *http.Request) {
	entry, err := s.catalogEntryByID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	filename := driverFilename(entry)
	if _, _, record := s.draftPaths(filename); !fileExists(record) {
		writeJSON(w, 409, map[string]string{"error": "no draft is running for this driver"})
		return
	}
	if !s.driverUpdateMu.TryLock() {
		writeJSON(w, 409, map[string]string{"error": "another driver update is in progress"})
		return
	}
	defer s.driverUpdateMu.Unlock()
	if err := s.endDraft(r.Context(), filename); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "reverted", "driver_id": entry.ID})
}

// handleDriverDraftStatus lets the panel show a countdown that survives a
// reload of the page.
func (s *Server) handleDriverDraftStatus(w http.ResponseWriter, r *http.Request) {
	entry, err := s.catalogEntryByID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	_, _, record := s.draftPaths(driverFilename(entry))
	rec, ok := readDraftRecord(record)
	if !ok {
		writeJSON(w, 200, map[string]any{"running": false})
		return
	}
	writeJSON(w, 200, map[string]any{
		"running":       true,
		"expires_at_ms": rec.ExpiresAtMS,
	})
}

func (s *Server) expireDraft(filename string) { s.expireDraftArmed(filename, 0) }

// expireDraftArmed reverts the draft whose expiry is armedMS. A trial
// replaced while this timer waited for the lock has another expiry and its
// own timer. Zero reverts whatever runs.
func (s *Server) expireDraftArmed(filename string, armedMS int64) {
	s.driverUpdateMu.Lock()
	defer s.driverUpdateMu.Unlock()
	if _, _, record := s.draftPaths(filename); armedMS != 0 {
		if running, ok := readDraftRecord(record); ok && running.ExpiresAtMS != armedMS {
			return
		}
	}
	s.drafts.disarm(filename)
	if err := s.revertDraftAndRestart(context.Background(), filename); err != nil {
		slog.Warn("driver draft expired but could not be reverted", "filename", filename, "err", err)
		s.retryRevert(filename, armedMS, err)
	}
}

// draftRetry is how long a failed revert waits before it tries again.
var draftRetry = time.Minute

// endDraft ends the draft on filename now. It first marks the record as
// ended, so a draft whose file cannot be put back does not run on: no
// assistant can replace it, and the trial policy refuses it after a restart.
// A failed revert tries again until it works. The caller holds
// driverUpdateMu.
func (s *Server) endDraft(ctx context.Context, filename string) error {
	s.drafts.disarm(filename)
	armedMS := int64(0)
	if _, _, record := s.draftPaths(filename); fileExists(record) {
		if running, ok := readDraftRecord(record); ok {
			if now := time.Now().UnixMilli(); running.ExpiresAtMS > now {
				running.ExpiresAtMS = now
				if err := writeDraftRecordFile(record, running); err != nil {
					slog.Warn("driver draft could not be marked ended", "filename", filename, "err", err)
				}
			}
			armedMS = running.ExpiresAtMS
		}
	}
	err := s.revertDraftAndRestart(ctx, filename)
	if err != nil {
		s.retryRevert(filename, armedMS, err)
	}
	return err
}

// retryRevert tries a failed revert again in a minute while its record is
// there. A draft only the owner can settle waits for them.
func (s *Server) retryRevert(filename string, armedMS int64, err error) {
	if s.drafts == nil || errors.Is(err, errDraftNeedsOwner) {
		return
	}
	if _, _, record := s.draftPaths(filename); fileExists(record) {
		s.drafts.arm(filename, draftRetry, func() { s.expireDraftArmed(filename, armedMS) })
	}
}

func readDraftRecord(path string) (draftRecord, bool) {
	var record draftRecord
	raw, err := os.ReadFile(path)
	return record, err == nil && json.Unmarshal(raw, &record) == nil && record.Filename != ""
}

func (s *Server) revertDraftAndRestart(ctx context.Context, filename string) error {
	reverted, err := s.revertDraft(filename)
	if err != nil {
		return err
	}
	if !reverted {
		// Nothing was running, so there is nothing to restart back onto.
		return nil
	}
	return s.restartDriversUsing(ctx, filename)
}

// revertDraft puts the overlay back exactly as it was: an operator's own
// override if there was one, otherwise nothing at all so the channel or the
// bundled copy resolves again.
//
// The record is what says a draft is running, and it is checked first. Keeping
// a draft removes the record, so a timer that fires in the same instant would
// otherwise delete the file the operator just chose to keep.
//
// The record goes only once the file is back, so a failed restore is retried,
// and before the saved original, so a crash between the two leaves a stray
// copy that nothing restores. Only a record that saved an original restores
// one.
//
// A record that cannot be read still restores a saved original. When the
// owner's own file had a saved copy that is now gone, or a broken record has
// none, the draft stays for the owner: removing the live file would lose
// their driver for good.
func (s *Server) revertDraft(filename string) (bool, error) {
	live, original, record := s.draftPaths(filename)
	if !fileExists(record) {
		return false, nil
	}
	running, ok := readDraftRecord(record)
	saved, err := os.ReadFile(original)
	switch {
	case !ok && err == nil, ok && running.HadOriginal && err == nil:
		if err := replaceFile(live, saved); err != nil {
			return true, fmt.Errorf("put back %s: %w", filename, err)
		}
	case !ok && errors.Is(err, os.ErrNotExist):
		return true, fmt.Errorf("%w: the draft record for %s cannot be read and no saved copy of the driver it replaced is there. Keep the draft, or choose another driver for the device in Settings → Devices", errDraftNeedsOwner, filename)
	case ok && running.HadOriginal && errors.Is(err, os.ErrNotExist):
		return true, fmt.Errorf("%w: the saved copy of your own %s is missing, so FTW left the trial's file in place. Keep it, or choose another driver for the device in Settings → Devices", errDraftNeedsOwner, filename)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return true, fmt.Errorf("read the saved %s: %w", filename, err)
	default:
		// No override to restore: the live file is the draft. Remove it so
		// the channel or bundled copy resolves.
		if err := os.Remove(live); err != nil && !errors.Is(err, os.ErrNotExist) {
			return true, fmt.Errorf("remove the draft %s: %w", filename, err)
		}
	}
	if err := os.Remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("remove the draft record for %s: %w", filename, err)
	}
	_ = os.Remove(original)
	if ok && running.TrialOwner != "" {
		s.closeTrialBudget(filename, running.TrialStartMS, time.Now())
	}
	return true, nil
}

// errDraftNeedsOwner marks a draft FTW cannot put back by itself.
var errDraftNeedsOwner = errors.New("the owner must settle this driver draft")

// RevertDraftsOnStart undoes every draft left behind by a restart. The timer
// that would have expired them died with the process, and a driver running
// after a reboot should be the one that was chosen, not a forgotten
// experiment.
func RestoreDriverDraftFiles(userDriverDir string) {
	s := &Server{deps: &Deps{UserDriverDir: userDriverDir}}
	s.RevertDraftsOnStart()
}

func (s *Server) RevertDraftsOnStart() {
	dir := s.draftDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		// A record is named for its driver file. Its name, not its
		// contents, says which file to put back, so a record that cannot
		// be read is still undone.
		filename := strings.TrimSuffix(e.Name(), ".json")
		if e.IsDir() || filename == e.Name() || !strings.HasSuffix(filename, ".lua") || filepath.Base(filename) != filename {
			continue
		}
		if rec, ok := readDraftRecord(filepath.Join(dir, e.Name())); ok && rec.Filename != filename {
			continue
		}
		if _, err := s.revertDraft(filename); err != nil {
			slog.Error("driver draft left by a restart could not be reverted", "filename", filename, "err", err)
			s.retryRevert(filename, 0, err)
			continue
		}
		slog.Info("reverted driver draft left by a restart", "filename", filename)
	}
}

// validateDraftSource refuses a draft before it can reach the overlay: it must
// compile, and it must still be the driver whose slot it is taking.
func validateDraftSource(source string, entry *drivers.CatalogEntry) (drivers.CatalogEntry, error) {
	L := lua.NewState()
	defer L.Close()
	if _, err := L.LoadString(source); err != nil {
		return drivers.CatalogEntry{}, fmt.Errorf("the draft does not compile: %w", err)
	}
	tmp, err := os.CreateTemp("", "ftw-draft-*.lua")
	if err != nil {
		return drivers.CatalogEntry{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(source); err != nil {
		tmp.Close()
		return drivers.CatalogEntry{}, err
	}
	tmp.Close()
	meta, err := drivers.ParseCatalogFile(tmp.Name())
	if err != nil {
		return drivers.CatalogEntry{}, err
	}
	if entry.ID != "" && meta.ID != entry.ID {
		return drivers.CatalogEntry{}, fmt.Errorf("the draft declares id %q, but this is %q", meta.ID, entry.ID)
	}
	return meta, nil
}

func (s *Server) catalogEntryByID(id string) (*drivers.CatalogEntry, error) {
	if id == "" {
		return nil, errors.New("driver id is required")
	}
	catalog, err := drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), s.deps.DriverDir)
	if err != nil {
		return nil, err
	}
	for i := range catalog {
		if catalog[i].ID == id {
			return &catalog[i], nil
		}
	}
	return nil, errors.New("no driver with that id")
}

func driverFilename(entry *drivers.CatalogEntry) string {
	if entry.Filename != "" {
		return filepath.Base(entry.Filename)
	}
	return filepath.Base(entry.Path)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// replaceFile writes through a temporary file in the same directory and renames
// it into place.
//
// Writing to the path directly fails when the file is owned by someone else,
// which is the normal case for an operator's own override: they copy it in as
// themselves, while the gateway runs as its own user. Rename needs write
// permission on the directory, not on the file -- and it is atomic, so a
// driver can never be caught half-written.
func replaceFile(path string, content []byte) error {
	return replaceFileMode(path, content, 0o644)
}

// replaceFileMode is replaceFile with a mode. It syncs the file before the
// rename and the folder after it, so a power cut leaves the old file or the
// new one, never an empty one.
func replaceFileMode(path string, content []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	if folder, err := os.Open(dir); err == nil {
		_ = folder.Sync()
		_ = folder.Close()
	}
	return nil
}

// writeDraftRecordFile replaces a draft record in one step.
func writeDraftRecordFile(path string, record draftRecord) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return replaceFileMode(path, raw, 0o600)
}

// restartDriversUsing points every configured driver with this filename at
// whichever overlay now holds it, and restarts it.
//
// The overlay search runs once, when the config is loaded, so cfg.Lua is an
// absolute path into the overlay that answered back then. Writing a draft into
// the user overlay does not move it — the driver would restart against the
// file it was already running. This is the same repointing the managed
// installer does when it activates an artifact.
func (s *Server) restartDriversUsing(ctx context.Context, filename string) error {
	return s.restartSelectedDriverUsing(ctx, filename, "")
}

func (s *Server) restartSelectedDriverUsing(ctx context.Context, filename, selected string) error {
	target := s.resolveOverlayPath(filename)
	if target == "" {
		return fmt.Errorf("no copy of %s is on disk", filename)
	}
	s.deps.CfgMu.Lock()
	if selected != "" {
		count := 0
		for _, d := range s.deps.Cfg.Drivers {
			if filepath.Base(d.Lua) == filename {
				if d.Name != selected || d.Disabled {
					s.deps.CfgMu.Unlock()
					return errors.New("the selected driver is shared or its configuration changed")
				}
				count++
			}
		}
		if count != 1 {
			s.deps.CfgMu.Unlock()
			return errors.New("the selected driver is no longer configured")
		}
	}
	var affected []config.Driver
	for i := range s.deps.Cfg.Drivers {
		if filepath.Base(s.deps.Cfg.Drivers[i].Lua) != filename {
			continue
		}
		s.deps.Cfg.Drivers[i].Lua = target
		affected = append(affected, s.deps.Cfg.Drivers[i])
	}
	s.deps.CfgMu.Unlock()
	for _, d := range affected {
		if err := s.restartDriverWithBatterySoCBounds(ctx, d); err != nil {
			return fmt.Errorf("restart driver %s: %w", d.Name, err)
		}
	}
	return nil
}

// resolveOverlayPath answers with the file the driver resolver would pick,
// searching the overlays in the order it uses them.
func (s *Server) resolveOverlayPath(filename string) string {
	return firstDriverFile(filename, s.deps.UserDriverDir, s.managedDriverDir(), s.deps.DriverDir)
}

// releasedDriverPath is resolveOverlayPath without the owner's own file.
func (s *Server) releasedDriverPath(filename string) string {
	return firstDriverFile(filename, s.managedDriverDir(), s.deps.DriverDir)
}

func firstDriverFile(filename string, dirs ...string) string {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, filename)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}
