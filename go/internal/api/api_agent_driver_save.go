package api

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"github.com/srcfl/ftw/go/internal/drivers"
)

var labNewDriverID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// saveLabDriver registers a new local file without touching the live binding.
func (s *Server) saveLabDriver(w http.ResponseWriter, d *labDraft) {
	dir := s.deps.UserDriverDir
	if dir == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Local drivers are unavailable on this FTW installation."})
		return
	}
	entry, err := validateDraftSource(d.source, &drivers.CatalogEntry{})
	if err != nil || !labNewDriverID.MatchString(entry.ID) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "The driver needs valid Lua and a new driver ID with letters, digits, hyphens or underscores."})
		return
	}
	if !s.driverUpdateMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Wait for the current driver update."})
		return
	}
	defer s.driverUpdateMu.Unlock()
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		defer s.deps.CfgMu.RUnlock()
	}
	if s.deps.Cfg != nil {
		for _, device := range s.deps.Cfg.Drivers {
			if filepath.Base(device.Lua) == entry.ID+".lua" {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "A configured device already uses this file name."})
				return
			}
		}
	}
	catalog, err := drivers.LoadCatalogMulti(dir, s.managedDriverDir(), s.deps.DriverDir)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "FTW could not check for existing drivers."})
		return
	}
	for _, existing := range catalog {
		if existing.ID == entry.ID {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "This ID already exists. Use the temporary live trial for a change to an existing driver."})
			return
		}
	}
	store := func() error {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
		temp, err := os.CreateTemp(dir, ".assistant-*")
		if err != nil {
			return err
		}
		defer os.Remove(temp.Name())
		_, writeErr := temp.WriteString(d.source)
		closeErr := temp.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		// Link publishes the complete file and refuses to replace one that
		// appeared after the catalog check.
		return os.Link(temp.Name(), filepath.Join(dir, entry.ID+".lua"))
	}
	if err := store(); err != nil {
		if os.IsExist(err) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "A local file already uses this ID."})
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "FTW could not save the tested driver."})
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"driver_id": entry.ID})
}
