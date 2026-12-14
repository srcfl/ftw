package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

// An owner's own driver file, put there by hand or by keeping a draft, runs
// ahead of every version FTW has for as long as it is there. Leaving it moves
// it aside, so the owner can run it again. FTW never deletes it.
const ownFileDirName = ".ftw-own"

// ownDriverFile is what the version picker shows about the owner's own file.
// Next is what runs instead when it is moved aside, empty when nothing would.
type ownDriverFile struct {
	Running     bool   `json:"running"`
	SetAside    bool   `json:"set_aside"`
	NextVersion string `json:"next_version,omitempty"`
	NextSource  string `json:"next_source,omitempty"`
}

func (s *Server) ownFilePaths(filename string) (live, aside string) {
	return filepath.Join(s.deps.UserDriverDir, filename),
		filepath.Join(s.deps.UserDriverDir, ownFileDirName, filename+".aside")
}

// ownFileName finds the file the owner's copy of a driver has. logicalPath
// settles it when several files declare the same driver ID.
func (s *Server) ownFileName(id, logicalPath string) (string, error) {
	if s.deps.UserDriverDir == "" {
		return "", errors.New("custom drivers are not enabled on this gateway")
	}
	catalog, err := drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), s.deps.DriverDir)
	if err != nil {
		return "", err
	}
	found, rank := "", 0
	for i := range catalog {
		if id == "" || catalog[i].ID != id || logicalPath != "" && catalog[i].Path != logicalPath {
			continue
		}
		name := driverFilename(&catalog[i])
		live, aside := s.ownFilePaths(name)
		switch {
		case rank < 3 && fileExists(live):
			found, rank = name, 3
		case rank < 2 && fileExists(aside):
			found, rank = name, 2
		case rank < 1:
			found, rank = name, 1
		}
	}
	if found == "" {
		return "", errors.New("no driver with that id")
	}
	return found, nil
}

// ownFile describes the owner's own file for a driver, or nil when there is
// none, running or set aside.
func (s *Server) ownFile(id string) *ownDriverFile {
	filename, err := s.ownFileName(id, "")
	if err != nil {
		return nil
	}
	live, aside := s.ownFilePaths(filename)
	own := &ownDriverFile{Running: fileExists(live), SetAside: fileExists(aside)}
	if !own.Running && !own.SetAside {
		return nil
	}
	if next := s.releasedDriverPath(filename); own.Running && next != "" {
		own.NextSource = s.driverOrigin(next)
		if entry, err := drivers.ParseCatalogFile(next); err == nil {
			own.NextVersion = entry.Version
		}
	}
	return own
}

// handleOwnFileSetAside goes from the owner's own file back to the version
// FTW has.
func (s *Server) handleOwnFileSetAside(w http.ResponseWriter, r *http.Request) {
	s.switchOwnFile(w, r, "set_aside", func(filename string) *draftError {
		live, _ := s.ownFilePaths(filename)
		if !fileExists(live) {
			return &draftError{409, "", "Your own file does not run for this driver."}
		}
		if s.releasedDriverPath(filename) == "" {
			return &draftError{409, "", "FTW has no other copy of this driver. Download a version first, or choose another driver for the device."}
		}
		return nil
	}, s.setOwnFileAside, s.putOwnFileBack)
}

// handleOwnFileUse runs the owner's own file again after it was set aside.
func (s *Server) handleOwnFileUse(w http.ResponseWriter, r *http.Request) {
	s.switchOwnFile(w, r, "use_own", func(filename string) *draftError {
		live, aside := s.ownFilePaths(filename)
		if fileExists(live) {
			return &draftError{409, "", "Your own file already runs for this driver."}
		}
		if !fileExists(aside) {
			return &draftError{409, "", "FTW has no saved file of yours for this driver."}
		}
		return nil
	}, s.putOwnFileBack, s.setOwnFileAside)
}

// switchOwnFile moves the owner's file and restarts the devices that use it.
// When one does not start, move is undone and they go back to what they ran.
func (s *Server) switchOwnFile(w http.ResponseWriter, r *http.Request, action string, check func(string) *draftError, move, undo func(string) error) {
	if s.deps.UserDriverDir == "" || s.deps.Registry == nil {
		writeJSON(w, 503, map[string]string{"error": "custom drivers are not enabled on this gateway"})
		return
	}
	var body struct {
		LogicalPath string `json:"logical_path"`
	}
	if r.ContentLength > 0 {
		if err := readJSON(r, &body); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if !s.driverUpdateMu.TryLock() {
		writeJSON(w, 409, map[string]string{"error": "another driver update is in progress"})
		return
	}
	defer s.driverUpdateMu.Unlock()
	s.configWriteMu.Lock()
	defer s.configWriteMu.Unlock()

	id := r.PathValue("id")
	filename, err := s.ownFileName(id, body.LogicalPath)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	if _, _, record := s.draftPaths(filename); fileExists(record) {
		writeJSON(w, 409, map[string]string{"error": "A draft is running on this driver. Keep it or put it back first."})
		return
	}
	if refused := check(filename); refused != nil {
		writeJSON(w, refused.status, map[string]string{"error": refused.message})
		return
	}
	started, from := time.Now(), s.resolvedDriverLabel(filename)
	fail := func(status int, message string) {
		s.recordDriverUpdate(id, action, from, "", "failed", message, started)
		writeJSON(w, status, map[string]string{"error": message})
	}
	if err := move(filename); err != nil {
		fail(500, fmt.Sprintf("FTW could not move the driver file: %v", err))
		return
	}
	if err := s.restartDriversUsing(r.Context(), filename); err != nil {
		recovery, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
		defer cancel()
		message := "The driver did not start, so FTW put the previous one back: " + err.Error()
		recoveryErr := undo(filename)
		if recoveryErr == nil {
			recoveryErr = s.restartDriversUsing(recovery, filename)
		}
		if recoveryErr != nil {
			slog.Error("own driver file: the previous driver did not come back", "driver", id, "err", recoveryErr)
			message = "The driver did not start, and FTW could not restart the previous one. Check Devices. " + err.Error()
		}
		fail(502, message)
		return
	}
	to := s.resolvedDriverLabel(filename)
	slog.Info("driver file switched", "action", action, "driver", id, "from", from, "to", to)
	s.recordDriverUpdate(id, action, from, to, "succeeded", "", started)
	writeJSON(w, 200, map[string]any{"status": action, "driver_id": id, "running": to, "own_file": s.ownFile(id)})
}

// setOwnFileAside moves the running file out of the way. An older file
// already there is kept under its digest unless it is the same.
func (s *Server) setOwnFileAside(filename string) error {
	live, aside := s.ownFilePaths(filename)
	if err := os.MkdirAll(filepath.Dir(aside), 0o750); err != nil {
		return err
	}
	if older, err := os.ReadFile(aside); err == nil {
		if current, err := os.ReadFile(live); err != nil || !bytes.Equal(older, current) {
			digest := sha256.Sum256(older)
			if err := os.Rename(aside, aside+"-"+hex.EncodeToString(digest[:6])); err != nil {
				return err
			}
		}
	}
	return os.Rename(live, aside)
}

func (s *Server) putOwnFileBack(filename string) error {
	live, aside := s.ownFilePaths(filename)
	return os.Rename(aside, live)
}

// resolvedDriverLabel names what runs for a file: its version, or that it is
// the owner's own.
func (s *Server) resolvedDriverLabel(filename string) string {
	path := s.resolveOverlayPath(filename)
	if path == "" || s.driverOrigin(path) == "local" {
		return "own file"
	}
	entry, _ := drivers.ParseCatalogFile(path)
	return entry.Version
}
