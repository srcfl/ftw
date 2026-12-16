package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/state"
	"gopkg.in/yaml.v3"
)

// oldSettingsYAML holds settings of features FTW has removed, as an old
// config.yaml or a restored backup may still carry them.
const oldSettingsYAML = `
site:
  name: Old box
fuse:
  max_amps: 16
drivers:
  - name: inverter
    lua: drivers/sungrow.lua
    is_site_meter: true
    capabilities:
      modbus:
        host: 192.168.1.10
    control:
      enabled: true
      package_id: com.sourceful.driver.sungrow
caldav:
  enabled: true
  password: old-calendar-secret
  poll_interval_s: -1
assistant:
  enabled: true
  api_key: sk-or-v1-secret
planner:
  enabled: true
  a_key_no_release_had: true
state:
  path: state.db
device_repository:
  enabled: true
  repositories:
    - id: device-support
      format: sourceful.driver-index/v1
      manifest_url: https://packages.example/index.json
      enabled: true
      trusted_keys:
        sourceful-1: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
    - id: custom
      manifest_url: https://drivers.example/manifest.json
      enabled: true
      trusted_keys:
        test: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
`

func checkOldSettingsAreGone(t *testing.T, cfg *Config) {
	t.Helper()
	if repos := cfg.DeviceRepository.Repositories; len(repos) != 1 || repos[0].ID != "custom" {
		t.Fatalf("driver sources = %+v; want only the one FTW can read", repos)
	}
	if len(cfg.Retired) != 1 || !strings.Contains(cfg.Retired[0], `"device-support"`) {
		t.Fatalf("notices = %q; want one naming the dropped source", cfg.Retired)
	}
	if len(cfg.LoadWarnings) != 0 {
		t.Fatalf("warnings = %q; want none", cfg.LoadWarnings)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"caldav", "old-calendar-secret", "assistant", "sk-or-v1-secret", "com.sourceful.driver",
		"a_key_no_release_had", retiredDriverRepositoryFormat} {
		if strings.Contains(string(raw), old) {
			t.Errorf("loaded settings still carry %q", old)
		}
	}
}

// Core must start with an old config.yaml, and with a settings document an
// old Core saved.
func TestOldSettingsDoNotStopCore(t *testing.T) {
	dir := t.TempDir()
	path, database := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "state.db")
	if err := os.WriteFile(path, []byte(oldSettingsYAML), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("an old config.yaml stopped Core: %v", err)
	}
	checkOldSettingsAreGone(t, cfg)
	st, err := state.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := InitializeStorage(path, database, cfg, st); err != nil {
		t.Fatal(err)
	}

	// The same settings in the stored document.
	current, _, err := st.Configuration()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(current.Document, &doc); err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	if err := yaml.Unmarshal([]byte(oldSettingsYAML), &old); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"drivers", "caldav", "assistant", "planner", "device_repository"} {
		doc.Config[key] = old[key]
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveConfiguration(raw, current.Revision, nil); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("old stored settings stopped Core: %v", err)
	}
	checkOldSettingsAreGone(t, loaded)
	if _, err := InitializeStorage(path, database, loaded, st); err != nil {
		t.Fatalf("startup storage check: %v", err)
	}
}

func TestOnlyARetiredDriverSourceLeavesTheDefaultChannel(t *testing.T) {
	_, custom, found := strings.Cut(oldSettingsYAML, "    - id: custom")
	if !found {
		t.Fatal("the old settings list no second source")
	}
	cfg, err := Parse([]byte(strings.Replace(oldSettingsYAML, "    - id: custom"+custom, "", 1)), "/tmp")
	if err != nil {
		t.Fatal(err)
	}
	repos := cfg.DeviceRepository.Repositories
	if len(repos) != 1 || repos[0].ID != DefaultDriverRepositoryID || repos[0].ManifestURL != DefaultDriverRepositoryManifestURL {
		t.Fatalf("driver sources = %+v; want FTW's default signed channel", repos)
	}
}
