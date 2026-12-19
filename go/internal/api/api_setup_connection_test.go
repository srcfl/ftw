package api

import (
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
)

// The running box holds each driver's Lua file as a resolved path, while
// the portable copy of the settings says drivers/<file>. Settings → Control's
// connection check must compare the site meter the way the box runs it, or a
// box whose meter is saved and measuring is told to save and measure it first.
func TestSetupConnectionComparesTheMeterAsTheBoxRunsIt(t *testing.T) {
	s, _ := planServer(t, nil)
	saved := config.DriversDirOverride
	config.DriversDirOverride = s.deps.DriverDir
	defer func() { config.DriversDirOverride = saved }()
	s.deps.Cfg.Drivers[0].Lua = filepath.Join(s.deps.DriverDir, "sunwise.lua")
	running := s.deps.Cfg.Drivers[0]
	s.deps.SetupControlReady = func(c *config.Config) error {
		if !reflect.DeepEqual(c.Drivers[0], running) {
			return errors.New("save and measure the selected site meter before enabling control")
		}
		return nil
	}
	w, got := setupCall(t, s, http.MethodPost, "/api/setup/connection", map[string]any{
		"fuse": map[string]any{"max_amps": 20, "phases": 3, "voltage": 230},
	})
	if w.Code != http.StatusOK || got["can_enable_control"] != true {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
