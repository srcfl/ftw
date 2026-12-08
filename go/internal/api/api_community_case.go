package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/bootincident"
	"github.com/srcfl/ftw/go/internal/communitycase"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/protocol"
)

const communityReview = "FTW → Settings → System → Send to FTW"

type communityDraft struct {
	ID     string                       `json:"id"`
	SHA256 string                       `json:"sha256"`
	Report protocol.CommunityCaseReport `json:"report"`
	Actor  string                       `json:"-"`
	At     time.Time                    `json:"-"`
}

type communityDrafts struct {
	mu    sync.Mutex
	items map[string]communityDraft
}

type ownerCaseRequest struct {
	Action        string                        `json:"action"`
	DraftID       string                        `json:"draft_id,omitempty"`
	SHA256        string                        `json:"sha256,omitempty"`
	ID            string                        `json:"id,omitempty"`
	Target        string                        `json:"target,omitempty"`
	Report        *protocol.CommunityCaseReport `json:"report,omitempty"`
	Auto          *bool                         `json:"auto,omitempty"`
	PublicSummary bool                          `json:"public_summary,omitempty"`
}

func (s *Server) newCommunityDraft(actor string, report protocol.CommunityCaseReport) (communityDraft, error) {
	if err := report.Validate(); err != nil {
		return communityDraft{}, err
	}
	drafts := s.communityDrafts
	drafts.mu.Lock()
	defer drafts.mu.Unlock()
	now := time.Now()
	for id, item := range drafts.items {
		if now.Sub(item.At) >= time.Hour {
			delete(drafts.items, id)
		}
	}
	sum := communitycase.Hash(report)
	for _, prior := range drafts.items {
		if prior.Actor == actor && prior.SHA256 == sum {
			return prior, nil
		}
	}
	if len(drafts.items) >= 16 {
		return communityDraft{}, fmt.Errorf("there are too many open community drafts")
	}
	var id [16]byte
	_, _ = rand.Read(id[:])
	draft := communityDraft{ID: hex.EncodeToString(id[:]), SHA256: sum, Actor: actor, At: now, Report: report}
	drafts.items[draft.ID] = draft
	return draft, nil
}

func (s *Server) communityDraft(id string) (communityDraft, bool) {
	s.communityDrafts.mu.Lock()
	defer s.communityDrafts.mu.Unlock()
	draft, ok := s.communityDrafts.items[id]
	return draft, ok && time.Since(draft.At) < time.Hour
}

func (s *Server) latestCommunityDraft(actor string) *communityDraft {
	s.communityDrafts.mu.Lock()
	defer s.communityDrafts.mu.Unlock()
	var newest *communityDraft
	for _, draft := range s.communityDrafts.items {
		if draft.Actor == actor && time.Since(draft.At) < time.Hour && (newest == nil || draft.At.After(newest.At)) {
			copy := draft
			newest = &copy
		}
	}
	return newest
}

func (s *Server) handleAgentCommunityCase(w http.ResponseWriter, r *http.Request, call protocol.SetupCommunityCase) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" || !caller.Scopes.Has(protocol.ScopeDiagRun) {
		caseError(w, http.StatusForbidden, "Connect as an assistant with setup and diagnostic access.")
		return
	}
	if s.deps.CommunityCases == nil {
		caseError(w, http.StatusServiceUnavailable, "Community cases are unavailable on this box.")
		return
	}
	switch call.Action {
	case "stage":
		draft, err := s.newCommunityDraft(caller.Subject, protocol.CommunityCaseReport{
			Schema: protocol.CommunityCaseSchema, Category: call.Category, Title: call.Title,
			Expected: call.Expected, Observed: call.Observed, ReproductionSteps: call.ReproductionSteps,
			Evidence: s.communityEvidence(call.Category, ""),
		})
		if err != nil {
			caseError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"draft": draft, "review": communityReview, "submitted": false})
	case "status":
		writeJSON(w, http.StatusOK, map[string]any{
			"draft": s.latestCommunityDraft(caller.Subject), "cases": s.deps.CommunityCases.List(caller.Subject), "review": communityReview,
		})
	case "lookup":
		s.communityKnowledge(w, r, s.latestCommunityDraft(caller.Subject))
	default:
		caseError(w, http.StatusBadRequest, "Choose stage, status or lookup.")
	}
}

func (s *Server) handleCommunityCases(w http.ResponseWriter, r *http.Request) {
	caller, named := apiauth.FromRequest(r)
	host, err := parseAuthority(r.Host)
	if !named || caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner ||
		err != nil || !isLocalAuthority(host) || !isLocalClient(r.RemoteAddr) || hasForwardingHeader(r.Header) {
		caseError(w, http.StatusForbidden, "Open FTW as a local owner to send or read cases.")
		return
	}
	box := s.deps.CommunityCases
	if box == nil {
		caseError(w, http.StatusServiceUnavailable, "Community cases are unavailable on this box.")
		return
	}
	defer r.Body.Close()
	var req ownerCaseRequest
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.CommunityCaseMaxBytes))
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err != nil || !json.Valid(data) || decoder.Decode(&req) != nil || len(req.Target) > 160 {
		caseError(w, http.StatusBadRequest, "Invalid community case request.")
		return
	}
	switch req.Action {
	case "list":
		auto, public := box.Auto()
		writeJSON(w, http.StatusOK, map[string]any{
			"cases": box.List(""), "drafts": s.assistantCaseDrafts(), "automatic": auto, "automatic_public_summary": public,
			"fallback": box.Service.URL + "/community",
		})
	case "preview":
		if req.Report == nil {
			caseError(w, http.StatusBadRequest, "Describe what happened before preparing the report.")
			return
		}
		actor := caller.Subject
		var isolatedResult protocol.CommunityCaseEvidence
		if req.DraftID != "" {
			prior, ok := s.communityDraft(req.DraftID)
			if !ok {
				caseError(w, http.StatusNotFound, "The assistant draft has expired. Prepare a new report.")
				return
			}
			actor = prior.Actor
			if prior.Report.Evidence.TestKind == "isolated" {
				isolatedResult = prior.Report.Evidence
			}
		}
		report := *req.Report
		report.Schema = protocol.CommunityCaseSchema
		report.Evidence = isolatedResult
		if report.Evidence.TestKind == "" {
			report.Evidence = s.communityEvidence(report.Category, req.Target)
		}
		draft, err := s.newCommunityDraft(actor, report)
		if err != nil {
			caseError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"draft": draft})
	case "lookup":
		draft, _ := s.communityDraft(req.DraftID)
		s.communityKnowledge(w, r, &draft)
	case "send":
		draft, ok := s.communityDraft(req.DraftID)
		if !ok || draft.SHA256 != req.SHA256 {
			caseError(w, http.StatusConflict, "Review the exact report before sending it.")
			return
		}
		caseView, err := box.Approve(draft.Report, draft.Actor)
		if err != nil {
			caseError(w, http.StatusServiceUnavailable, "FTW could not save the checked report locally.")
			return
		}
		writeJSON(w, http.StatusAccepted, caseView)
	case "refresh":
		view, err := box.Refresh(r.Context(), req.ID)
		if err != nil {
			caseError(w, http.StatusServiceUnavailable, "FTW could not refresh this case.")
			return
		}
		writeJSON(w, http.StatusOK, view)
	case "withdraw":
		if err := box.Withdraw(r.Context(), req.ID); err != nil {
			caseError(w, http.StatusServiceUnavailable, "FTW could not remove this case. Check its current status and try again.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "link":
		link := box.PrivateLink(req.ID)
		if link == "" {
			caseError(w, http.StatusNotFound, "A private link is available once FTW has received this case.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"link": link})
	case "automatic":
		if req.Auto == nil {
			caseError(w, http.StatusBadRequest, "Choose whether to send future typed observations.")
			return
		}
		if err := box.SetAuto(*req.Auto, req.PublicSummary); err != nil {
			caseError(w, http.StatusServiceUnavailable, "FTW could not save the community sharing choice.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"automatic": *req.Auto})
	default:
		caseError(w, http.StatusBadRequest, "Unknown community case action.")
	}
}

func (s *Server) assistantCaseDrafts() []communityDraft {
	s.communityDrafts.mu.Lock()
	defer s.communityDrafts.mu.Unlock()
	drafts := make([]communityDraft, 0)
	// A local owner can review assistant requests. LAN-created form drafts
	// are already in the originating browser and need no extra alert.
	for _, draft := range s.communityDrafts.items {
		if !strings.HasPrefix(draft.Actor, "lan:") && !strings.HasPrefix(draft.Actor, "ha:") &&
			time.Since(draft.At) < time.Hour {
			drafts = append(drafts, draft)
		}
	}
	return drafts
}

func (s *Server) communityKnowledge(w http.ResponseWriter, r *http.Request, draft *communityDraft) {
	if draft == nil || draft.Report.KnowledgeKey() == "" {
		writeJSON(w, http.StatusOK, map[string]any{"known": []communitycase.Knowledge{}})
		return
	}
	known, err := s.deps.CommunityCases.Service.Lookup(r.Context(), draft.Report.KnowledgeKey(), draft.Report.Evidence)
	if err != nil {
		caseError(w, http.StatusServiceUnavailable, "FTW could not check for a known solution.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"known": known})
}

func (s *Server) communityEvidence(category, target string) protocol.CommunityCaseEvidence {
	e := protocol.CommunityCaseEvidence{
		CoreVersion: s.deps.Version, Arch: runtime.GOARCH, Runtime: s.deps.CommunityRuntime,
		Outcome: "observed", TestKind: "observation",
	}
	if e.Arch != "amd64" && e.Arch != "arm64" {
		e.Arch = ""
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		var commit, modified string
		for _, setting := range build.Settings {
			switch setting.Key {
			case "vcs.revision":
				commit = setting.Value
			case "vcs.modified":
				modified = setting.Value
			}
		}
		if modified == "false" {
			e.CoreCommit = commit
		}
	}
	switch category {
	case "crash", "configuration":
		if boot, err := bootincident.Load(s.deps.CommunityBootRoot); err == nil && communityBootCategory(boot.Kind) == category {
			e = communityBootEvidence(e, boot)
		} else if category == "configuration" && s.deps.Cfg != nil && s.deps.CfgMu != nil {
			s.deps.CfgMu.RLock()
			connections := s.deps.Cfg.LoadpointConnections()
			s.deps.CfgMu.RUnlock()
			for _, connection := range connections {
				if connection.Status == "missing" {
					e.FaultCode = "missing_binding"
					break
				}
			}
		}
	case "performance":
		if s.deps.State != nil {
			plans, maxMS, fallbacks, err := s.deps.State.PlannerDay(time.Now().Add(-time.Hour).UnixMilli())
			if err == nil && plans > 0 && !math.IsNaN(maxMS) && !math.IsInf(maxMS, 0) && maxMS >= 0 && maxMS <= 1<<50 {
				e.Measurement = &protocol.CommunityMeasurement{Metric: "planner_ms", Value: int64(maxMS), Samples: min(plans, 1_000_000)}
				if fallbacks >= 3 {
					e.FaultCode = "planner_fallback"
				}
			}
		}
	case "hardware":
		if target == "" || s.deps.Tel == nil {
			break
		}
		entries, _ := s.driverCatalogReply()["entries"].([]drivers.CatalogEntry)
		for _, item := range entries {
			if !slices.Contains(item.UsedBy, target) || (item.Source != "bundled" && item.Source != "managed") {
				continue
			}
			e.DriverID, e.DriverVersion = item.ID, item.Version
			if len(item.Protocols) == 1 && slices.Contains([]string{"mqtt", "modbus", "http", "ocpp", "serial"}, item.Protocols[0]) {
				e.Transport = item.Protocols[0]
			}
			health := s.deps.Tel.DriverHealth(target)
			if health == nil || health.LastSuccess == nil {
				e.FaultCode = "missing_measurement"
			} else if health.ShownStatus(time.Now()) == telemetry.StatusOffline {
				e.FaultCode = "driver_offline"
			} else {
				e.FaultCode = "driver_observed"
			}
			break
		}
	}
	return classifyCommunityChannel(e)
}

func communityBootEvidence(e protocol.CommunityCaseEvidence, boot bootincident.Observation) protocol.CommunityCaseEvidence {
	if boot.Release != "" && boot.Release != e.CoreVersion {
		e.CoreVersion, e.CoreCommit = boot.Release, ""
	}
	e.Runtime, e.OccurredAt = string(boot.Platform), boot.ObservedAt.UTC().Format(time.RFC3339)
	e.FaultCode = string(boot.Kind)
	if boot.Kind == bootincident.OutOfMemory {
		e.FaultCode = "oom_kill"
	}
	return classifyCommunityChannel(e)
}

func classifyCommunityChannel(e protocol.CommunityCaseEvidence) protocol.CommunityCaseEvidence {
	switch {
	case strings.Contains(e.CoreVersion, "-beta."):
		e.Channel = "beta"
	case strings.HasPrefix(e.CoreVersion, "v0."):
		e.Channel = "stable"
	default:
		e.Channel = "dev"
	}
	return e
}

func communityBootCategory(kind bootincident.Kind) string {
	switch kind {
	case bootincident.SelectionFailed, bootincident.ExecFailed, bootincident.ProbationRecovery:
		return "configuration"
	default:
		return "crash"
	}
}

// StartCommunityCases runs only the optional typed uploader. It reads a
// separate boot record, so an incident survives slow or failed Core startup.
func (s *Server) StartCommunityCases(ctx context.Context) {
	box := s.deps.CommunityCases
	if box == nil {
		return
	}
	go box.Run(ctx, func() {
		enabled, _ := box.Auto()
		if !enabled || s.deps.CommunityBootRoot == "" {
			return
		}
		boot, err := bootincident.Load(s.deps.CommunityBootRoot)
		if err != nil {
			return
		}
		category := communityBootCategory(boot.Kind)
		evidence := communityBootEvidence(s.communityEvidence("", ""), boot)
		report := protocol.CommunityCaseReport{
			Schema: protocol.CommunityCaseSchema, Category: category, Title: "Core startup or exit observation",
			Evidence: evidence,
		}
		key := string(boot.Platform) + "/" + string(boot.Kind) + "/" + boot.ObservedAt.UTC().Format(time.RFC3339Nano)
		if err := box.Observe(report, boot.ObservedAt, key); err != nil {
			slog.Warn("community boot observation could not be queued")
		}
	})
}

func caseError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
