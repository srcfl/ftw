package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/communitycase"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/protocol"
)

// A draft lives for an hour on the box and never changes; staging again
// makes a new one. The user confirms one draft by its id.
const communityDraftTTL = time.Hour
const communityDraftLimit = 8

const communityNext = "Show the user this exact case, with any code in it. FTW publishes it as a public GitHub issue. Send it only after the user says yes in this chat: community_case send with this id and confirmed true. The owner can also send or withdraw it in FTW → Settings → System → Cases sent to FTW."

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

// caseFailure is an error with a stable code an assistant can act on.
type caseFailure struct {
	status  int
	code    string
	message string
}

func (e *caseFailure) Error() string { return e.message }

func caseRefusal(status int, code, message string) *caseFailure {
	return &caseFailure{status: status, code: code, message: message}
}

func (s *Server) newCommunityDraft(actor string, report protocol.CommunityCaseReport) (communityDraft, error) {
	if err := report.Validate(); err != nil {
		return communityDraft{}, caseRefusal(http.StatusBadRequest, "E_CASE_INVALID", "The case is incomplete or too large: "+err.Error()+".")
	}
	drafts := s.communityDrafts
	drafts.mu.Lock()
	defer drafts.mu.Unlock()
	now := time.Now()
	for id, item := range drafts.items {
		if now.Sub(item.At) >= communityDraftTTL {
			delete(drafts.items, id)
		}
	}
	sum := communitycase.Hash(report)
	for _, prior := range drafts.items {
		if prior.Actor == actor && prior.SHA256 == sum {
			return prior, nil
		}
	}
	if len(drafts.items) >= communityDraftLimit {
		return communityDraft{}, caseRefusal(http.StatusTooManyRequests, "E_CASE_DRAFTS_FULL", "There are too many open drafts. Send or wait for one to expire within an hour.")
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
	return draft, ok && time.Since(draft.At) < communityDraftTTL
}

func (s *Server) dropCommunityDraft(id string) {
	s.communityDrafts.mu.Lock()
	defer s.communityDrafts.mu.Unlock()
	delete(s.communityDrafts.items, id)
}

// openCommunityDrafts are the drafts no one has sent, newest first; with an
// actor, only its own.
func (s *Server) openCommunityDrafts(actor string) []communityDraft {
	s.communityDrafts.mu.Lock()
	defer s.communityDrafts.mu.Unlock()
	drafts := make([]communityDraft, 0)
	for _, draft := range s.communityDrafts.items {
		if (actor == "" || draft.Actor == actor) && time.Since(draft.At) < communityDraftTTL {
			drafts = append(drafts, draft)
		}
	}
	for i := 1; i < len(drafts); i++ {
		for j := i; j > 0 && drafts[j].At.After(drafts[j-1].At); j-- {
			drafts[j], drafts[j-1] = drafts[j-1], drafts[j]
		}
	}
	return drafts
}

// sendCommunityDraft queues a confirmed draft in the outbox.
func (s *Server) sendCommunityDraft(draft communityDraft) (communitycase.View, error) {
	view, err := s.deps.CommunityCases.Approve(draft.Report, draft.Actor)
	if errors.Is(err, communitycase.ErrQueueFull) {
		return view, caseRefusal(http.StatusServiceUnavailable, "E_CASE_QUEUE_FULL", "Sixteen cases still wait for FTW. Withdraw one in FTW → Settings → System, then send again.")
	}
	if err != nil {
		return view, caseRefusal(http.StatusServiceUnavailable, "E_CASE_UNAVAILABLE", "FTW could not save the case on the box.")
	}
	s.dropCommunityDraft(draft.ID)
	return view, nil
}

func (s *Server) handleAgentCommunityCase(w http.ResponseWriter, r *http.Request, call protocol.SetupCommunityCase) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" || !caller.Scopes.Has(protocol.ScopeDiagRun) {
		caseError(w, caseRefusal(http.StatusForbidden, "E_CASE_FORBIDDEN", "Connect as an assistant with setup and diagnostic access."))
		return
	}
	if s.deps.CommunityCases == nil {
		caseError(w, caseRefusal(http.StatusServiceUnavailable, "E_CASE_UNAVAILABLE", "Cases are unavailable on this box."))
		return
	}
	switch call.Action {
	case "stage":
		report, err := s.communityReport(call)
		if err != nil {
			caseError(w, err)
			return
		}
		draft, err := s.newCommunityDraft(caller.Subject, report)
		if err != nil {
			caseError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"draft": draft, "sent": false, "next": communityNext})
	case "status":
		writeJSON(w, http.StatusOK, map[string]any{
			"drafts": s.openCommunityDrafts(caller.Subject), "cases": s.deps.CommunityCases.List(caller.Subject),
		})
	case "send":
		draft, found := s.communityDraft(call.ID)
		if !found || draft.Actor != caller.Subject {
			caseError(w, caseRefusal(http.StatusNotFound, "E_CASE_DRAFT_MISSING", "No open draft has that id. Read status, or stage the case again."))
			return
		}
		if !call.Confirmed {
			caseError(w, caseRefusal(http.StatusBadRequest, "E_CASE_NOT_CONFIRMED", "Show the user the exact report and send only after they say yes in this chat, with confirmed true."))
			return
		}
		view, err := s.sendCommunityDraft(draft)
		if err != nil {
			caseError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"case": view, "sent": true})
	default:
		caseError(w, caseRefusal(http.StatusBadRequest, "E_CASE_INVALID", "Choose stage, status or send."))
	}
}

// communityReport builds the case from the assistant's words and what the
// box knows itself. A driver fix is the configured device's own Lua file; a
// report that names a device takes only that file's driver id and version.
func (s *Server) communityReport(call protocol.SetupCommunityCase) (protocol.CommunityCaseReport, error) {
	report := protocol.CommunityCaseReport{
		Schema: protocol.CommunityCaseSchema, Title: call.Title, Summary: call.Summary, Evidence: call.Evidence,
		Box: s.communityBox(),
	}
	if call.Fix == nil {
		return report, caseRefusal(http.StatusBadRequest, "E_CASE_INVALID", "A case is a driver fix, a Core fix or a report.")
	}
	switch call.Fix.Kind {
	case protocol.CommunityFixDriver:
		fix, err := s.communityDriverFix(call.Fix.Device)
		if err != nil {
			return report, err
		}
		report.Fix = fix
	case protocol.CommunityFixCore:
		report.Fix = protocol.CommunityFix{
			Kind: protocol.CommunityFixCore, BaseCommit: call.Fix.BaseCommit, Patch: call.Fix.Patch,
			PatchSHA256: protocol.CommunityDigest(call.Fix.Patch), Candidate: call.Fix.Candidate,
		}
	case protocol.CommunityFixReport:
		report.Fix = protocol.CommunityFix{Kind: protocol.CommunityFixReport}
		if call.Fix.Device != "" {
			_, id, version, err := s.communityDeviceSource(call.Fix.Device)
			if err != nil {
				return report, err
			}
			report.Fix.DriverID, report.Fix.DriverVersion = id, version
		}
	default:
		return report, caseRefusal(http.StatusBadRequest, "E_CASE_INVALID", "A case is a driver fix, a Core fix or a report.")
	}
	return report, nil
}

func (s *Server) communityBox() protocol.CommunityBoxFacts {
	facts := protocol.CommunityBoxFacts{CoreVersion: s.deps.Version, Arch: runtime.GOARCH, Runtime: s.deps.CommunityRuntime}
	if facts.Arch != "amd64" && facts.Arch != "arm64" {
		facts.Arch = ""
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
			facts.CoreCommit = commit
		}
	}
	return facts
}

// communityDriverFix reads the Lua file the named device runs, with the
// id and version from its own header, and compares it with the signed or
// bundled copy of the same driver.
func (s *Server) communityDriverFix(device string) (protocol.CommunityFix, error) {
	source, id, version, err := s.communityDeviceSource(device)
	if err != nil {
		return protocol.CommunityFix{}, err
	}
	fix := protocol.CommunityFix{
		Kind: protocol.CommunityFixDriver, DriverID: id, DriverVersion: version,
		Source: source, SourceSHA256: protocol.CommunityDigest(source),
	}
	fix.BaseVersion, fix.BaseSHA256 = s.communityDriverBase(id)
	if fix.BaseSHA256 == fix.SourceSHA256 {
		return fix, caseRefusal(http.StatusConflict, "E_CASE_NO_CHANGE", "The device runs the released driver unchanged. Apply the tested fix to the device first, or send a report.")
	}
	return fix, nil
}

// communityDeviceSource reads the Lua file the named device runs, and the
// driver id and version from its own header.
func (s *Server) communityDeviceSource(device string) (source, id, version string, err error) {
	var path string
	if s.deps.Cfg != nil && s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		for _, d := range s.deps.Cfg.Drivers {
			if d.Name == device {
				path = d.Lua
			}
		}
		s.deps.CfgMu.RUnlock()
	}
	if path == "" {
		return "", "", "", caseRefusal(http.StatusNotFound, "E_CASE_DEVICE_UNKNOWN", "No configured device with a Lua driver has that name. Read setup_status for the names.")
	}
	source, err = readCommunitySource(path)
	if err != nil {
		return "", "", "", caseRefusal(http.StatusBadRequest, "E_CASE_SOURCE_UNREADABLE", "FTW could not read the device's Lua file, or it is larger than 128 KiB.")
	}
	header := drivers.ParseCatalogSource(source)
	if header.ID == "" || header.Version == "" {
		return "", "", "", caseRefusal(http.StatusBadRequest, "E_CASE_NO_DRIVER_HEADER", "The device's Lua file has no DRIVER id and version.")
	}
	return source, header.ID, header.Version, nil
}

// communityDriverBase is the version and hash of the signed or bundled
// driver with this id, or empty for a new driver.
func (s *Server) communityDriverBase(id string) (version, sha string) {
	bundled := s.deps.DriverDir
	if bundled == "" {
		bundled = filepath.Join(filepath.Dir(s.deps.ConfigPath), "drivers")
	}
	managed := ""
	if s.deps.DriverRepository != nil {
		managed = s.deps.DriverRepository.EffectiveDir()
	}
	dirs := map[string]string{"managed": managed, "bundled": bundled}
	entries, err := drivers.LoadCatalogSources(
		drivers.CatalogSource{Dir: managed, Source: "managed"},
		drivers.CatalogSource{Dir: bundled, Source: "bundled"},
	)
	if err != nil {
		return "", ""
	}
	for _, entry := range entries {
		if entry.ID != id || dirs[entry.Source] == "" {
			continue
		}
		source, err := readCommunitySource(filepath.Join(dirs[entry.Source], filepath.FromSlash(strings.TrimPrefix(entry.Path, "drivers/"))))
		if err == nil {
			return entry.Version, protocol.CommunityDigest(source)
		}
	}
	return "", ""
}

func readCommunitySource(path string) (string, error) {
	if !strings.HasSuffix(path, ".lua") {
		return "", errors.New("not a Lua file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, protocol.CommunityFixSourceMax+1))
	if err != nil || len(data) > protocol.CommunityFixSourceMax {
		return "", errors.New("Lua file is unreadable or too large")
	}
	return string(data), nil
}

type ownerCaseRequest struct {
	Action string `json:"action"`
	ID     string `json:"id,omitempty"`
}

// handleCommunityCases is the owner's list in Settings → System: open
// drafts to send, sent cases to follow or withdraw.
func (s *Server) handleCommunityCases(w http.ResponseWriter, r *http.Request) {
	caller, named := apiauth.FromRequest(r)
	host, err := parseAuthority(r.Host)
	if !named || caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner ||
		err != nil || !isLocalAuthority(host) || !isLocalClient(r.RemoteAddr) || hasForwardingHeader(r.Header) {
		caseError(w, caseRefusal(http.StatusForbidden, "E_CASE_FORBIDDEN", "Open FTW as a local owner to send or read cases."))
		return
	}
	box := s.deps.CommunityCases
	if box == nil {
		caseError(w, caseRefusal(http.StatusServiceUnavailable, "E_CASE_UNAVAILABLE", "Cases are unavailable on this box."))
		return
	}
	defer r.Body.Close()
	var req ownerCaseRequest
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err != nil || decoder.Decode(&req) != nil {
		caseError(w, caseRefusal(http.StatusBadRequest, "E_CASE_INVALID", "Invalid case request."))
		return
	}
	switch req.Action {
	case "list":
		writeJSON(w, http.StatusOK, map[string]any{"drafts": s.openCommunityDrafts(""), "cases": box.List("")})
	case "send":
		draft, found := s.communityDraft(req.ID)
		if !found {
			caseError(w, caseRefusal(http.StatusNotFound, "E_CASE_DRAFT_MISSING", "The draft has expired. Ask the assistant to stage it again."))
			return
		}
		view, err := s.sendCommunityDraft(draft)
		if err != nil {
			caseError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, view)
	case "refresh":
		view, err := box.Refresh(r.Context(), req.ID)
		if err != nil {
			caseError(w, caseRefusal(http.StatusServiceUnavailable, "E_CASE_UNAVAILABLE", "FTW could not read this case's status."))
			return
		}
		writeJSON(w, http.StatusOK, view)
	case "retry":
		if err := box.Retry(req.ID); err != nil {
			caseError(w, caseRefusal(http.StatusNotFound, "E_CASE_UNKNOWN", "This case is not waiting to be sent again."))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "withdraw":
		if err := box.Withdraw(r.Context(), req.ID); err != nil {
			caseError(w, caseRefusal(http.StatusServiceUnavailable, "E_CASE_UNAVAILABLE", "FTW could not withdraw this case. Read its status and try again."))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		caseError(w, caseRefusal(http.StatusBadRequest, "E_CASE_INVALID", "Choose list, send, retry, refresh or withdraw."))
	}
}

// StartCommunityCases runs the outbox sender.
func (s *Server) StartCommunityCases(ctx context.Context) {
	if box := s.deps.CommunityCases; box != nil {
		go box.Run(ctx)
	}
}

func caseError(w http.ResponseWriter, err error) {
	var failure *caseFailure
	if !errors.As(err, &failure) {
		failure = caseRefusal(http.StatusServiceUnavailable, "E_CASE_UNAVAILABLE", "FTW could not complete the case request.")
	}
	writeJSON(w, failure.status, map[string]string{"error": failure.message, "code": failure.code})
}
