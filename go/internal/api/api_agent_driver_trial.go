package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverlab"
	"github.com/srcfl/ftw/go/internal/drivers"
)

const labTrialLogScan = 500

// labTrial is one assistant draft running on one configured device through
// the draft overlay. The draft record on disk is the authority on whether it
// still runs; this only remembers where to look.
type labTrial struct {
	device           string
	started, expires time.Time
}

// labTrialView is what the trial did. State is checking, running, observed,
// kept or ended. Readings, logs and errors come only from the VM running
// this exact source.
type labTrialView struct {
	Device     string              `json:"device"`
	State      string              `json:"state"`
	StartedMS  int64               `json:"started_at_ms"`
	ExpiresMS  int64               `json:"expires_at_ms"`
	ObservedMS int64               `json:"observed_at_ms,omitempty"`
	Readings   []driverlab.Reading `json:"readings,omitempty"`
	Metrics    []driverlab.Metric  `json:"metrics,omitempty"`
	Logs       []driverlab.LogLine `json:"logs,omitempty"`
	LastError  string              `json:"last_error,omitempty"`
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

// labSource answers with the Lua file a configured device runs now.
func (s *Server) labSource(w http.ResponseWriter, device string) {
	target, found := s.configuredDriver(device)
	if !found {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No configured device has that name. Read the device names from setup."})
		return
	}
	if target.Lua == "" {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "This device does not run a Lua driver."})
		return
	}
	raw, err := readDriverSourceFile(target.Lua)
	if errors.Is(err, errDriverSourceTooLarge) || len(raw) > driverlab.MaxSourceBytes {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "This driver is larger than the 128 KiB a draft can hold."})
		return
	}
	if err != nil {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "FTW could not read this device's driver file."})
		return
	}
	entry, _ := drivers.ParseCatalogFile(target.Lua)
	digest := sha256.Sum256(raw)
	_, _, record := s.draftPaths(filepath.Base(target.Lua))
	running, trial := readDraftRecord(record)
	writeJSON(w, http.StatusOK, map[string]any{
		"device":        target.Name,
		"driver_id":     entry.ID,
		"version":       entry.Version,
		"origin":        s.driverOrigin(target.Lua),
		"sha256":        hex.EncodeToString(digest[:]),
		"size_bytes":    len(raw),
		"trial_running": trial && running.TrialTarget == target.Name,
		"source":        string(raw),
	})
}

// driverOrigin names the overlay a resolved driver path is in.
func (s *Server) driverOrigin(path string) string {
	dir := filepath.Clean(filepath.Dir(path))
	for _, overlay := range []struct{ dir, origin string }{
		{s.deps.UserDriverDir, "local"},
		{s.managedDriverDir(), "channel"},
		{s.deps.DriverDir, "bundled"},
	} {
		if overlay.dir != "" && dir == filepath.Clean(overlay.dir) {
			return overlay.origin
		}
	}
	return "other"
}

// labStartTrial runs the draft on the device in place of its driver. A trial
// this assistant already runs on the device is replaced in one restart.
// Called under the lab lock.
func (s *Server) labStartTrial(w http.ResponseWriter, r *http.Request, d *labDraft, req labRequest) {
	if d.State == "uploading" {
		writeLabError(w, labError{http.StatusConflict, labBusy, "Finish the upload first."})
		return
	}
	target, found := s.configuredDriver(req.Device)
	if !found {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No configured device has that name."})
		return
	}
	if !s.labTemporaryDevice(target) {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "FTW runs a trial only on one enabled device with its own driver file, on a box with local drivers."})
		return
	}
	if !s.driverUpdateMu.TryLock() {
		writeLabError(w, labError{http.StatusConflict, labBusy, "Another driver update is running. Try again in a minute."})
		return
	}
	defer s.driverUpdateMu.Unlock()

	filename := filepath.Base(target.Lua)
	live, original, record := s.draftPaths(filename)
	baseline := target.Lua
	if fileExists(record) {
		running, ok := readDraftRecord(record)
		if !ok || running.TrialOwner != d.owner || running.TrialTarget != target.Name {
			writeLabError(w, labError{http.StatusConflict, labBusy, "Another trial or draft runs on this driver. The owner can end it in Settings → Devices."})
			return
		}
		// Check the new draft against the driver the device ran before
		// any trial, not against the trial it replaces.
		baseline = running.OriginalLua
		if filepath.Clean(baseline) == filepath.Clean(live) {
			baseline = original
		}
	}
	current, err := drivers.ParseCatalogFile(baseline)
	if err != nil || current.ID == "" {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "FTW could not identify this device's current driver."})
		return
	}
	candidate, err := validateDraftSource(d.source, &current)
	if err == nil {
		err = validateTrialDeclarations(candidate, current)
	}
	if err != nil {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labInvalid, driverlab.Clip(redactDumpLog(err.Error()), driverlab.MaxErrorBytes)})
		return
	}
	window := draftDefaultWindow
	if req.Minutes > 0 {
		window = time.Duration(req.Minutes) * time.Minute
	}
	// The grant may have ended while this call waited for the locks.
	if !labAuthority(w, r) {
		return
	}
	started := time.Now()
	expires, err := s.startDraft(r.Context(), current.ID, filename, d.source, window,
		&draftTrial{owner: d.owner, device: target.Name, sha: d.SHA256, originalLua: target.Lua})
	if err != nil {
		failed := err.(*draftError)
		e := labError{failed.status, labFailed, failed.message}
		switch failed.code {
		case "busy":
			e.code = labBusy
		case "start_failed":
			e.message = "The draft did not start, so FTW put the previous driver back: " +
				driverlab.Clip(redactDumpLog(failed.message), driverlab.MaxErrorBytes)
		}
		slog.Warn("assistant driver trial did not start", "assistant", d.owner, "device", target.Name, "draft", d.ID, "sha256", d.SHA256, "err", failed.message)
		writeLabError(w, e)
		return
	}
	d.trial = &labTrial{device: target.Name, started: started, expires: expires}
	d.updated = started
	slog.Info("assistant started a driver trial", "assistant", d.owner, "device", target.Name, "draft", d.ID, "sha256", d.SHA256, "minutes", int(window/time.Minute))
	writeJSON(w, http.StatusOK, s.labView(d, false))
}

// labKeep makes the trial's exact source the device's local driver. An
// assistant may keep it only once the trial has shown fresh readings; the
// owner decides for themselves. Called under the lab lock.
func (s *Server) labKeep(w http.ResponseWriter, d *labDraft, device string, owner bool) {
	if d.trial == nil || d.trial.device != device {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "This draft has no trial on that device. Start one with trial."})
		return
	}
	target, found := s.configuredDriver(device)
	if !found {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No configured device has that name."})
		return
	}
	if !s.driverUpdateMu.TryLock() {
		writeLabError(w, labError{http.StatusConflict, labBusy, "Another driver update is running. Try again in a minute."})
		return
	}
	defer s.driverUpdateMu.Unlock()
	if evidence := s.labTrialEvidence(d); !owner && evidence.State != "observed" {
		writeLabError(w, labError{http.StatusConflict, labTrialNotObserved, "Keep needs fresh readings from this exact draft since its trial started. Read status until the trial state is observed."})
		return
	}
	_, err := s.keepDraft(filepath.Base(target.Lua), func(running draftRecord) error {
		if running.TrialTarget != device || running.TrialSHA != d.SHA256 || !owner && running.TrialOwner != d.owner {
			return errors.New("no trial of this draft runs on that device")
		}
		return nil
	})
	if err != nil {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No trial of this draft runs on that device. It may have expired or been reverted."})
		return
	}
	who := "assistant"
	if owner {
		who = "owner"
	}
	slog.Info("driver trial kept as the device's local driver", "by", who, "assistant", d.owner, "device", device, "draft", d.ID, "sha256", d.SHA256)
	writeJSON(w, http.StatusOK, s.labView(d, false))
}

// labRevert ends this assistant's trial on a device now.
func (s *Server) labRevert(w http.ResponseWriter, r *http.Request, assistant, device string) {
	s.labEndTrial(w, r, device, func(running draftRecord) bool { return running.TrialOwner == assistant })
}

func (s *Server) labEndTrial(w http.ResponseWriter, r *http.Request, device string, match func(draftRecord) bool) {
	target, found := s.configuredDriver(device)
	if !found {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No configured device has that name."})
		return
	}
	if !s.driverUpdateMu.TryLock() {
		writeLabError(w, labError{http.StatusConflict, labBusy, "Another driver update is running. Try again in a minute."})
		return
	}
	defer s.driverUpdateMu.Unlock()
	filename := filepath.Base(target.Lua)
	_, _, record := s.draftPaths(filename)
	running, ok := readDraftRecord(record)
	if !ok || running.TrialTarget != device || !match(running) {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No trial runs on that device."})
		return
	}
	s.drafts.disarm(filename)
	if err := s.revertDraftAndRestart(r.Context(), filename); err != nil {
		slog.Error("driver trial reverted but the device did not restart", "device", device, "err", err)
		writeLabError(w, labError{http.StatusBadGateway, labFailed, "FTW put the previous driver file back but could not restart the device. Check Devices."})
		return
	}
	slog.Info("driver trial reverted", "assistant", running.TrialOwner, "device", device, "sha256", running.TrialSHA)
	writeJSON(w, http.StatusOK, map[string]any{"reverted": true, "device": device})
}

func (s *Server) labSave(w http.ResponseWriter, d *labDraft) {
	if d.State == "uploading" {
		writeLabError(w, labError{http.StatusConflict, labBusy, "Finish the upload first."})
		return
	}
	id, e := s.saveLabDriver(d.source)
	if e != nil {
		writeLabError(w, *e)
		return
	}
	slog.Info("assistant saved a new local driver", "assistant", d.owner, "driver", id, "draft", d.ID, "sha256", d.SHA256)
	writeJSON(w, http.StatusCreated, map[string]any{"driver_id": id, "saved": true})
}

func (s *Server) labTrialRunning(d *labDraft) bool {
	if d.trial == nil {
		return false
	}
	switch s.labTrialEvidence(d).State {
	case "checking", "running", "observed":
		return true
	}
	return false
}

// labTrialEvidence never reports readings or logs from another driver. The
// device must run this exact source, and every value must follow the start
// of that VM.
func (s *Server) labTrialEvidence(d *labDraft) *labTrialView {
	trial := d.trial
	if trial == nil {
		return nil
	}
	view := &labTrialView{Device: trial.device, State: "ended", StartedMS: trial.started.UnixMilli(), ExpiresMS: trial.expires.UnixMilli()}
	target, found := s.configuredDriver(trial.device)
	if !found || s.deps.Registry == nil || s.deps.Tel == nil {
		return view
	}
	live, _, record := s.draftPaths(filepath.Base(target.Lua))
	hash, started, busy := s.deps.Registry.RunningSource(trial.device)
	running, ok := readDraftRecord(record)
	if !ok || running.TrialTarget != trial.device || running.TrialSHA != d.SHA256 {
		if !ok && (busy || hash == d.SHA256) && fileSHA256(live) == d.SHA256 {
			view.State = "kept"
		}
		return view
	}
	view.ExpiresMS = running.ExpiresAtMS
	if time.Now().UnixMilli() >= running.ExpiresAtMS {
		return view
	}
	if busy || hash != d.SHA256 || started.Before(trial.started) {
		view.State = "checking"
		return view
	}
	view.State = "running"
	readings, metrics := s.deps.Tel.FreshDriverObservations(trial.device, started)
	for _, reading := range readings {
		view.Readings = append(view.Readings, driverlab.Reading{Kind: reading.Kind.String(), PowerW: reading.Watts})
		view.ObservedMS = max(view.ObservedMS, reading.ObservedAt.UnixMilli())
	}
	for _, metric := range metrics {
		if len(view.Metrics) == 24 {
			break
		}
		view.Metrics = append(view.Metrics, driverlab.Metric{Name: metric.Name, Value: metric.Value, Unit: metric.Unit})
		view.ObservedMS = max(view.ObservedMS, metric.UpdatedAt.UnixMilli())
	}
	if view.ObservedMS != 0 {
		view.State = "observed"
	}
	view.Logs, view.LastError = s.labDriverLogs(trial.device, started)
	// Recheck after collecting so a concurrent revert or restart cannot
	// attribute data from another VM to this source.
	if now, next, busy := s.deps.Registry.RunningSource(trial.device); busy || now != hash || !next.Equal(started) {
		return &labTrialView{Device: trial.device, State: "checking", StartedMS: view.StartedMS, ExpiresMS: view.ExpiresMS}
	}
	return view
}

// labDriverLogs returns the device's log lines since its VM started, the
// first and the newest, redacted as in a support file, and its last poll
// error.
func (s *Server) labDriverLogs(device string, since time.Time) ([]driverlab.LogLine, string) {
	if s.deps.LogRing == nil {
		return nil, ""
	}
	var lines []driverlab.LogLine
	lastError := ""
	for _, entry := range s.deps.LogRing.RecentByDriver(device, labTrialLogScan) {
		if entry.TS.Before(since) {
			continue
		}
		text := entry.Msg
		if entry.Attrs != "" {
			text += " " + entry.Attrs
		}
		text = redactDumpLog(text)
		if entry.Msg == "driver poll failed" {
			lastError = driverlab.Clip(strings.TrimPrefix(redactDumpLog(entry.Attrs), "err="), driverlab.MaxErrorBytes)
		}
		lines = append(lines, driverlab.LogLine{
			AtMS:    entry.TS.UnixMilli(),
			Level:   strings.ToLower(entry.Level),
			Message: driverlab.Clip(text, driverlab.MaxLogBytes),
		})
	}
	lines, _ = driverlab.HeadTail(lines)
	return lines, lastError
}

func fileSHA256(path string) string {
	raw, err := readDriverSourceFile(path)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
