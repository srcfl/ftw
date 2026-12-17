package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
)

// AssistantTrialPolicy carries forward the installed driver's restrictions.
// The candidate is local source and never inherits a signed identity.
func AssistantTrialPolicy(userDir string, managed func(config.Driver) (*drivers.RuntimePolicy, error)) func(config.Driver) (*drivers.RuntimePolicy, error) {
	return func(cfg config.Driver) (*drivers.RuntimePolicy, error) {
		if userDir == "" || filepath.Clean(filepath.Dir(cfg.Lua)) != filepath.Clean(userDir) {
			return managed(cfg)
		}
		name := filepath.Base(cfg.Lua)
		raw, err := os.ReadFile(filepath.Join(userDir, draftDirName, name+".json"))
		if errors.Is(err, os.ErrNotExist) {
			return managed(cfg)
		}
		if err != nil {
			return nil, err
		}
		var record draftRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return nil, err
		}
		if record.TrialTarget == "" {
			return managed(cfg)
		}
		if time.Now().UnixMilli() >= record.ExpiresAtMS {
			return nil, errors.New("temporary driver trial expired")
		}
		if record.TrialTarget != cfg.Name || record.Filename != name || filepath.Base(record.OriginalLua) != name {
			return nil, errors.New("temporary driver belongs to another device")
		}
		source, err := readDriverSourceFile(cfg.Lua)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(source)
		if hex.EncodeToString(digest[:]) != record.TrialSHA {
			return nil, errors.New("the running draft does not match the reviewed Lua")
		}
		original := cfg
		original.Lua = record.OriginalLua
		policy, err := managed(original)
		if err != nil {
			return nil, err
		}
		if policy != nil {
			copy := *policy
			copy.ArtifactSHA256 = record.TrialSHA
			return &copy, nil
		}

		originalPath := original.Lua
		if filepath.Clean(originalPath) == filepath.Clean(cfg.Lua) {
			originalPath = filepath.Join(userDir, draftDirName, name+".original")
		}
		entry, err := drivers.ParseCatalogFile(originalPath)
		if err != nil || !entry.ReadOnly {
			return nil, err
		}
		permissions := map[string]bool{
			"http.get":       cfg.Capabilities.HTTP != nil,
			"modbus.read":    cfg.EffectiveModbus() != nil,
			"mqtt.subscribe": cfg.EffectiveMQTT() != nil,
			"serial.read":    cfg.Capabilities.Serial != nil,
		}
		permissions["http.post"] = permissions["http.get"] && (entry.AuthPostPath != "" || len(entry.AuthPostPaths) > 0)
		return &drivers.RuntimePolicy{
			PackageID:             "com.sourceful.driver." + record.DriverID,
			Version:               "local-trial",
			ArtifactSHA256:        record.TrialSHA,
			RuntimeABI:            "ftw-v1",
			HostAPIProfile:        "local-trial",
			ReadOnly:              true,
			Permissions:           permissions,
			AuthPostPath:          entry.AuthPostPath,
			AuthPostPaths:         entry.AuthPostPaths,
			MQTTReadRequestTopics: entry.MQTTReadRequestTopics,
			Capabilities:          entry.Capabilities,
			ConfigSecrets:         entry.ConfigSecrets,
		}, nil
	}
}
