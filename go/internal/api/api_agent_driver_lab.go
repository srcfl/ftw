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
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/driverlab"
)

// An assistant with setup access develops a Lua driver here: it reads the
// source a device runs, stages a draft, tests it read-only, runs it on the
// device for a limited time and keeps it. The owner agrees in chat; every
// action that touches a device or a file needs a live grant, and all but
// revert, which only puts the previous driver back, need confirmed. The
// assistant sets confirmed, so FTW cannot tell the owner's yes from an
// injected one: the owner's controls in FTW are the backstop.
const (
	labChunkMax       = 4 << 10
	labAssistantSlots = 4
	labSlots          = 16
	labLifetime       = time.Hour
)

// labMQTTWait is how long an MQTT test waits for a fresh message.
var labMQTTWait = 20 * time.Second

// Stable error codes. FTW Cloud matches these, never the message text.
const (
	labInvalid          = "invalid"
	labNotFound         = "not_found"
	labBusy             = "busy"
	labNeedsConfirm     = "needs_confirmation"
	labUnsupported      = "unsupported"
	labTrialNotObserved = "trial_not_observed"
	labTrialBudget      = "trial_budget"
	labAccessEnded      = "access_ended"
	labFailed           = "failed"
)

type labRequest struct {
	Action    string   `json:"action"`
	ID        string   `json:"id,omitempty"`
	SHA256    string   `json:"sha256,omitempty"`
	Size      int      `json:"size_bytes,omitempty"`
	Offset    int      `json:"offset,omitempty"`
	Chunk     string   `json:"source_chunk,omitempty"`
	Device    string   `json:"device,omitempty"`
	Topic     string   `json:"topic,omitempty"`
	ReadURLs  []string `json:"read_urls,omitempty"`
	Minutes   int      `json:"minutes,omitempty"`
	Confirmed bool     `json:"confirmed,omitempty"`
}

// only reports whether req sets nothing beyond action and the named fields.
func (req labRequest) only(fields ...string) bool {
	rest := req
	rest.Action = ""
	for _, field := range fields {
		switch field {
		case "id":
			rest.ID = ""
		case "sha256":
			rest.SHA256 = ""
		case "upload":
			rest.Size, rest.Offset, rest.Chunk = 0, 0, ""
		case "device":
			rest.Device = ""
		case "topic":
			rest.Topic = ""
		case "read_urls":
			rest.ReadURLs = nil
		case "minutes":
			rest.Minutes = 0
		case "confirmed":
			rest.Confirmed = false
		}
	}
	return reflect.DeepEqual(rest, labRequest{})
}

type labDraftView struct {
	ID        string        `json:"id"`
	SHA256    string        `json:"sha256"`
	Size      int           `json:"size_bytes"`
	Received  int           `json:"received_bytes"`
	State     string        `json:"state"`
	Test      *labTestView  `json:"test,omitempty"`
	Trial     *labTrialView `json:"temporary_trial,omitempty"`
	Assistant string        `json:"assistant,omitempty"`
	Source    string        `json:"source,omitempty"`
}

type labDraft struct {
	labDraftView
	owner, source string
	updated       time.Time
	trial         *labTrial
}

type driverLab struct {
	mu        sync.Mutex
	drafts    map[string]*labDraft
	testing   bool
	supported bool
	hardware  func(context.Context, driverlab.HardwareInput, func(context.Context, driverlab.DeviceRead) driverlab.DeviceAnswer) (driverlab.HardwareResult, error)
}

func newDriverLab() *driverLab {
	return &driverLab{drafts: make(map[string]*labDraft), supported: driverlab.Supported(), hardware: driverlab.Hardware}
}

// prune drops drafts an hour after their last use. A draft whose trial still
// runs stays: its evidence and its keep belong to it.
func (l *driverLab) prune(now time.Time) {
	for id, draft := range l.drafts {
		if draft.State == "testing" || draft.trial != nil && now.Before(draft.trial.expires) {
			continue
		}
		if now.Sub(draft.updated) >= labLifetime {
			delete(l.drafts, id)
		}
	}
}

type labError struct {
	status        int
	code, message string
}

func writeLabError(w http.ResponseWriter, e labError) {
	writeJSON(w, e.status, map[string]string{"code": e.code, "error": e.message})
}

// labView is a draft as its assistant or the owner sees it. The source goes
// only to the owner, and only when they open one draft.
func (s *Server) labView(d *labDraft, owner bool) labDraftView {
	view := d.labDraftView
	view.Trial = s.labTrialEvidence(d)
	if owner {
		view.Assistant = d.owner
	}
	return view
}

func (s *Server) labList(owner string) []labDraftView {
	views := []labDraftView{}
	for _, d := range s.driverLab.drafts {
		if owner == "" || d.owner == owner {
			views = append(views, s.labView(d, owner == ""))
		}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].ID < views[j].ID })
	return views
}

func validLabDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && strings.ToLower(value) == value
}

func (s *Server) handleAgentDriverLab(w http.ResponseWriter, r *http.Request) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Role != apiauth.RoleAgent || caller.Subject == "" {
		writeLabError(w, labError{http.StatusForbidden, labAccessEnded, "Connect as an assistant with setup access."})
		return
	}
	var req labRequest
	if err := readLabRequest(r, &req); err != nil {
		writeLabError(w, labError{http.StatusBadRequest, labInvalid, "Invalid driver lab request."})
		return
	}
	if !labAuthority(w, r) {
		return
	}
	if e := checkLabRequest(req); e != nil {
		writeLabError(w, *e)
		return
	}
	switch req.Action {
	case "source":
		s.labSource(w, req.Device)
		return
	case "test":
		// A test can wait for the device for half a minute. It holds the
		// draft, not the lab lock.
		s.labTest(w, r, caller.Subject, req)
		return
	}
	l := s.driverLab
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.prune(now)
	if req.Action == "stage" {
		d, e := l.stage(caller.Subject, req, now)
		if e != nil {
			writeLabError(w, *e)
			return
		}
		writeJSON(w, http.StatusOK, s.labView(d, false))
		return
	}
	if req.Action == "status" && req.ID == "" {
		writeJSON(w, http.StatusOK, map[string]any{"drafts": s.labList(caller.Subject)})
		return
	}
	if req.Action == "revert" {
		s.labRevert(w, r, caller.Subject, req.Device)
		return
	}
	d := l.drafts[req.ID]
	if d == nil || d.owner != caller.Subject || req.SHA256 != "" && req.SHA256 != d.SHA256 {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "No draft with that ID and SHA-256. It may have expired or FTW may have restarted. Stage the source again."})
		return
	}
	switch req.Action {
	case "status":
		writeJSON(w, http.StatusOK, s.labView(d, false))
	case "trial":
		s.labStartTrial(w, r, d, req)
	case "keep":
		s.labKeep(w, d, req.Device, false)
	case "save":
		s.labSave(w, d)
	case "discard":
		if d.State == "testing" || d.trial != nil && s.labTrialRunning(d) {
			writeLabError(w, labError{http.StatusConflict, labBusy, "Revert or keep this draft's trial, or wait for its test, before you discard it."})
			return
		}
		delete(l.drafts, d.ID)
		slog.Info("assistant discarded Lua driver draft", "assistant", caller.Subject, "draft", d.ID, "sha256", d.SHA256)
		writeJSON(w, http.StatusOK, map[string]bool{"discarded": true})
	}
}

// checkLabRequest checks each action's fields before any state is read.
func checkLabRequest(req labRequest) *labError {
	invalid := func(message string) *labError {
		return &labError{http.StatusBadRequest, labInvalid, message}
	}
	exact := validLabDigest(req.SHA256) && req.ID != ""
	switch req.Action {
	case "stage":
		if !req.only("sha256", "upload") || !validLabDigest(req.SHA256) || req.Size < 1 || req.Size > driverlab.MaxSourceBytes ||
			req.Offset < 0 || req.Offset > req.Size || len(req.Chunk) < 1 || len(req.Chunk) > labChunkMax ||
			len(req.Chunk) > req.Size-req.Offset || !utf8.ValidString(req.Chunk) {
			return invalid("Send a valid SHA-256, byte count and ordered UTF-8 chunks.")
		}
	case "status":
		if !req.only("id") {
			return invalid("Status takes only an optional draft ID.")
		}
	case "source":
		if !req.only("device") || req.Device == "" {
			return invalid("Source takes the name of a configured device.")
		}
	case "test":
		if !req.only("id", "sha256", "device", "topic", "read_urls", "confirmed") || !exact || req.Device == "" {
			return invalid("Test takes the draft ID, SHA-256, device and, for MQTT or HTTP, the topic or read URLs.")
		}
	case "trial":
		if !req.only("id", "sha256", "device", "minutes", "confirmed") || !exact || req.Device == "" ||
			req.Minutes < 0 || req.Minutes > int(draftMaxWindow/time.Minute) {
			return invalid("Trial takes the draft ID, SHA-256, device and 1 to 60 minutes.")
		}
	case "keep":
		if !req.only("id", "sha256", "device", "confirmed") || !exact || req.Device == "" {
			return invalid("Keep takes the draft ID, SHA-256 and device of the running trial.")
		}
	case "revert":
		if !req.only("device", "confirmed") || req.Device == "" {
			return invalid("Revert takes the device of the running trial.")
		}
	case "save":
		if !req.only("id", "sha256", "confirmed") || !exact {
			return invalid("Save takes the draft ID and SHA-256.")
		}
	case "discard":
		if !req.only("id", "sha256") || req.ID == "" || req.SHA256 != "" && !validLabDigest(req.SHA256) {
			return invalid("Discard takes the draft ID.")
		}
	default:
		return invalid("Choose stage, status, source, test, trial, keep, revert, save or discard.")
	}
	switch req.Action {
	case "test", "trial", "keep", "save":
		if !req.Confirmed {
			return &labError{http.StatusBadRequest, labNeedsConfirm, "Ask the owner in chat first. Then send the same request with confirmed: true."}
		}
	}
	return nil
}

// labAuthority checks the assistant's live setup grant.
func labAuthority(w http.ResponseWriter, r *http.Request) bool {
	if err := setupWriteCheck(r)(); err != nil {
		denied := err.(*setupAccessError)
		writeLabError(w, labError{denied.status, labAccessEnded, denied.Error()})
		return false
	}
	return true
}

func (l *driverLab) stage(owner string, req labRequest, now time.Time) (*labDraft, *labError) {
	var d *labDraft
	var oldestUpload *labDraft
	mine := 0
	for _, existing := range l.drafts {
		if existing.owner != owner {
			continue
		}
		mine++
		if existing.SHA256 == req.SHA256 {
			d = existing
		}
		if existing.State == "uploading" && (oldestUpload == nil || existing.updated.Before(oldestUpload.updated)) {
			oldestUpload = existing
		}
	}
	if d == nil {
		if req.Offset != 0 {
			return nil, &labError{http.StatusConflict, labNotFound, "Draft upload expired. Start again at byte 0."}
		}
		if mine >= labAssistantSlots && oldestUpload != nil {
			delete(l.drafts, oldestUpload.ID)
			mine--
		}
		if mine >= labAssistantSlots || len(l.drafts) >= labSlots {
			return nil, &labError{http.StatusConflict, labBusy, "FTW holds the most drafts it keeps. Discard a draft you no longer need."}
		}
		d = &labDraft{labDraftView: labDraftView{ID: rand.Text(), SHA256: req.SHA256, Size: req.Size, State: "uploading"}, owner: owner, updated: now}
		l.drafts[d.ID] = d
	}
	if d.Size != req.Size || req.Offset > d.Received {
		return nil, &labError{http.StatusConflict, labInvalid, "Draft byte count or offset changed. Read the draft status before retrying."}
	}
	if req.Offset < d.Received {
		end := req.Offset + len(req.Chunk)
		if end > d.Received || d.source[req.Offset:end] != req.Chunk {
			return nil, &labError{http.StatusConflict, labInvalid, "Those bytes do not match the existing draft."}
		}
		return d, nil
	}
	d.source += req.Chunk
	d.Received = len(d.source)
	d.updated = now
	if d.Received == d.Size {
		hash := sha256.Sum256([]byte(d.source))
		if hex.EncodeToString(hash[:]) != d.SHA256 {
			delete(l.drafts, d.ID)
			return nil, &labError{http.StatusUnprocessableEntity, labInvalid, "Source does not match the upload checksum. Start again at byte 0."}
		}
		d.State = "ready"
		slog.Info("assistant staged Lua driver source", "assistant", owner, "draft", d.ID, "sha256", d.SHA256)
	}
	return d, nil
}

func readLabRequest(r *http.Request, req *labRequest) error {
	defer r.Body.Close()
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 10<<10))
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// handleDriverLabReview is the owner's view of every assistant's drafts and
// trials, on the LAN or through Home Assistant. The owner can end, keep or
// discard what an assistant started.
func (s *Server) handleDriverLabReview(w http.ResponseWriter, r *http.Request) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner {
		writeLabError(w, labError{http.StatusForbidden, labAccessEnded, "Open FTW as a local owner to see assistant drafts."})
		return
	}
	if _, ok := s.agentsGate(w, r, true); !ok {
		return
	}
	var req labRequest
	if err := readLabRequest(r, &req); err != nil {
		writeLabError(w, labError{http.StatusBadRequest, labInvalid, "Invalid driver draft request."})
		return
	}
	l := s.driverLab
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(time.Now())
	if req.Action == "list" && req.only() {
		writeJSON(w, http.StatusOK, map[string]any{"drafts": s.labList("")})
		return
	}
	d := l.drafts[req.ID]
	if !req.only("id", "sha256") || d == nil || req.SHA256 != d.SHA256 {
		writeLabError(w, labError{http.StatusNotFound, labNotFound, "This draft is no longer available."})
		return
	}
	switch req.Action {
	case "source":
		if d.State == "uploading" {
			writeLabError(w, labError{http.StatusConflict, labBusy, "This draft is still uploading."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": d.ID, "sha256": d.SHA256, "source": d.source})
	case "revert":
		if d.trial == nil {
			writeLabError(w, labError{http.StatusConflict, labNotFound, "This draft has no trial."})
			return
		}
		s.labEndTrial(w, r, d.trial.device, func(record draftRecord) bool { return record.TrialSHA == d.SHA256 })
	case "keep":
		if d.trial == nil {
			writeLabError(w, labError{http.StatusConflict, labNotFound, "This draft has no trial."})
			return
		}
		s.labKeep(w, d, d.trial.device, true)
	case "discard":
		if d.State == "testing" || s.labTrialRunning(d) {
			writeLabError(w, labError{http.StatusConflict, labBusy, "Revert or keep the trial, or wait for the test, before you discard this draft."})
			return
		}
		delete(l.drafts, d.ID)
		slog.Info("owner discarded assistant Lua driver draft", "owner", caller.Subject, "draft", d.ID, "sha256", d.SHA256)
		writeJSON(w, http.StatusOK, map[string]bool{"discarded": true})
	default:
		writeLabError(w, labError{http.StatusBadRequest, labInvalid, "Choose list, source, revert, keep or discard."})
	}
}
