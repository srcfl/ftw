package api

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

type labTemporary struct {
	target  string
	started time.Time
	expires time.Time
}

type labTemporaryView struct {
	State      string                    `json:"state"`
	ExpiresMS  int64                     `json:"expires_at_ms"`
	ObservedMS int64                     `json:"observed_at_ms,omitempty"`
	Readings   []driverlab.ReplayReading `json:"readings,omitempty"`
	Metrics    []driverlab.ReplayMetric  `json:"metrics,omitempty"`
}

func (s *Server) labTemporaryDevice(d config.Driver) bool {
	return s.deps.UserDriverDir != "" && s.deps.Registry != nil && !d.Disabled && d.Lua != "" &&
		s.onlyDriverUsing(d.Name, filepath.Base(d.Lua))
}

// onlyDriverUsing is called without the config lock.
func (s *Server) onlyDriverUsing(name, filename string) bool {
	if s.deps.Cfg == nil {
		return false
	}
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		defer s.deps.CfgMu.RUnlock()
	}
	count := 0
	for _, d := range s.deps.Cfg.Drivers {
		if filepath.Base(d.Lua) != filename {
			continue
		}
		if d.Name != name || d.Disabled {
			return false
		}
		count++
	}
	return count == 1
}

func (s *Server) showLabTemporaryEditor(w http.ResponseWriter, d *labDraft, targetName string) {
	target, found := s.configuredDriver(targetName)
	if !found || !s.labTemporaryDevice(target) || d.State == "uploading" || d.State == "invalid" || d.State == "testing" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Select one enabled device with its own driver file, then review the finished Lua draft."})
		return
	}
	entry, err := drivers.ParseCatalogFile(target.Lua)
	if err != nil || entry.ID == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "FTW could not identify the selected device's current driver."})
		return
	}
	view := d.labDraftView
	view.Source = d.source
	writeJSON(w, http.StatusOK, map[string]any{"draft": view, "driver_id": entry.ID, "target": target.Name})
}

func (s *Server) validateLabTemporary(r *http.Request, id, digest, target, source string, entry *drivers.CatalogEntry) error {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner {
		return errors.New("open FTW as a local owner to run the temporary driver")
	}
	l := s.driverLab
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(time.Now())
	current, found := s.configuredDriver(target)
	d := l.drafts[id]
	if d == nil || d.SHA256 != digest || d.source != source || d.State == "uploading" || d.State == "invalid" ||
		d.State == "testing" || !found || !s.labTemporaryDevice(current) || filepath.Base(current.Lua) != driverFilename(entry) {
		return errors.New("the reviewed draft or selected device changed; reopen it in FTW")
	}
	return nil
}

// An assistant's draft may use the current driver's declared connections but
// may not expand them by adding network or sign-in declarations to its source.
func validateTrialDeclarations(candidate, current drivers.CatalogEntry) error {
	subset := func(values, existing []string) bool {
		for _, x := range values {
			if !slices.Contains(existing, x) {
				return false
			}
		}
		return true
	}
	if (current.ReadOnly && !candidate.ReadOnly) || !subset(candidate.HTTPHosts, current.HTTPHosts) ||
		!subset(candidate.WSHosts, current.WSHosts) || !subset(candidate.AuthPostPaths, current.AuthPostPaths) ||
		!subset(candidate.Protocols, current.Protocols) || !subset(candidate.Capabilities, current.Capabilities) ||
		!subset(candidate.ConfigSecrets, current.ConfigSecrets) || !subset(candidate.WriteCapabilities, current.WriteCapabilities) ||
		(candidate.AuthPostPath != "" && candidate.AuthPostPath != current.AuthPostPath) {
		return errors.New("the Lua draft expands the current driver's declared permissions")
	}
	return nil
}

func (s *Server) rememberLabTemporary(id, target string, started, expires time.Time) {
	s.driverLab.mu.Lock()
	defer s.driverLab.mu.Unlock()
	if draft := s.driverLab.drafts[id]; draft != nil {
		draft.temporary = &labTemporary{target: target, started: started, expires: expires}
	}
}

// A temporary trial never reports cached readings from the old driver. The
// loaded source must match and each reading must follow this VM's startup.
func (s *Server) labTemporaryEvidence(d *labDraft) *labTemporaryView {
	trial := d.temporary
	if trial == nil || s.deps.Registry == nil || s.deps.Tel == nil {
		return nil
	}
	result := &labTemporaryView{State: "ended", ExpiresMS: trial.expires.UnixMilli()}
	if !time.Now().Before(trial.expires) {
		return result
	}
	hash, started, busy := s.deps.Registry.RunningSource(trial.target)
	if busy && !started.Before(trial.started) {
		result.State = "checking"
		return result
	}
	if hash != d.SHA256 || started.Before(trial.started) {
		return result
	}
	result.State = "running"
	record := func(at time.Time) {
		result.State = "observed"
		result.ObservedMS = max(result.ObservedMS, at.UnixMilli())
	}
	for _, kind := range telemetry.AllDerTypes() {
		if reading := s.deps.Tel.Get(trial.target, kind); reading != nil && !reading.UpdatedAt.Before(started) {
			result.Readings = append(result.Readings, driverlab.ReplayReading{Kind: kind.String(), PowerW: reading.RawW})
			record(reading.UpdatedAt)
		}
	}
	for _, metric := range s.deps.Tel.LatestMetricsByDriver(trial.target) {
		if len(result.Metrics) >= 24 {
			break
		}
		if !metric.UpdatedAt.Before(started) {
			result.Metrics = append(result.Metrics, driverlab.ReplayMetric{Name: metric.Name, Value: metric.Value, Unit: metric.Unit})
			record(metric.UpdatedAt)
		}
	}
	// Recheck after collecting so a concurrent revert or restart cannot
	// attribute data from a different VM to this source.
	if current, next, busy := s.deps.Registry.RunningSource(trial.target); busy || current != hash || !next.Equal(started) {
		state := "ended"
		if busy && next.Equal(started) {
			state = "checking"
		}
		return &labTemporaryView{State: state, ExpiresMS: trial.expires.UnixMilli()}
	}
	return result
}
