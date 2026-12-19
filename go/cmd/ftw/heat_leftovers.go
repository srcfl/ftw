package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

// heatLeftoverKeys is the stored-config prefix the thermal twins kept their
// learned zones under, before Core stopped planning heat (VISION, "Comfort
// and heat").
const heatLeftoverKeys = "thermaltwin/"

// heatLeftoverFiles are what the heat control and the heat twin wrote beside
// the state database. heat-twin.json is the owner's own file and stays.
var heatLeftoverFiles = []string{"heat-shadow.jsonl", "heat-shadow.jsonl.1", "heat-twin-rows.jsonl"}

// forgetHeatControl removes what the removed heat control left behind. Nothing
// reads it, and the shadow log alone could hold 64 MB on an SD card. A heat
// section in the settings is dropped when they load (config.Parse).
func forgetHeatControl(st interface {
	LoadConfigByPrefix(prefix string) (map[string]string, error)
	DeleteConfig(key string) error
}, dataDir string) {
	if st != nil {
		keys, err := st.LoadConfigByPrefix(heatLeftoverKeys)
		if err != nil {
			slog.Warn("could not list the old thermal twins; nothing reads them", "err", err)
		}
		for key := range keys {
			if err := st.DeleteConfig(key); err != nil {
				slog.Warn("could not delete an old thermal twin; nothing reads it", "key", key, "err", err)
			}
		}
	}
	if dataDir == "" {
		return
	}
	for _, name := range heatLeftoverFiles {
		if err := os.Remove(filepath.Join(dataDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("could not delete an old heat file; nothing reads it", "file", name, "err", err)
		}
	}
}
