package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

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

// An assistant's draft may use the current driver's declared connections,
// controls and sensors but may not expand them through its DRIVER table.
func validateTrialDeclarations(candidate, current drivers.CatalogEntry) error {
	subset := func(values, existing []string) bool {
		for _, x := range values {
			if !slices.Contains(existing, x) {
				return false
			}
		}
		return true
	}
	for _, control := range candidate.Controls {
		i := slices.IndexFunc(current.Controls, func(c drivers.CatalogControl) bool { return c.ID == control.ID })
		if i < 0 || !reflect.DeepEqual(control, current.Controls[i]) {
			return errors.New("the Lua draft adds or changes a control the current driver declares")
		}
	}
	for _, sensor := range candidate.Sensors {
		if !slices.Contains(current.Sensors, sensor) {
			return errors.New("the Lua draft adds or changes a sensor the current driver declares")
		}
	}
	if (current.ReadOnly && !candidate.ReadOnly) || !subset(candidate.HTTPHosts, current.HTTPHosts) ||
		!subset(candidate.WSHosts, current.WSHosts) || !subset(candidate.AuthPostPaths, current.AuthPostPaths) ||
		!subset(candidate.Protocols, current.Protocols) || !subset(candidate.Capabilities, current.Capabilities) ||
		!subset(candidate.ConfigSecrets, current.ConfigSecrets) || !subset(candidate.WriteCapabilities, current.WriteCapabilities) ||
		!subset(candidate.Replaces, current.Replaces) || (candidate.TelemetryWake && !current.TelemetryWake) ||
		candidate.HostAPIMin < current.HostAPIMin || candidate.HostAPIMax > current.HostAPIMax ||
		(candidate.AuthPostPath != "" && candidate.AuthPostPath != current.AuthPostPath) {
		return errors.New("the Lua draft expands the current driver's declared permissions")
	}
	return nil
}

// labDeclarations checks that a draft compiles, keeps its driver ID when
// current names one, and declares in its DRIVER table exactly what FTW reads
// from it.
func labDeclarations(source string, current *drivers.CatalogEntry) (drivers.CatalogEntry, error) {
	if _, err := validateDraftSource(source, current); err != nil {
		return drivers.CatalogEntry{}, err
	}
	if strings.Contains(source, "__sourceful_ftw_metadata") {
		return drivers.CatalogEntry{}, errors.New("this is a signed channel build of the driver; edit the plain source that the source action returns, or the same file and version in github.com/srcfl/device-drivers")
	}
	entry, err := drivers.VerifyDeclarations(source)
	if err != nil {
		return drivers.CatalogEntry{}, fmt.Errorf("FTW could not confirm the DRIVER table: %w", err)
	}
	return entry, nil
}

// labBaseline is the driver file the device ran before the trial in running.
func labBaseline(running draftRecord, live, original string) string {
	if running.OriginalLua == "" || filepath.Clean(running.OriginalLua) == filepath.Clean(live) {
		return original
	}
	return running.OriginalLua
}

// labRestricted reports whether the driver a device ran before its trial was
// held to read-only, by its signed policy or its own declaration. It fails
// closed.
func (s *Server) labRestricted(target config.Driver, running draftRecord) bool {
	live, original, _ := s.draftPaths(filepath.Base(target.Lua))
	baseline := labBaseline(running, live, original)
	entry, err := drivers.ParseCatalogFile(baseline)
	if err != nil || entry.ReadOnly {
		return true
	}
	if s.deps.Registry == nil || s.deps.Registry.RuntimePolicyResolver == nil {
		return false
	}
	before := target
	before.Lua = baseline
	if running.OriginalLua != "" {
		before.Lua = running.OriginalLua
	}
	// Every runtime policy FTW accepts is read-only.
	policy, err := s.deps.Registry.RuntimePolicyResolver(before)
	return err != nil || policy != nil
}

// labDeclaredSecrets lists the config keys the device's driver declares
// secret, and those the driver from before a running trial declared: a draft
// cannot drop a declaration to see a value.
func (s *Server) labDeclaredSecrets(target config.Driver) []string {
	paths := []string{target.Lua}
	if s.deps.UserDriverDir != "" {
		live, original, record := s.draftPaths(filepath.Base(target.Lua))
		if running, ok := readDraftRecord(record); ok {
			paths = append(paths, labBaseline(running, live, original))
		}
	}
	var declared []string
	for _, path := range paths {
		if entry, err := drivers.ParseCatalogFile(path); err == nil {
			declared = append(declared, entry.ConfigSecrets...)
		}
	}
	return declared
}

// labSecretValues lists the device's secret config values as its VM may
// hold them: keys its driver, or the driver from before a trial, declares
// secret, keys whose names say credential, at any depth, rotated values FTW
// stored, and the broker password.
//
// Masking stops a value from reaching the assistant by accident. It is not a
// boundary: a draft runs with the real configuration and can change a value
// before it logs it, and an assistant with these rights also holds
// ftw.diag.run, which reads backups that can hold credentials.
func (s *Server) labSecretValues(target config.Driver) []string {
	declared := s.labDeclaredSecrets(target)
	var secrets []string
	add := func(value any) {
		switch x := value.(type) {
		case string:
			if x != "" {
				secrets = append(secrets, x)
			}
		case int, int64, float64, json.Number:
			secrets = append(secrets, fmt.Sprint(x))
		}
	}
	var walk func(key string, value any, secret bool)
	walk = func(key string, value any, secret bool) {
		secret = secret || isDriverSecretKey(key, declared) || isSensitiveKey(key)
		switch x := value.(type) {
		case map[string]any:
			for k, v := range x {
				walk(k, v, secret)
			}
		case map[string]string:
			for k, v := range x {
				walk(k, v, secret)
			}
		case []any:
			for _, v := range x {
				walk(key, v, secret)
			}
		case []string:
			for _, v := range x {
				walk(key, v, secret)
			}
		default:
			if secret {
				add(x)
			}
		}
	}
	for key, value := range target.Config {
		walk(key, value, false)
		if !isDriverSecretKey(key, declared) && !isSensitiveKey(key) {
			continue
		}
		if s.deps.Registry != nil && s.deps.Registry.SecretOverride != nil {
			if rotated, ok := s.deps.Registry.SecretOverride(target.SecretOwner(), key); ok {
				add(rotated)
			}
		}
	}
	if mq := target.EffectiveMQTT(); mq != nil {
		add(mq.Password)
	}
	// Longest first, so a secret that contains another is masked whole.
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return secrets
}

// maskLabText removes the device's secret values and what a support file
// would remove. Mask before cutting text: a cut secret no longer matches.
func maskLabText(text string, secrets []string) string {
	return redactDumpLog(maskSecrets(text, secrets))
}

func maskSecrets(text string, secrets []string) string {
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, "***")
	}
	return text
}

// maskLabCut masks text that something else may already have cut to limit
// bytes. A secret the cut split leaves its start at the end, so that goes
// too.
func maskLabCut(text string, limit int, secrets []string) string {
	text = maskSecrets(text, secrets)
	if len(text) >= limit-utf8.UTFMax {
		for _, secret := range secrets {
			for k := min(len(secret)-1, len(text)); k > 0; k-- {
				if strings.HasSuffix(text, secret[:k]) {
					text = text[:len(text)-k] + "***"
					break
				}
			}
		}
	}
	return redactDumpLog(text)
}

// labMetric keeps a metric a report may show and that names no secret.
func labMetric(name string, value float64, unit string, secrets []string) (driverlab.Metric, bool) {
	if maskSecrets(name, secrets) != name || maskSecrets(unit, secrets) != unit {
		return driverlab.Metric{}, false
	}
	metric, ok := driverlab.ReportMetric(name, value, unit)
	if !ok || maskLabText(metric.Name, secrets) != metric.Name || maskLabText(metric.Unit, secrets) != metric.Unit {
		return driverlab.Metric{}, false
	}
	return metric, true
}

// labSource answers with the Lua a configured device runs now. A signed
// channel build comes as the plain source inside it, the form a draft must
// have; sha256 and size_bytes describe the returned source.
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
	source, _ := drivers.PlainSource(string(raw))
	if errors.Is(err, errDriverSourceTooLarge) || len(source) > driverlab.MaxSourceBytes {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "This driver is larger than the 128 KiB a draft can hold."})
		return
	}
	if err != nil {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "FTW could not read this device's driver file."})
		return
	}
	entry, _ := drivers.ParseCatalogFile(target.Lua)
	digest := sha256.Sum256([]byte(source))
	_, _, record := s.draftPaths(filepath.Base(target.Lua))
	running, trial := readDraftRecord(record)
	writeJSON(w, http.StatusOK, map[string]any{
		"device":        target.Name,
		"driver_id":     entry.ID,
		"version":       entry.Version,
		"origin":        s.driverOrigin(target.Lua),
		"sha256":        hex.EncodeToString(digest[:]),
		"size_bytes":    len(source),
		"trial_running": trial && running.TrialTarget == target.Name,
		"source":        source,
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
	// Revert finds the original by file name. A device whose driver path is
	// not the one that name resolves to could not get it back.
	if resolved := s.resolveOverlayPath(filepath.Base(target.Lua)); resolved == "" || filepath.Clean(resolved) != filepath.Clean(target.Lua) {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "This device's driver file is not in FTW's driver folders, so FTW could not put it back after a trial."})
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
	replacing := fileExists(record)
	if replacing {
		running, ok := readDraftRecord(record)
		if !ok || running.TrialOwner != d.owner || running.TrialTarget != target.Name {
			writeLabError(w, labError{http.StatusConflict, labBusy, "Another trial or draft runs on this driver. The owner can end it in Settings → Devices."})
			return
		}
		if running.TrialSHA == d.SHA256 {
			writeLabError(w, labError{http.StatusConflict, labBusy, "This draft already runs on the device. Read status, or revert first."})
			return
		}
		// Check the new draft against the driver the device ran before
		// any trial, not against the trial it replaces.
		baseline = labBaseline(running, live, original)
	}
	current, err := drivers.ParseCatalogFile(baseline)
	if err != nil || current.ID == "" {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "FTW could not identify this device's current driver."})
		return
	}
	candidate, err := labDeclarations(d.source, &current)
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
	// A replacement keeps the running trial's deadline, which its span
	// already counts. A new trial must fit in the file's budget, and its
	// span is written before it starts, so a crash cannot hide it.
	var spans []trialSpan
	if !replacing {
		spans = s.readTrialSpans(started)
		if e := trialBudgetRefusal(spans, filename, started, window); e != nil {
			writeLabError(w, *e)
			return
		}
		spans = append(spans, trialSpan{File: filename, StartMS: started.UnixMilli(), EndMS: started.Add(window).UnixMilli()})
		if err := s.writeTrialSpans(spans, started); err != nil {
			slog.Warn("assistant trial budget could not be written", "file", filename, "err", err)
			writeLabError(w, labError{http.StatusInternalServerError, labFailed, "FTW could not record the trial's time, so it did not start it."})
			return
		}
	}
	expires, err := s.startDraft(r.Context(), current.ID, filename, d.source, window,
		&draftTrial{owner: d.owner, device: target.Name, sha: d.SHA256, originalLua: target.Lua, started: started})
	if err != nil {
		if !replacing {
			s.closeTrialBudget(filename, started.UnixMilli(), time.Now())
		}
		failed := err.(*draftError)
		e := labError{failed.status, labFailed, failed.message}
		switch failed.code {
		case "busy":
			e.code = labBusy
		case "start_failed":
			e.message = "The draft did not start, so FTW put the previous driver back: " +
				driverlab.Clip(maskLabText(failed.message, s.labSecretValues(target)), driverlab.MaxErrorBytes)
		}
		slog.Warn("assistant driver trial did not start", "assistant", d.owner, "device", target.Name, "draft", d.ID, "sha256", d.SHA256, "err", e.message)
		writeLabError(w, e)
		return
	}
	d.trial = &labTrial{device: target.Name, started: started, expires: expires}
	d.updated = started
	slog.Info("assistant started a driver trial", "assistant", d.owner, "device", target.Name, "draft", d.ID, "sha256", d.SHA256, "minutes", int(window/time.Minute))
	writeJSON(w, http.StatusOK, s.labView(d, false))
}

// trialBudgetRefusal refuses a new trial of window on file that does not fit
// the file's budget, and says when it would.
func trialBudgetRefusal(spans []trialSpan, file string, now time.Time, window time.Duration) *labError {
	left := trialBudget - trialTimeUsed(spans, file, now)
	if window <= left {
		return nil
	}
	fits := trialFitsAt(spans, file, now, window)
	wait := int(max(fits.Sub(now).Round(time.Minute), time.Minute) / time.Minute)
	message := fmt.Sprintf("Assistant trials on this device used their %d hours of the last 24.", int(trialBudget/time.Hour))
	if left >= time.Minute {
		message = fmt.Sprintf("Assistant trials on this device have %d minutes left of their %d hours in any 24. Ask for that or less.",
			int(left/time.Minute), int(trialBudget/time.Hour))
	}
	message += fmt.Sprintf(" A %d-minute trial fits again in %d h %02d min, at %s. The owner can try the draft in FTW's driver editor, which has no such limit.",
		int(window/time.Minute), wait/60, wait%60, fits.UTC().Format("2006-01-02 15:04 UTC"))
	return &labError{http.StatusTooManyRequests, labTrialBudget, message}
}

// labKeep makes the trial's exact source the device's local driver. An
// assistant may keep it only once the trial has shown fresh readings, and
// never on a device whose driver was held to read-only: during the trial FTW
// holds the draft to that, but a kept local file is not held to anything and
// could write. The owner decides for themselves. Called under the lab lock.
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
	errReadOnly := errors.New("read-only")
	_, err := s.keepDraft(filepath.Base(target.Lua), func(running draftRecord) error {
		if running.TrialTarget != device || running.TrialSHA != d.SHA256 || !owner && running.TrialOwner != d.owner {
			return errors.New("no trial of this draft runs on that device")
		}
		if !owner && s.labRestricted(target, running) {
			return errReadOnly
		}
		return nil
	})
	if errors.Is(err, errReadOnly) {
		writeLabError(w, labError{http.StatusUnprocessableEntity, labUnsupported, "This device's driver may only read. A kept driver could also write to the device, so the owner decides in FTW under Settings → Devices → Assistant driver drafts."})
		return
	}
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
	if err := s.endDraft(r.Context(), filename); err != nil {
		if fileExists(record) {
			// The file is not back. FTW tries again every minute unless
			// only the owner can settle it.
			slog.Error("driver trial could not be reverted", "device", device, "err", err)
			message := "FTW could not put the previous driver back yet. The trial has ended, and FTW tries again every minute."
			if errors.Is(err, errDraftNeedsOwner) {
				message = "FTW could not put the previous driver back: the owner's saved copy is missing. The trial has ended; the owner decides in FTW under Settings → Devices → Assistant driver drafts."
			}
			writeLabError(w, labError{http.StatusBadGateway, labFailed, message})
			return
		}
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
	secrets := s.labSecretValues(target)
	readings, metrics := s.deps.Tel.FreshDriverObservations(trial.device, started)
	for _, reading := range readings {
		if math.IsNaN(reading.Watts) || math.IsInf(reading.Watts, 0) {
			continue
		}
		view.Readings = append(view.Readings, driverlab.Reading{Kind: reading.Kind.String(), PowerW: reading.Watts})
		view.ObservedMS = max(view.ObservedMS, reading.ObservedAt.UnixMilli())
	}
	for _, m := range metrics {
		if len(view.Metrics) == 24 {
			break
		}
		if metric, ok := labMetric(m.Name, m.Value, m.Unit, secrets); ok {
			view.Metrics = append(view.Metrics, metric)
			view.ObservedMS = max(view.ObservedMS, m.UpdatedAt.UnixMilli())
		}
	}
	if view.ObservedMS != 0 {
		view.State = "observed"
	}
	view.Logs, view.LastError = s.labDriverLogs(trial.device, started, secrets)
	// Recheck after collecting so a concurrent revert or restart cannot
	// attribute data from another VM to this source.
	if now, next, busy := s.deps.Registry.RunningSource(trial.device); busy || now != hash || !next.Equal(started) {
		return &labTrialView{Device: trial.device, State: "checking", StartedMS: view.StartedMS, ExpiresMS: view.ExpiresMS}
	}
	return view
}

// labDriverLogs returns the device's log lines since its VM started, the
// first and the newest, without the device's secrets and redacted as in a
// support file, and its last poll error.
func (s *Server) labDriverLogs(device string, since time.Time, secrets []string) ([]driverlab.LogLine, string) {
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
		text = maskLabText(text, secrets)
		if entry.Msg == "driver poll failed" {
			lastError = driverlab.Clip(strings.TrimPrefix(maskLabText(entry.Attrs, secrets), "err="), driverlab.MaxErrorBytes)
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
