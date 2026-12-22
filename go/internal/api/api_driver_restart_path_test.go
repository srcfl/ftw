package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
)

// The owner runs a driver from a file of their own, installs the signed one
// beside it and moves their file away. Restart, and Off then On, must find
// the signed file; they kept the path found at start-up, and the driver
// stayed down until Core itself restarted (srcfl/ftw#840). With the owner's
// file in place a restart keeps running it.
func TestDriverRestartFindsAMovedScript(t *testing.T) {
	for _, tc := range []struct {
		name  string
		moved bool
		posts []string
	}{
		{"restart", true, []string{"restart"}},
		{"off and on", true, []string{"disable", "enable"}},
		{"restart with the file in place", false, []string{"restart"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDriverUpdateFixture(t, "stopped")
			user, managed := t.TempDir(), t.TempDir()
			savedUser, savedManaged, savedBundled := config.UserDriversDirOverride, config.ManagedDriversDirOverride, config.DriversDirOverride
			config.UserDriversDirOverride, config.ManagedDriversDirOverride, config.DriversDirOverride = user, managed, filepath.Dir(f.bundled)
			t.Cleanup(func() {
				config.UserDriversDirOverride, config.ManagedDriversDirOverride, config.DriversDirOverride = savedUser, savedManaged, savedBundled
			})
			own, signed := filepath.Join(user, "esphome_dsmr.lua"), filepath.Join(managed, "esphome_dsmr.lua")
			for path, version := range map[string]string{own: "1.0.2", signed: "1.0.3"} {
				if err := os.WriteFile(path, updateDriverLua(version, "P1-123", `host.emit("meter", {w=102})`), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			f.s.deps.Cfg.Drivers[0].Lua = own
			if err := f.s.deps.Registry.Add(t.Context(), f.s.deps.Cfg.Drivers[0]); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { f.s.deps.Registry.Remove("p1") })
			want := own
			if tc.moved {
				want = signed
				if err := os.Rename(own, own+".old"); err != nil {
					t.Fatal(err)
				}
			}
			for _, action := range tc.posts {
				w := httptest.NewRecorder()
				f.s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/drivers/p1/"+action, nil))
				if w.Code != http.StatusOK {
					t.Fatalf("%s: %d %s", action, w.Code, w.Body)
				}
			}
			if got := f.s.deps.Cfg.Drivers[0].Lua; got != want {
				t.Errorf("settings name %s, want %s", got, want)
			}
			if _, running := f.s.deps.Registry.PollInterval("p1"); !running {
				t.Error("the driver is not running")
			}
		})
	}
}
