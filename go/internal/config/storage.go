package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"gopkg.in/yaml.v3"
)

// storedSettings carries the hash outside Config's public JSON shape. The EV
// credential is already part of Config and MaskSecrets removes it from reads.
type storedSettings struct {
	Config          *Config `json:"config"`
	LANPasswordHash string  `json:"lan_password_hash,omitempty"`
	YAMLSourceHash  string  `json:"yaml_source_hash,omitempty"`
}

func (s *storedSettings) UnmarshalJSON(raw []byte) error {
	var doc struct {
		Config          json.RawMessage `json:"config"`
		LANPasswordHash string          `json:"lan_password_hash"`
		YAMLSourceHash  string          `json:"yaml_source_hash"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if len(doc.Config) == 0 || bytes.Equal(bytes.TrimSpace(doc.Config), []byte("null")) {
		return errors.New("stored settings have no config")
	}
	cfg := new(Config)
	if err := DecodeJSON(doc.Config, cfg); err != nil {
		return err
	}
	*s = storedSettings{Config: cfg, LANPasswordHash: doc.LANPasswordHash, YAMLSourceHash: doc.YAMLSourceHash}
	return nil
}

func decodeStored(c state.Configuration, database, baseDir string) (*Config, error) {
	var doc storedSettings
	if err := json.Unmarshal(c.Document, &doc); err != nil {
		return nil, fmt.Errorf("decode settings: %w", err)
	}
	if doc.Config == nil {
		return nil, errors.New("stored settings have no config")
	}
	cfg := doc.Config
	cfg.ConfigDatabase = database
	cfg.Revision = c.Revision
	cfg.LANPasswordHash = doc.LANPasswordHash
	var legacy struct {
		Config retiredDriverSettings `json:"config"`
	}
	_ = json.Unmarshal(c.Document, &legacy)
	cfg.dropRetired(legacy.Config)
	var legacyControl struct {
		Config retiredControlSettings `json:"config"`
	}
	_ = json.Unmarshal(c.Document, &legacyControl)
	cfg.applyRetiredControl(legacyControl.Config)
	cfg.noteOldFuseMargin()
	// This is the same typed config that was validated on save. Do not apply new
	// defaults during a storage-only reload: nil, false and zero stay distinct.
	// The only exception is the site timings, which have no meaning at zero.
	cfg.Site.FillUnsetTimings()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("stored settings: %w", err)
	}
	cfg.ResolveDriverPaths(baseDir)
	return cfg, nil
}

func restoredFromSnapshot(st *state.Store) bool {
	for _, ev := range st.HealEvents() {
		if ev.Tier == "state" && ev.Action == "restored" {
			return true
		}
	}
	return false
}

// HealSettingsDatabase runs state.HealBeforeLoad on the database a seed file
// names. Boot calls it before Load, which reads settings before state.Open.
func HealSettingsDatabase(path string) (*state.HealEvent, error) {
	database, err := SettingsDatabase(path)
	if err != nil || database == "" {
		return nil, nil // the seed holds the settings, or Load reports the error
	}
	return state.HealBeforeLoad(database)
}

// SettingsDatabase returns the database that holds the live settings for
// the seed at path, or "" when the seed itself holds them.
func SettingsDatabase(path string) (string, error) {
	database := filepath.Join(filepath.Dir(path), "state.db")
	data, err := os.ReadFile(path)
	if err == nil {
		var source struct {
			Database string `yaml:"config_database"`
		}
		if yaml.Unmarshal(data, &source) != nil || source.Database == "" {
			return "", nil
		}
		database = source.Database
		if !filepath.IsAbs(database) {
			database = filepath.Join(filepath.Dir(path), database)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return filepath.Abs(database)
}

func loadStored(database, baseDir string) (*Config, error) {
	doc, err := state.ReadConfiguration(database)
	if err != nil {
		return nil, err
	}
	return decodeStored(doc, database, baseDir)
}

// loadSettingsBesideSeed reads live Settings from state.db next to the seed.
// Schema 2 stores Settings in SQLite; a missing leftover YAML is not first-run.
func loadSettingsBesideSeed(seedPath string) (*Config, bool) {
	database, err := filepath.Abs(filepath.Join(filepath.Dir(seedPath), "state.db"))
	if err != nil {
		return nil, false
	}
	cfg, err := loadStored(database, filepath.Dir(seedPath))
	if err != nil {
		return nil, false
	}
	return cfg, true
}

// InitializeStorage imports YAML once, then records the database location in
// the seed file. If a crash interrupted this last step, reuse the committed
// document instead of importing the old YAML again. A recovered database must
// still contain the exact settings revision loaded before state.Open, unless
// state.Open restored it from an older snapshot: then the snapshot's settings
// run and /api/health reports the step back.
func InitializeStorage(path, database string, cfg *Config, st *state.Store) (*Config, error) {
	database, err := filepath.Abs(database)
	if err != nil {
		return nil, err
	}
	if err := protectSettingsDatabase(database); err != nil {
		return nil, err
	}
	doc, found, err := st.Configuration()
	if err != nil {
		return nil, err
	}
	if cfg.ConfigDatabase != "" {
		rolledBack := found && doc.Revision < cfg.Revision && restoredFromSnapshot(st)
		if !found || (doc.Revision != cfg.Revision && !rolledBack) {
			return nil, errors.New("database recovery lost current settings; restore a full backup")
		}
		current, err := decodeStored(doc, database, filepath.Dir(path))
		if err != nil {
			return nil, err
		}
		if rolledBack {
			// The next boot would load the snapshot's settings anyway; run them
			// now instead of exiting, and say so.
			st.RecordHealEvent(state.HealEvent{Tier: "state", Action: "restored", AtMs: time.Now().UnixMilli(),
				Detail: fmt.Sprintf("state.db was corrupt — restored from last snapshot; settings went back from revision %d to %d", cfg.Revision, doc.Revision)})
			cfg = current
		}
		if !reflect.DeepEqual(cfg, current) {
			return nil, errors.New("database recovery changed current settings; restore a full backup")
		}
		if _, err := os.Lstat(path); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("stat config seed: %w", err)
			}
			if err := writeSettingsLocator(path, database, current, nil); err != nil {
				return nil, err
			}
		}
		return cfg, nil
	}
	rawSeed, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return nil, fmt.Errorf("read config seed: %w", readErr)
	}
	sourceHash := ""
	if readErr == nil {
		sourceHash = fmt.Sprintf("%x", sha256.Sum256(rawSeed))
	}
	var saved storedSettings
	if found {
		if err := json.Unmarshal(doc.Document, &saved); err != nil {
			return nil, fmt.Errorf("decode settings source: %w", err)
		}
	}
	// A rolled-back Core removes the unknown locator when it saves YAML.
	// Distinguish that new save from an import interrupted before publication:
	// the latter still has the exact source bytes committed with the document.
	// A wizard or leftover seed is not that save — keep live Settings.
	legacySave := found && saved.YAMLSourceHash != "" && sourceHash != "" && saved.YAMLSourceHash != sourceHash && legacyCoreSave(rawSeed)
	if found && !legacySave {
		cfg, err = decodeStored(doc, database, filepath.Dir(path))
		if err != nil {
			return nil, err
		}
		if wizardOrDefaultSeed(rawSeed) {
			rawSeed = nil
		}
	} else {
		if cfg.EVCharger != nil {
			password, _, err := st.ConfigValue("ev_charger_password")
			if err != nil {
				return nil, err
			}
			cfg.EVCharger.Password = password
		}
		cfg.LANPasswordHash, _, err = st.ConfigValue("lan_auth_password")
		if err != nil {
			return nil, err
		}
		cfg.ConfigDatabase = database
		if found {
			cfg.Revision = doc.Revision
		}
		if err := saveStored(st, path, cfg, sourceHash); err != nil {
			return nil, err
		}
	}
	if err := writeSettingsLocator(path, database, cfg, rawSeed); err != nil {
		return nil, err
	}
	return cfg, nil
}

func writeSettingsLocator(path, database string, cfg *Config, rawSeed []byte) error {
	seed := *cfg
	if relative, err := filepath.Rel(filepath.Dir(path), database); err == nil {
		seed.ConfigDatabase = relative
	}
	if err := recordSettingsDatabase(path, &seed, rawSeed); err != nil {
		return fmt.Errorf("record settings database: %w", err)
	}
	return nil
}

// leftoverSeedHeader is written onto the import seed so operators and an older
// Core can tell the file is a locator, not live Settings.
const leftoverSeedHeader = "# Settings live in SQLite. Use FTW Settings to change them.\n# This file keeps the original import for an older Core after rollback.\n"

func legacyCoreSave(raw []byte) bool {
	if len(raw) == 0 || bytes.Contains(raw, []byte("Settings live in SQLite")) {
		return false
	}
	var source struct {
		Database string `yaml:"config_database"`
	}
	if err := yaml.Unmarshal(raw, &source); err != nil || source.Database != "" {
		return false
	}
	return !wizardOrDefaultSeed(raw)
}

func wizardOrDefaultSeed(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var probe struct {
		Site struct {
			ControlIntervalS     int     `yaml:"control_interval_s"`
			SlewRateW            float64 `yaml:"slew_rate_w"`
			MinDispatchIntervalS int     `yaml:"min_dispatch_interval_s"`
		} `yaml:"site"`
	}
	if err := yaml.Unmarshal(raw, &probe); err != nil {
		return false
	}
	// Every setup guide up to 0.175 wrote 5 / 500 / 5, and an older Core
	// still does after a rollback. The guide now writes Core's defaults,
	// 2 / 3000 / 2, which an older Core also saves for an untuned home, so
	// they cannot mark a guide seed: that save must still import. A new
	// guide never writes beside a state.db (saveInitialConfig).
	return probe.Site.ControlIntervalS == 5 && probe.Site.SlewRateW == 500 && probe.Site.MinDispatchIntervalS == 5
}

func SaveStored(st *state.Store, path string, cfg *Config) error {
	return saveStored(st, path, cfg, "")
}

// SaveStoredWithValues commits a settings change and its companion records
// in the same SQLite transaction, for example a setup commit receipt.
func SaveStoredWithValues(st *state.Store, path string, cfg *Config, values map[string]string) error {
	return saveStoredValues(st, path, cfg, "", values, nil, nil)
}

// DropRetiredSettings rewrites stored settings that still carry settings of a
// removed feature. Ask why kept an OpenRouter key there; nothing reads it, so
// it must not stay in state.db and every backup. Device Support repositories,
// driver control opt-ins and battery weights no longer do anything, and
// planner.use_energy_dispatch is now planner.legacy_dispatch, and planner.mode
// cheap_charge is now passive_arbitrage. Saving the typed Config, which loading
// already cleaned, writes the document without them. It names what it removed.
func DropRetiredSettings(st *state.Store, path string, cfg *Config) ([]string, error) {
	current, found, err := st.Configuration()
	if err != nil || !found {
		return nil, err
	}
	var saved struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(current.Document, &saved); err != nil {
		return nil, err
	}
	removed := append(storedRetiredSettings(saved.Config), storedRetiredControl(saved.Config)...)
	if len(removed) == 0 {
		return nil, nil
	}
	return removed, SaveStored(st, path, cfg)
}

func saveStored(st *state.Store, path string, cfg *Config, sourceHash string) error {
	return saveStoredValues(st, path, cfg, sourceHash, nil, nil, nil)
}

// ErrReviewedConfigChanged means a save would differ from the reviewed document.
var ErrReviewedConfigChanged = errors.New("configuration changed after review; validate and review the returned draft again")

// SaveStoredReviewedWithValues checks the portable document after all save-time
// normalization, before committing either settings or companion records.
func SaveStoredReviewedWithValues(st *state.Store, path string, cfg *Config, values map[string]string, reviewedJSON []byte) error {
	return SaveStoredReviewedWithCheck(st, path, cfg, values, reviewedJSON, nil)
}

// SaveStoredReviewedWithCheck checks authority after all save preparation,
// immediately before committing the reviewed settings and companion records.
func SaveStoredReviewedWithCheck(st *state.Store, path string, cfg *Config, values map[string]string, reviewedJSON []byte, beforeSave func() error) error {
	if len(reviewedJSON) == 0 {
		return errors.New("reviewed configuration is required")
	}
	return saveStoredValues(st, path, cfg, "", values, reviewedJSON, beforeSave)
}

func saveStoredValues(st *state.Store, path string, cfg *Config, sourceHash string, values map[string]string, reviewedJSON []byte, beforeSave func() error) error {
	if cfg.ConfigDatabase == "" {
		return errors.New("settings database is not initialized")
	}
	if err := protectSettingsDatabase(cfg.ConfigDatabase); err != nil {
		return err
	}
	// Moving history is an offline operation, not a settings save that starts a
	// new, empty database on the next boot.
	var previous *Config
	if current, found, err := st.Configuration(); err != nil {
		return err
	} else if found {
		if sourceHash == "" {
			var saved storedSettings
			if err := json.Unmarshal(current.Document, &saved); err != nil {
				return err
			}
			sourceHash = saved.YAMLSourceHash
		}
		old, err := decodeStored(current, cfg.ConfigDatabase, filepath.Dir(path))
		if err != nil {
			return err
		}
		previous = old
		oldPath, newPath := "", ""
		if old.State != nil {
			oldPath = old.State.Path
		}
		if cfg.State != nil {
			newPath = cfg.State.Path
		}
		if oldPath != newPath {
			return errors.New("move the state database offline; its path cannot change in Settings")
		}
	}
	if err := assignCredentialOwners(cfg, previous); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	portable := *cfg
	portable.Drivers = append([]Driver(nil), cfg.Drivers...)
	portable.UnresolveDriverPaths(filepath.Dir(path))
	if reviewedJSON != nil {
		actual, err := json.Marshal(&portable)
		if err != nil {
			return err
		}
		if !bytes.Equal(actual, reviewedJSON) {
			return ErrReviewedConfigChanged
		}
	}
	raw, err := json.Marshal(storedSettings{Config: &portable, LANPasswordHash: cfg.LANPasswordHash, YAMLSourceHash: sourceHash})
	if err != nil {
		return err
	}
	password := ""
	if cfg.EVCharger != nil {
		password = cfg.EVCharger.Password
	}
	storedSecrets, err := st.LoadConfigByPrefix("driver_secret")
	if err != nil {
		return err
	}
	credentials, err := collectDriverSecretCredentials(cfg, previous, storedSecrets)
	if err != nil {
		return err
	}
	credentials["ev_charger_password"] = password
	credentials["lan_auth_password"] = cfg.LANPasswordHash
	for key, value := range values {
		if _, credential := credentials[key]; credential || key == "settings/config_v1" {
			return errors.New("companion settings record conflicts with configuration or credentials")
		}
		credentials[key] = value
	}
	if beforeSave != nil {
		if err := beforeSave(); err != nil {
			return err
		}
	}
	revision, err := st.SaveConfiguration(raw, cfg.Revision, credentials)
	if err != nil {
		return err
	}
	cfg.Revision = revision
	return nil
}

func recordSettingsDatabase(path string, cfg *Config, raw []byte) error {
	if len(raw) == 0 {
		return SaveAtomic(path, cfg)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("config seed must be a YAML mapping")
	}
	root := document.Content[0]
	value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: cfg.ConfigDatabase}
	found := false
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "config_database" {
			root.Content[i+1], found = value, true
			break
		}
	}
	if !found {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "config_database"}, value)
	}
	data, err := yaml.Marshal(&document)
	if err != nil {
		return err
	}
	if !bytes.Contains(data, []byte("Settings live in SQLite")) {
		data = append([]byte(leftoverSeedHeader), data...)
	}
	return writeConfigAtomic(defaultDurableWriter, path, data)
}

// ExportStored writes portable YAML from a database snapshot. Its database
// reference is relative to the seed file at the restore destination.
func ExportStored(path string, configuration state.Configuration, database string) error {
	var doc storedSettings
	if err := json.Unmarshal(configuration.Document, &doc); err != nil {
		return err
	}
	if doc.Config == nil {
		return errors.New("stored settings have no config")
	}
	doc.Config.ConfigDatabase = database
	return SaveAtomic(path, doc.Config)
}

func protectSettingsDatabase(database string) error {
	for _, path := range []string{database, database + "-wal", database + "-shm"} {
		if err := restrictConfigFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("protect settings database: %w", err)
		}
	}
	return nil
}
