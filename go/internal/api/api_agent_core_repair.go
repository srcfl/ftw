package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/corerepair"
	"github.com/srcfl/ftw/go/protocol"
)

const (
	coreRepairReviewPath = "Settings → System → Test a fix in FTW"
	coreRepairLifetime   = time.Hour
	coreRepairSlots      = 8
)

type repairView struct {
	ID         string              `json:"id"`
	BaseCommit string              `json:"base_commit"`
	Suite      string              `json:"suite"`
	SHA256     string              `json:"sha256"`
	Size       int                 `json:"size_bytes"`
	Received   int                 `json:"received_bytes"`
	State      string              `json:"state"`
	Error      string              `json:"error,omitempty"`
	Patch      string              `json:"patch,omitempty"`
	Receipt    *corerepair.Receipt `json:"receipt,omitempty"`
}

type repairDraft struct {
	repairView
	owner     string
	patch     string
	updated   time.Time
	authorize func() error
	cancel    context.CancelFunc
}

type coreRepairLab struct {
	mu     sync.Mutex
	drafts map[string]*repairDraft
}

type repairResponse struct {
	Available          bool         `json:"available"`
	BaseCommit         string       `json:"base_commit"`
	Review             string       `json:"review"`
	Draft              *repairView  `json:"draft,omitempty"`
	Drafts             []repairView `json:"drafts"`
	CommunityAvailable bool         `json:"community_available"`
	CommunityDraftID   string       `json:"community_draft_id,omitempty"`
}

func (s *Server) repairResponse(draft *repairView) repairResponse {
	return repairResponse{
		Available:          s.deps.CoreRepairWorker != nil && corerepair.IsHex(s.deps.CoreRepairBase, 40),
		BaseCommit:         s.deps.CoreRepairBase,
		Review:             coreRepairReviewPath,
		Draft:              draft,
		Drafts:             []repairView{},
		CommunityAvailable: s.deps.CommunityCases != nil,
	}
}

func (l *coreRepairLab) list(owner string) []repairView {
	views := make([]repairView, 0, len(l.drafts))
	for _, draft := range l.drafts {
		if owner == "" || draft.owner == owner {
			views = append(views, draft.repairView)
		}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].ID < views[j].ID })
	return views
}

func (l *coreRepairLab) prune(now time.Time) {
	for id, draft := range l.drafts {
		if draft.cancel == nil && now.Sub(draft.updated) >= coreRepairLifetime {
			delete(l.drafts, id)
		}
	}
}

func validRepairSuite(suite string) bool {
	switch suite {
	case "core", "api", "drivers", "control":
		return true
	}
	return false
}

func (s *Server) handleAgentCoreRepair(w http.ResponseWriter, r *http.Request, call protocol.SetupCoreRepair) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" || !caller.Scopes.Has(protocol.ScopeDiagRun) {
		repairError(w, http.StatusForbidden, "Connect as an assistant with setup and diagnostic access.")
		return
	}
	l := s.coreRepair
	l.mu.Lock()
	defer l.mu.Unlock()
	if !setupAuthority(w, r) {
		return
	}
	now := time.Now()
	l.prune(now)
	switch call.Action {
	case "stage":
		if call.ID != "" || !corerepair.IsHex(call.BaseCommit, 40) || !validRepairSuite(call.Suite) ||
			!corerepair.IsHex(call.SHA256, 64) || call.SizeBytes < 1 || call.SizeBytes > protocol.CoreRepairPatchBytes ||
			call.Offset < 0 || call.Offset > call.SizeBytes || len(call.PatchChunk) < 1 ||
			len(call.PatchChunk) > protocol.CoreRepairChunkBytes || len(call.PatchChunk) > call.SizeBytes-call.Offset ||
			!utf8.ValidString(call.PatchChunk) {
			repairError(w, http.StatusBadRequest, "Send the Core commit, suite and ordered UTF-8 patch chunks with their SHA-256.")
			return
		}
		if !s.repairResponse(nil).Available {
			repairError(w, http.StatusServiceUnavailable, "A repair worker is unavailable for this Core build.")
			return
		}
		if call.BaseCommit != s.deps.CoreRepairBase {
			repairError(w, http.StatusConflict, "The patch must target the exact running Core commit. Read status before retrying.")
			return
		}
		view, status, message := l.stage(caller.Subject, call, now)
		if view == nil {
			repairError(w, status, message)
			return
		}
		writeJSON(w, http.StatusOK, s.repairResponse(view))
	case "status", "test":
		if call.BaseCommit != "" || call.Suite != "" || call.SizeBytes != 0 || call.Offset != 0 || call.PatchChunk != "" ||
			call.Action == "status" && call.SHA256 != "" ||
			call.Action == "test" && (!corerepair.IsHex(call.ID, 32) || !corerepair.IsHex(call.SHA256, 64)) {
			repairError(w, http.StatusBadRequest, "Read status by ID, or request a test with the draft ID and SHA-256.")
			return
		}
		if call.ID == "" {
			result := s.repairResponse(nil)
			result.Drafts = l.list(caller.Subject)
			writeJSON(w, http.StatusOK, result)
			return
		}
		draft := l.drafts[call.ID]
		if draft == nil || draft.owner != caller.Subject || call.Action == "test" && draft.SHA256 != call.SHA256 {
			repairError(w, http.StatusNotFound, "This exact Core patch was not found.")
			return
		}
		if call.Action == "test" {
			if draft.State == "uploading" {
				repairError(w, http.StatusConflict, "Finish uploading the patch first.")
				return
			}
			if draft.State == "staged" || draft.State == "awaiting_approval" {
				draft.State, draft.updated = "awaiting_approval", now
				draft.authorize, _ = r.Context().Value(setupAuthorityKey{}).(func() error)
			}
		}
		writeJSON(w, http.StatusOK, s.repairResponse(&draft.repairView))
	default:
		repairError(w, http.StatusBadRequest, "Choose stage, status or test. The owner approves tests in FTW.")
	}
}

func (l *coreRepairLab) stage(owner string, call protocol.SetupCoreRepair, now time.Time) (*repairView, int, string) {
	var draft *repairDraft
	for _, existing := range l.drafts {
		if existing.owner == owner && existing.SHA256 == call.SHA256 &&
			existing.BaseCommit == call.BaseCommit && existing.Suite == call.Suite {
			draft = existing
			break
		}
	}
	if draft == nil {
		if call.Offset != 0 || len(l.drafts) >= coreRepairSlots {
			return nil, http.StatusConflict, "Start at byte zero or discard an old patch in Settings → System."
		}
		var id [16]byte
		_, _ = rand.Read(id[:])
		draft = &repairDraft{owner: owner, updated: now, repairView: repairView{
			ID: hex.EncodeToString(id[:]), BaseCommit: call.BaseCommit, Suite: call.Suite,
			SHA256: call.SHA256, Size: call.SizeBytes, State: "uploading",
		}}
		l.drafts[draft.ID] = draft
	}
	if draft.Size != call.SizeBytes || call.Offset > draft.Received {
		return nil, http.StatusConflict, "Patch byte count or offset changed. Read the draft status before retrying."
	}
	if call.Offset < draft.Received {
		end := call.Offset + len(call.PatchChunk)
		if end > draft.Received || draft.patch[call.Offset:end] != call.PatchChunk {
			return nil, http.StatusConflict, "Those bytes do not match the existing patch."
		}
		return &draft.repairView, http.StatusOK, ""
	}
	draft.patch += call.PatchChunk
	draft.Received, draft.updated = len(draft.patch), now
	if draft.Received == draft.Size {
		digest := sha256.Sum256([]byte(draft.patch))
		if hex.EncodeToString(digest[:]) != draft.SHA256 {
			delete(l.drafts, draft.ID)
			return nil, http.StatusUnprocessableEntity, "The patch does not match the SHA-256. Start again at byte zero."
		}
		draft.State = "staged"
	}
	return &draft.repairView, http.StatusOK, ""
}

func (s *Server) handleCoreRepairReview(w http.ResponseWriter, r *http.Request) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner {
		repairError(w, http.StatusForbidden, "Open FTW as a local owner to review a Core patch.")
		return
	}
	if _, ok := s.agentsGate(w, r, true); !ok {
		return
	}
	defer r.Body.Close()
	var req struct{ Action, ID, SHA256 string }
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err != nil || !json.Valid(body) || decoder.Decode(&req) != nil {
		repairError(w, http.StatusBadRequest, "Invalid Core repair review request.")
		return
	}
	l := s.coreRepair
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.prune(now)
	if req.Action == "list" && req.ID == "" && req.SHA256 == "" {
		result := s.repairResponse(nil)
		result.Drafts = l.list("")
		writeJSON(w, http.StatusOK, result)
		return
	}
	draft := l.drafts[req.ID]
	if draft == nil || draft.SHA256 != req.SHA256 {
		repairError(w, http.StatusNotFound, "This exact Core patch was not found.")
		return
	}
	view := draft.repairView
	switch req.Action {
	case "prepare_case":
		if s.deps.CommunityCases == nil || draft.Receipt == nil ||
			(draft.State != "passed" && draft.State != "failed") {
			repairError(w, http.StatusConflict, "A completed local Core test is required to prepare a case.")
			return
		}
		report := protocol.CommunityCaseReport{
			Schema: protocol.CommunityCaseSchema, Category: "other",
			Title: "Core repair test", Observed: "The isolated test did not pass.",
			Evidence: s.communityEvidence("", ""),
		}
		report.Evidence.TestKind, report.Evidence.Outcome = "isolated", "fail"
		report.Evidence.CoreCommit = draft.Receipt.BaseCommit
		report.Evidence.Suite = draft.Receipt.Suite
		report.Evidence.PatchSHA256 = draft.Receipt.PatchSHA256
		report.Evidence.CandidateSHA256 = draft.Receipt.CandidateSHA256
		report.Evidence.OccurredAt = draft.updated.UTC().Format(time.RFC3339)
		if draft.State == "passed" {
			report.Observed = "The isolated test passed on the Core candidate."
			report.Evidence.Outcome = "pass"
		}
		prepared, err := s.newCommunityDraft(draft.owner, report)
		if err != nil {
			repairError(w, http.StatusConflict, err.Error())
			return
		}
		reply := s.repairResponse(&view)
		reply.CommunityDraftID = prepared.ID
		writeJSON(w, http.StatusOK, reply)
		return
	case "read":
		if draft.State == "uploading" {
			repairError(w, http.StatusConflict, "Wait for the patch upload to finish.")
			return
		}
		view.Patch = draft.patch
	case "test":
		if draft.cancel != nil {
			writeJSON(w, http.StatusAccepted, s.repairResponse(&view))
			return
		}
		if draft.State != "awaiting_approval" || !s.repairResponse(nil).Available ||
			draft.BaseCommit != s.deps.CoreRepairBase || draft.authorize == nil || draft.authorize() != nil {
			repairError(w, http.StatusConflict, "The exact patch, current assistant grant and configured worker are required.")
			return
		}
		for _, other := range l.drafts {
			if other.cancel != nil {
				repairError(w, http.StatusConflict, "A repair job is already running.")
				return
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), corerepair.Timeout)
		draft.State, draft.cancel, draft.updated = "testing", cancel, now
		job := corerepair.Job{ID: draft.ID, BaseCommit: draft.BaseCommit, Suite: draft.Suite, SHA256: draft.SHA256, Patch: draft.patch}
		go s.runCoreRepair(ctx, cancel, draft, job, draft.authorize)
		slog.Info("owner approved Core repair test", "draft", draft.ID, "sha256", draft.SHA256, "owner", caller.Subject)
		writeJSON(w, http.StatusAccepted, s.repairResponse(&draft.repairView))
		return
	case "cancel":
		if draft.cancel != nil {
			draft.cancel()
		} else if draft.State == "awaiting_approval" {
			draft.State, draft.authorize = "staged", nil
		}
		view = draft.repairView
	case "discard":
		if draft.cancel != nil {
			repairError(w, http.StatusConflict, "Cancel the job and wait for the worker to stop before discarding.")
			return
		}
		delete(l.drafts, draft.ID)
		writeJSON(w, http.StatusOK, s.repairResponse(nil))
		return
	default:
		repairError(w, http.StatusBadRequest, "Unknown Core repair review action.")
		return
	}
	writeJSON(w, http.StatusOK, s.repairResponse(&view))
}

func (s *Server) runCoreRepair(ctx context.Context, cancel context.CancelFunc, draft *repairDraft, job corerepair.Job, authorize func() error) {
	defer cancel()
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if authorize() != nil {
					cancel()
					return
				}
			}
		}
	}()
	receipt, err := s.deps.CoreRepairWorker.Test(ctx, job)
	l := s.coreRepair
	l.mu.Lock()
	defer l.mu.Unlock()
	draft.cancel, draft.authorize, draft.updated = nil, nil, time.Now()
	switch {
	case ctx.Err() != nil || authorize() != nil:
		draft.State, draft.Error = "stopped", "The test ended or the assistant's access changed."
	case err != nil:
		draft.State, draft.Error = "stopped", "The configured worker did not complete the exact Core test."
	case !receipt.Matches(job):
		draft.State, draft.Error = "stopped", "The result did not prove this exact test."
	default:
		draft.State, draft.Receipt = receipt.Status, &receipt
	}
}

func repairError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
