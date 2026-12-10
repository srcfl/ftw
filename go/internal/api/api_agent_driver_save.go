package api

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/drivers"
)

var labNewDriverID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// saveLabDriver adds a new local driver file without touching any device.
// A change to an existing driver goes through a trial instead.
func (s *Server) saveLabDriver(source string) (string, *labError) {
	dir := s.deps.UserDriverDir
	if dir == "" {
		return "", &labError{http.StatusUnprocessableEntity, labUnsupported, "This FTW installation has no local drivers."}
	}
	entry, err := labDeclarations(source, &drivers.CatalogEntry{})
	if err != nil {
		return "", &labError{http.StatusUnprocessableEntity, labInvalid, driverlab.Clip(redactDumpLog(err.Error()), driverlab.MaxErrorBytes)}
	}
	if !labNewDriverID.MatchString(entry.ID) {
		return "", &labError{http.StatusUnprocessableEntity, labInvalid, "The driver needs a new driver ID of lowercase letters, digits, hyphens or underscores."}
	}
	if !s.driverUpdateMu.TryLock() {
		return "", &labError{http.StatusConflict, labBusy, "Another driver update is running. Try again in a minute."}
	}
	defer s.driverUpdateMu.Unlock()
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		defer s.deps.CfgMu.RUnlock()
	}
	if s.deps.Cfg != nil {
		for _, device := range s.deps.Cfg.Drivers {
			if filepath.Base(device.Lua) == entry.ID+".lua" {
				return "", &labError{http.StatusConflict, labInvalid, "A configured device already uses this file name. Use trial to change its driver."}
			}
		}
	}
	// A local file shadows a bundled or channel file of the same name.
	if s.resolveOverlayPath(entry.ID+".lua") != "" {
		return "", &labError{http.StatusConflict, labInvalid, "A driver file with this name already exists. Use trial to change an existing driver on its device."}
	}
	catalog, err := drivers.LoadCatalogMulti(dir, s.managedDriverDir(), s.deps.DriverDir)
	if err != nil {
		return "", &labError{http.StatusServiceUnavailable, labFailed, "FTW could not check for existing drivers."}
	}
	for _, existing := range catalog {
		if existing.ID == entry.ID {
			return "", &labError{http.StatusConflict, labInvalid, "This driver ID already exists. Use trial to change an existing driver on its device."}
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
		_, writeErr := temp.WriteString(source)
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
			return "", &labError{http.StatusConflict, labInvalid, "A local file already uses this driver ID."}
		}
		return "", &labError{http.StatusInternalServerError, labFailed, "FTW could not save the driver."}
	}
	return entry.ID, nil
}
