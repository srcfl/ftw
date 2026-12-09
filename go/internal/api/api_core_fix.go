package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/nativeupdate"
	"github.com/srcfl/ftw/go/internal/selfupdate"
)

// A Core fix is a CI build of the release this box runs plus one patch. The
// owner's assistant asks for a trial; the owner keeps or reverts it, here or
// in Settings → System. Nothing keeps a fix by itself.

const (
	coreFixReviewPath = "Settings → System"
	coreFixJobLimit   = 20 * time.Minute
)

type coreFixRequest struct {
	Action    string `json:"action"`
	Tag       string `json:"tag,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Minutes   int    `json:"minutes,omitempty"`
	Confirmed bool   `json:"confirmed,omitempty"`
}

// coreFixJob is the download and check before a trial starts. It lives in
// this process only: after the restart, the fix record tells the rest.
type coreFixJob struct {
	Tag       string    `json:"tag"`
	Phase     string    `json:"phase"` // downloading, checking, restarting, failed
	Copied    int64     `json:"copied_bytes,omitempty"`
	Total     int64     `json:"total_bytes,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Error     string    `json:"error,omitempty"`
}

type coreFixState struct {
	mu  sync.Mutex
	job *coreFixJob
}

type coreFixSlots struct {
	Current  string `json:"current"`
	Previous string `json:"previous,omitempty"`
	Trial    string `json:"trial,omitempty"`
	Next     string `json:"next,omitempty"`
}

type coreFixView struct {
	Running string `json:"running"`
	Release string `json:"release"` // the release Running belongs to
	// Commit and Modified come from the running binary's build record. A
	// fix is built on Release at Commit, so a modified build cannot be one.
	Commit      string            `json:"commit,omitempty"`
	Modified    bool              `json:"modified"`
	Arch        string            `json:"arch"`
	Supported   bool              `json:"supported"`
	Unsupported string            `json:"unsupported,omitempty"`
	Slots       *coreFixSlots     `json:"slots,omitempty"`
	Fix         *nativeupdate.Fix `json:"fix,omitempty"`
	Job         *coreFixJob       `json:"job,omitempty"`
	ReviewPath  string            `json:"review_path"`
}

type coreFixError struct {
	status int
	code   string
	msg    string
}

func (s *Server) coreFixView() coreFixView {
	view := coreFixView{Running: s.deps.Version, Release: nativeupdate.ReleaseOf(s.deps.Version), Arch: runtime.GOARCH, ReviewPath: coreFixReviewPath}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				view.Commit = setting.Value
			case "vcs.modified":
				view.Modified = setting.Value == "true"
			}
		}
	}
	if err := s.coreFixSupported(); err != nil {
		view.Unsupported = err.Error()
	} else {
		view.Supported = true
	}
	if s.deps.SelfUpdate != nil {
		if slots, fix, err := s.deps.SelfUpdate.FixState(); err == nil {
			view.Slots = &coreFixSlots{Current: slots.Current, Previous: slots.Previous, Trial: slots.Trial, Next: slots.Next}
			view.Fix = fix
		}
	}
	s.coreFix.mu.Lock()
	if job := s.coreFix.job; job != nil {
		snapshot := *job
		view.Job = &snapshot
	}
	s.coreFix.mu.Unlock()
	return view
}

func (s *Server) coreFixSupported() error {
	if s.deps.SelfUpdate == nil {
		return selfupdate.ErrFixTrialsUnsupported
	}
	return s.deps.SelfUpdate.FixTrialsSupported()
}

// handleAgentCoreFix serves the core_fix setup call. Every change needs the
// owner's confirmation in the chat and the live setup grant.
func (s *Server) handleAgentCoreFix(w http.ResponseWriter, r *http.Request, body []byte) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Connect as an assistant with setup access."})
		return
	}
	var req coreFixRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid core fix request."})
		return
	}
	if req.Action == "status" {
		if req.Tag != "" || req.SHA256 != "" || req.Minutes != 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Status takes no fix."})
			return
		}
		writeJSON(w, http.StatusOK, s.coreFixView())
		return
	}
	if !req.Confirmed {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ask the user to confirm this Core change and its brief restart first."})
		return
	}
	if !setupAuthority(w, r) {
		return
	}
	var result map[string]any
	var failure *coreFixError
	switch req.Action {
	case "trial":
		authorize, _ := r.Context().Value(setupAuthorityKey{}).(func() error)
		result, failure = s.startCoreFixTrial(req, authorize)
	case "keep":
		if req.SHA256 != "" || req.Minutes != 0 {
			failure = &coreFixError{http.StatusBadRequest, "invalid", "Keep takes only the running fix tag."}
			break
		}
		result, failure = s.keepCoreFix(req.Tag)
	case "revert":
		if req.Tag != "" || req.SHA256 != "" || req.Minutes != 0 {
			failure = &coreFixError{http.StatusBadRequest, "invalid", "Revert takes no fix; it leaves the one that runs."}
			break
		}
		authorize, _ := r.Context().Value(setupAuthorityKey{}).(func() error)
		result, failure = s.revertCoreFix(authorize)
	default:
		failure = &coreFixError{http.StatusBadRequest, "invalid", "Use status, trial, keep or revert."}
	}
	writeCoreFix(w, result, failure)
}

func writeCoreFix(w http.ResponseWriter, result map[string]any, failure *coreFixError) {
	if failure != nil {
		writeJSON(w, failure.status, map[string]string{"error": failure.msg, "code": failure.code})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) startCoreFixTrial(req coreFixRequest, authorize func() error) (map[string]any, *coreFixError) {
	if !nativeupdate.ValidFixTag(req.Tag) || !validFixDigest(req.SHA256) {
		return nil, &coreFixError{http.StatusBadRequest, "invalid", "Send the fix tag and the SHA-256 of this box's archive from the CI result."}
	}
	if req.Minutes == 0 {
		req.Minutes = nativeupdate.DefaultFixMinutes
	}
	if req.Minutes < 1 || req.Minutes > nativeupdate.MaxFixMinutes {
		return nil, &coreFixError{http.StatusBadRequest, "invalid", "A fix trial lasts 1 to 60 minutes."}
	}
	if err := s.coreFixSupported(); err != nil {
		return nil, &coreFixError{http.StatusConflict, "unsupported", err.Error()}
	}
	if base := nativeupdate.FixBase(req.Tag); base != nativeupdate.ReleaseOf(s.deps.Version) {
		return nil, &coreFixError{http.StatusConflict, "base_mismatch", "This fix was built from " + base + ", but this box runs " + s.deps.Version + ". Build it again from the running release."}
	}
	if versionUpdateInFlight(s.deps.SelfUpdate.Status().State) || !s.versionUpdateMu.TryLock() {
		return nil, &coreFixError{http.StatusConflict, "busy", "An update or another fix is under way. Read the status and try again when it ends."}
	}
	if authorize == nil {
		authorize = func() error { return nil }
	}
	const phase = "downloading"
	job := &coreFixJob{Tag: req.Tag, Phase: phase, StartedAt: time.Now()}
	s.coreFix.mu.Lock()
	s.coreFix.job = job
	s.coreFix.mu.Unlock()
	// The trial owns job from here; the reply names the phase it started in.
	go s.runCoreFixTrial(job, req, authorize)
	return map[string]any{
		"accepted": true, "tag": req.Tag, "minutes": req.Minutes, "phase": phase,
		"next_step": "Core downloads and checks the fix, then restarts into it. The connection pauses. " +
			"Reconnect and read status: the fix runs for its window, then the release before it returns unless the owner keeps it.",
	}, nil
}

func (s *Server) runCoreFixTrial(job *coreFixJob, req coreFixRequest, authorize func() error) {
	defer s.versionUpdateMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), coreFixJobLimit)
	defer cancel()
	update := func(phase string, copied, total int64, err error) {
		s.coreFix.mu.Lock()
		defer s.coreFix.mu.Unlock()
		job.Phase, job.Copied, job.Total = phase, copied, total
		if err != nil {
			job.Phase, job.Error = "failed", err.Error()
		}
	}
	err := s.deps.SelfUpdate.StageFix(ctx, req.Tag, req.SHA256, req.Minutes, authorize,
		func(phase string, copied, total int64) { update(phase, copied, total, nil) })
	if err == nil {
		update("restarting", 0, 0, nil)
		slog.Warn("starting a fix trial", "fix", req.Tag, "minutes", req.Minutes)
		err = s.deps.SelfUpdate.StartFix(req.Tag)
	}
	if err != nil {
		slog.Warn("fix trial did not start", "fix", req.Tag, "err", err)
		update("failed", 0, 0, err)
	}
}

func (s *Server) keepCoreFix(tag string) (map[string]any, *coreFixError) {
	if err := s.coreFixSupported(); err != nil {
		return nil, &coreFixError{http.StatusConflict, "unsupported", err.Error()}
	}
	running := s.deps.Version
	if !nativeupdate.ValidFixTag(running) || tag != running {
		return nil, &coreFixError{http.StatusConflict, "not_running", "Keep names the fix that runs now: " + running + "."}
	}
	_, fix, err := s.deps.SelfUpdate.FixState()
	if err != nil || fix == nil || fix.Tag != running || fix.State != nativeupdate.FixRunning {
		return nil, &coreFixError{http.StatusConflict, "not_on_trial", "This fix is not on trial."}
	}
	if fix.ReadyAt.IsZero() {
		return nil, &coreFixError{http.StatusConflict, "not_ready", "The fix has not finished its first control cycle yet. Try again in a minute."}
	}
	if !s.versionUpdateMu.TryLock() {
		return nil, &coreFixError{http.StatusConflict, "busy", "An update or another fix is under way."}
	}
	defer s.versionUpdateMu.Unlock()
	if err := s.deps.SelfUpdate.KeepFix(running); err != nil {
		return nil, &coreFixError{http.StatusConflict, "keep_failed", err.Error()}
	}
	slog.Warn("fix kept", "fix", running, "base", fix.Base)
	return map[string]any{"kept": true, "tag": running, "previous": fix.Base,
		"next_step": "The fix now runs as the current Core until an update replaces it. Revert in " + coreFixReviewPath + " goes back to " + fix.Base + "."}, nil
}

func (s *Server) revertCoreFix(authorize func() error) (map[string]any, *coreFixError) {
	if err := s.coreFixSupported(); err != nil {
		return nil, &coreFixError{http.StatusConflict, "unsupported", err.Error()}
	}
	if !nativeupdate.ValidFixTag(s.deps.Version) {
		return nil, &coreFixError{http.StatusConflict, "not_running", "No fix runs here."}
	}
	if !s.versionUpdateMu.TryLock() {
		return nil, &coreFixError{http.StatusConflict, "busy", "An update or another fix is under way."}
	}
	next, err := s.deps.SelfUpdate.RevertFix(s.deps.Version)
	s.versionUpdateMu.Unlock()
	if err != nil {
		return nil, &coreFixError{http.StatusConflict, "revert_failed", err.Error()}
	}
	slog.Warn("fix reverted", "fix", s.deps.Version, "next", next)
	s.queueRestart(func(context.Context) error {
		// The slots already name the release before the fix; a lost grant
		// only delays the restart, it cannot keep the fix.
		if authorize != nil {
			if err := authorize(); err != nil {
				slog.Warn("fix revert restart waits for the next restart", "err", err)
			}
		}
		return s.deps.SelfUpdate.RestartForFix()
	}, nil)
	return map[string]any{"reverted": true, "next": next,
		"next_step": "Core restarts into " + next + ". The connection pauses; reconnect and read status."}, nil
}

// ---- Owner routes for Settings → System ----

func (s *Server) handleVersionFix(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.coreFixView())
}

func (s *Server) handleVersionFixKeep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tag string `json:"tag"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Send the running fix tag."})
		return
	}
	result, failure := s.keepCoreFix(req.Tag)
	writeCoreFix(w, result, failure)
}

func (s *Server) handleVersionFixRevert(w http.ResponseWriter, _ *http.Request) {
	result, failure := s.revertCoreFix(nil)
	writeCoreFix(w, result, failure)
}

func validFixDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
