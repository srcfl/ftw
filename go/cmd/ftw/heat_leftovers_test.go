package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/srcfl/ftw/go/internal/state"
)

// What the removed heat control stored goes, and nothing else does: the
// owner's own heat-twin.json and other stored settings stay.
func TestForgetHeatControlRemovesOnlyItsLeftovers(t *testing.T) {
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for key, value := range map[string]string{"thermaltwin/wiser/room_temp_c": "{}", "thermaltwin/hall": "{}", "loadmodel/x": "1"} {
		if err := st.SaveConfig(key, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range append([]string{"heat-twin.json"}, heatLeftoverFiles...) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	forgetHeatControl(st, dir)
	forgetHeatControl(st, dir) // a second start finds nothing and says nothing

	if left, err := st.LoadConfigByPrefix(heatLeftoverKeys); err != nil || len(left) != 0 {
		t.Errorf("thermal twins left: %v %v", left, err)
	}
	if v, ok := st.LoadConfig("loadmodel/x"); !ok || v != "1" {
		t.Errorf("another stored value went: %q %v", v, ok)
	}
	for _, name := range heatLeftoverFiles {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s left: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "heat-twin.json")); err != nil {
		t.Errorf("the owner's heat-twin.json went: %v", err)
	}
}
