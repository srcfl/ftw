package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/nativeupdate"
	"github.com/srcfl/ftw/go/internal/state"
)

// Before a fix trial starts, Core copies the box's settings aside: the seed
// file and the settings document in the database. When the trial ends
// without keep, the next Core start puts them back before it loads them.
// History and other data the fix wrote stay. Fix patches may not change
// this file.

const fixSettingsFile = "fix-settings.json"

type fixSettings struct {
	Tag     string    `json:"tag"`
	SavedAt time.Time `json:"saved_at"`
	// HasSeed says the seed file existed; Seed holds its bytes.
	HasSeed bool   `json:"has_seed"`
	Seed    []byte `json:"seed,omitempty"`
	// Settings is the settings document, when a database holds it.
	Settings *state.Configuration `json:"settings,omitempty"`
}

func fixSettingsPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), fixSettingsFile)
}

// saveFixSettings copies the settings aside for fix tag. It replaces an
// older copy.
func saveFixSettings(configPath, tag string) error {
	saved := fixSettings{Tag: tag, SavedAt: time.Now().UTC()}
	data, err := os.ReadFile(configPath)
	switch {
	case err == nil:
		saved.HasSeed, saved.Seed = true, data
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	database, err := config.SettingsDatabase(configPath)
	if err != nil {
		return err
	}
	if database != "" {
		doc, err := state.ReadConfiguration(database)
		if err != nil {
			return err
		}
		saved.Settings = &doc
	}
	encoded, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return writeFileSynced(fixSettingsPath(configPath), encoded, 0o600)
}

// restoreFixSettings runs before Core loads its settings, outside a fix
// trial. It puts the copy back when the trial it was made for ran and ended
// without keep, and removes a copy nothing needs. It reports whether it put
// settings back.
func restoreFixSettings(root, configPath string) bool {
	path := fixSettingsPath(configPath)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		slog.Error("settings from before a fix trial could not be read", "err", err)
		return false
	}
	var saved fixSettings
	if err := json.Unmarshal(data, &saved); err != nil || !nativeupdate.ValidFixTag(saved.Tag) {
		slog.Error("settings from before a fix trial are unreadable; removing them", "err", err)
		_ = os.Remove(path)
		return false
	}
	var record *nativeupdate.Fix
	if root != "" {
		if record, err = (nativeupdate.Manager{Root: root}).ReadFix(); err != nil {
			slog.Error("fix trial record could not be read; settings stay as they are", "err", err)
			return false
		}
	}
	restored := false
	switch {
	case record != nil && record.Tag == saved.Tag &&
		(record.State == nativeupdate.FixPrepared || record.State == nativeupdate.FixRunning):
		return false // the trial has not ended
	case record == nil || record.Tag != saved.Tag || record.State != nativeupdate.FixEnded ||
		record.StartedAt.IsZero() || !record.KeptAt.IsZero():
		// Kept, never started, or a copy for another fix: nothing to put back.
	default:
		if err := putBackFixSettings(configPath, saved); err != nil {
			slog.Error("settings from before the fix trial could not be put back; trying again at the next start",
				"fix", saved.Tag, "err", err)
			return false
		}
		restored = true
		slog.Warn("fix trial ended without keep; settings from before it are back",
			"fix", saved.Tag, "result", record.Result, "saved_at", saved.SavedAt)
	}
	if err := os.Remove(path); err != nil {
		slog.Warn("settings copy from a fix trial could not be removed", "err", err)
	}
	return restored
}

func putBackFixSettings(configPath string, saved fixSettings) error {
	if saved.HasSeed {
		current, err := os.ReadFile(configPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err != nil || !bytes.Equal(current, saved.Seed) {
			mode := os.FileMode(0o600)
			if info, err := os.Stat(configPath); err == nil {
				mode = info.Mode().Perm()
			}
			if err := writeFileSynced(configPath, saved.Seed, mode); err != nil {
				return err
			}
		}
	}
	if saved.Settings == nil {
		return nil
	}
	// The seed names the database; read it again now the seed is back.
	database, err := config.SettingsDatabase(configPath)
	if err != nil {
		return err
	}
	if database == "" {
		return fmt.Errorf("the seed at %s names no settings database", configPath)
	}
	_, err = state.RestoreConfiguration(database, *saved.Settings)
	return err
}

// writeFileSynced replaces path in one rename and syncs it.
func writeFileSynced(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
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
	if err := os.Rename(name, path); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}
