package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/driverlab"
)

const (
	labSourceMax = driverlab.MaxSourceBytes
	labChunkMax  = 4 << 10
	labSampleMax = driverlab.MaxSampleBytes
	labSlots     = 12
	labLifetime  = time.Hour
	labGrantLife = 15 * time.Minute
	labProofLife = 10 * time.Minute
	labMQTTWait  = 20 * time.Second
)

const labReviewPath = "Settings → Devices"

type labRequest struct {
	Action    string   `json:"action"`
	ID        string   `json:"id,omitempty"`
	SHA256    string   `json:"sha256,omitempty"`
	Size      int      `json:"size_bytes,omitempty"`
	Offset    int      `json:"offset,omitempty"`
	Chunk     string   `json:"source_chunk,omitempty"`
	Target    string   `json:"target,omitempty"`
	Topic     string   `json:"topic,omitempty"`
	Followups bool     `json:"allow_followups,omitempty"`
	Fixture   string   `json:"fixture,omitempty"`
	ReadURLs  []string `json:"read_urls,omitempty"`
}

type labDraftView struct {
	ID            string            `json:"id"`
	SHA256        string            `json:"sha256"`
	Size          int               `json:"size_bytes"`
	Received      int               `json:"received_bytes"`
	State         string            `json:"state"`
	Error         string            `json:"error,omitempty"`
	Probe         *labProbe         `json:"probe,omitempty"`
	FixtureResult *labFixtureResult `json:"fixture_result,omitempty"`
	Temporary     *labTemporaryView `json:"temporary_trial,omitempty"`
	Source        string            `json:"source,omitempty"`
}

type labProbe struct {
	Target      string                    `json:"target,omitempty"`
	Topic       string                    `json:"topic,omitempty"`
	ObservedMS  int64                     `json:"observed_at_ms"`
	Readings    []driverlab.ReplayReading `json:"readings"`
	Runtime     string                    `json:"runtime,omitempty"`
	Input       string                    `json:"input,omitempty"`
	DeviceReads int                       `json:"device_reads,omitempty"`
	Metrics     []driverlab.ReplayMetric  `json:"metrics,omitempty"`
	fingerprint [32]byte
}

type labFixtureResult struct {
	Fixture string                  `json:"fixture"`
	Input   string                  `json:"input"`
	Runtime string                  `json:"runtime,omitempty"`
	Result  *driverlab.ReplayResult `json:"result,omitempty"`
}

type labDraft struct {
	labDraftView
	owner, source string
	updated       time.Time
	cancel        context.CancelFunc
	temporary     *labTemporary
}

type labAuthorization struct {
	target, topic string
	readURLs      []string
	fingerprint   [32]byte
	expires       time.Time
}

type driverLab struct {
	mu            sync.Mutex
	drafts        map[string]*labDraft
	grants        map[string]labAuthorization
	replay        func(context.Context, string, string, []byte) (driverlab.ReplayResult, error)
	replayFixture func(context.Context, string, string) (driverlab.ReplayResult, error)
	hardware      func(context.Context, driverlab.HardwareInput, func(context.Context, driverlab.DeviceRead) driverlab.DeviceAnswer) (driverlab.HardwareResult, error)
}

func newDriverLab() *driverLab {
	return &driverLab{drafts: make(map[string]*labDraft), grants: make(map[string]labAuthorization), replay: driverlab.Replay, replayFixture: driverlab.ReplayFixture, hardware: driverlab.Hardware}
}

func (l *driverLab) prune(now time.Time) {
	for id, draft := range l.drafts {
		if draft.State != "testing" && now.Sub(draft.updated) >= labLifetime {
			delete(l.drafts, id)
		}
	}
	for owner, grant := range l.grants {
		if !now.Before(grant.expires) {
			delete(l.grants, owner)
		}
	}
}

func (d *labDraft) agentView() labDraftView {
	view := d.labDraftView
	if p := view.Probe; p != nil {
		// The owner has authorized one measurement, not release of local
		// names, topic strings or the underlying message.
		view.Probe = &labProbe{ObservedMS: p.ObservedMS, Readings: p.Readings, Runtime: p.Runtime, Input: p.Input, DeviceReads: p.DeviceReads, Metrics: p.Metrics}
	}
	return view
}

func (s *Server) labList(owner string) []labDraftView {
	l := s.driverLab
	views := make([]labDraftView, 0, len(l.drafts))
	for _, d := range l.drafts {
		if owner == "" {
			view := d.labDraftView
			view.Temporary = s.labTemporaryEvidence(d)
			views = append(views, view)
		} else if d.owner == owner {
			view := d.agentView()
			view.Temporary = s.labTemporaryEvidence(d)
			views = append(views, view)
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
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Connect as an assistant with setup access."})
		return
	}
	var req labRequest
	if err := readLabRequest(r, &req); err != nil || len(req.ReadURLs) != 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid driver draft request. The owner chooses the hardware connection in FTW."})
		return
	}
	l := s.driverLab
	l.mu.Lock()
	defer l.mu.Unlock()
	if !setupAuthority(w, r) {
		return
	}
	now := time.Now()
	l.prune(now)
	if req.Fixture != "" && req.Action != "replay" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Only replay accepts a built-in fixture."})
		return
	}
	switch req.Action {
	case "stage":
		if req.ID != "" || req.Target != "" || req.Topic != "" || req.Followups || !validLabDigest(req.SHA256) ||
			req.Size < 1 || req.Size > labSourceMax || req.Offset < 0 || req.Offset > req.Size ||
			len(req.Chunk) < 1 || len(req.Chunk) > labChunkMax || len(req.Chunk) > req.Size-req.Offset || !utf8.ValidString(req.Chunk) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Send a valid SHA-256, byte count and ordered UTF-8 chunks."})
			return
		}
		d, status, message := l.stage(caller.Subject, req, now)
		if d == nil {
			writeJSON(w, status, map[string]string{"error": message})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"draft": d.agentView(), "review": labReviewPath})
	case "status":
		if req.SHA256 != "" || req.Size != 0 || req.Offset != 0 || req.Chunk != "" || req.Target != "" || req.Topic != "" || req.Followups {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Status accepts only an optional draft ID."})
			return
		}
		if req.ID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"drafts": s.labList(caller.Subject), "review": labReviewPath})
			return
		}
		d := l.drafts[req.ID]
		if d == nil || d.owner != caller.Subject {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Driver draft was not found. It may have expired or FTW may have restarted."})
			return
		}
		view := d.agentView()
		view.Temporary = s.labTemporaryEvidence(d)
		writeJSON(w, http.StatusOK, map[string]any{"draft": view, "review": labReviewPath})
	case "replay":
		if req.Fixture != driverlab.MyUplinkTemperatureFixture || !validLabDigest(req.SHA256) || req.ID == "" ||
			req.Size != 0 || req.Offset != 0 || req.Chunk != "" || req.Target != "" || req.Topic != "" || req.Followups {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Send the draft ID, SHA-256 and a built-in replay fixture."})
			return
		}
		d := l.drafts[req.ID]
		if d == nil || d.owner != caller.Subject || d.SHA256 != req.SHA256 {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Driver draft was not found or its checksum changed."})
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		if !l.reserve(d, cancel) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Finish the upload or wait for the current driver test."})
			return
		}
		d.FixtureResult = &labFixtureResult{Fixture: req.Fixture, Input: "synthetic_http"}
		authorize, _ := r.Context().Value(setupAuthorityKey{}).(func() error)
		go l.testFixture(ctx, d, req.Fixture, authorize)
		writeJSON(w, http.StatusAccepted, map[string]any{"draft": d.agentView(), "review": labReviewPath})
	case "test":
		if !validLabDigest(req.SHA256) || req.ID == "" || req.Size != 0 || req.Offset != 0 || req.Chunk != "" ||
			req.Target != "" || req.Topic != "" || req.Followups {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Test accepts only the draft ID and SHA-256."})
			return
		}
		d := l.drafts[req.ID]
		if d == nil || d.owner != caller.Subject || d.SHA256 != req.SHA256 {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Driver draft was not found or its checksum changed."})
			return
		}
		grant, granted := l.grants[caller.Subject]
		target, found := s.configuredDriver(grant.target)
		if !granted || !found || grant.fingerprint != labTargetFingerprint(target) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Open Settings → Devices, review the draft, and approve follow-up reads from the selected device."})
			return
		}
		authorize, _ := r.Context().Value(setupAuthorityKey{}).(func() error)
		ctx, cancel := context.WithDeadline(context.Background(), grant.expires)
		if !s.startLabTest(d, target, grant.topic, grant.readURLs, ctx, cancel, authorize) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Finish the upload or wait for the current hardware test."})
			return
		}
		slog.Info("assistant repeated approved driver test", "draft", d.ID, "assistant", caller.Subject, "target", grant.target)
		writeJSON(w, http.StatusAccepted, map[string]any{"draft": d.agentView(), "review": labReviewPath})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose stage, status, replay or test. The owner selects the device in FTW."})
	}
}

func (l *driverLab) stage(owner string, req labRequest, now time.Time) (*labDraft, int, string) {
	var d *labDraft
	for _, existing := range l.drafts {
		if existing.owner == owner && existing.SHA256 == req.SHA256 {
			d = existing
			break
		}
	}
	if d == nil {
		if req.Offset != 0 {
			return nil, http.StatusConflict, "Draft upload expired. Start again at byte 0."
		}
		if len(l.drafts) >= labSlots {
			return nil, http.StatusConflict, "FTW has no free draft slots. Discard an old draft in Settings → Devices."
		}
		id := rand.Text()
		d = &labDraft{labDraftView: labDraftView{ID: id, SHA256: req.SHA256, Size: req.Size, State: "uploading"}, owner: owner}
		l.drafts[d.ID] = d
	}
	if d.Size != req.Size || req.Offset > d.Received {
		return nil, http.StatusConflict, "Draft byte count or offset changed. Read the draft status before retrying."
	}
	if req.Offset < d.Received {
		end := req.Offset + len(req.Chunk)
		if end > d.Received || d.source[req.Offset:end] != req.Chunk {
			return nil, http.StatusConflict, "Those bytes do not match the existing draft."
		}
		return d, 0, ""
	}
	d.source += req.Chunk
	d.Received = len(d.source)
	d.updated = now
	if d.Received == d.Size {
		hash := sha256.Sum256([]byte(d.source))
		if hex.EncodeToString(hash[:]) != d.SHA256 {
			delete(l.drafts, d.ID)
			return nil, http.StatusUnprocessableEntity, "Source does not match the upload checksum. Start again at byte 0."
		}
		d.State = "ready"
		slog.Info("assistant staged Lua driver source", "draft", d.ID, "assistant", owner, "sha256", d.SHA256)
	}
	return d, 0, ""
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

type labTarget struct {
	Name      string `json:"name"`
	Topic     string `json:"topic"`
	Protocol  string `json:"protocol"`
	URL       string `json:"url,omitempty"`
	Temporary bool   `json:"temporary_trial,omitempty"`
}

func (s *Server) driverLabTargets() []labTarget {
	targets := []labTarget{}
	if s.deps.Cfg == nil {
		return targets
	}
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
	}
	configured := append([]config.Driver(nil), s.deps.Cfg.Drivers...)
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RUnlock()
	}
	for _, d := range configured {
		protocol := s.labProtocol(d)
		temporary := s.labTemporaryDevice(d)
		if protocol != "" || temporary {
			topic, _ := d.Config["state_topic"].(string)
			readURL, _ := d.Config["url"].(string)
			target := labTarget{Name: d.Name, Topic: topic, Protocol: protocol, Temporary: temporary}
			if protocol == "http" {
				// Pre-fill an exact saved URL when safe to display. The owner
				// still chooses the actual read paths in the review.
				if urls, err := approvedTrialURLs(d, []string{readURL}); err == nil {
					target.URL = urls[0]
				}
			}
			targets = append(targets, target)
		}
	}
	return targets
}

func validLabTopic(topic string) bool {
	return len(topic) > 0 && len(topic) <= 256 && utf8.ValidString(topic) &&
		topic == strings.TrimSpace(topic) && !strings.ContainsAny(topic, "+#\x00") && !strings.HasPrefix(topic, "$")
}

func labTargetFingerprint(d config.Driver) [32]byte {
	// Never send the connection or its fingerprint out of the box.
	data, _ := json.Marshal(d)
	return sha256.Sum256(data)
}

func (s *Server) handleDriverLabReview(w http.ResponseWriter, r *http.Request) {
	caller, ok := apiauth.FromRequest(r)
	if !ok || caller.Kind != apiauth.KindLAN || caller.Role != apiauth.RoleOwner {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Open FTW as a local owner to review a driver draft."})
		return
	}
	if _, ok := s.agentsGate(w, r, true); !ok {
		return
	}
	var req labRequest
	if err := readLabRequest(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid driver review request."})
		return
	}
	if req.Fixture != "" || (len(req.ReadURLs) != 0 && req.Action != "test") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "HTTP read URLs belong to a hardware test. Use the assistant's replay action for a built-in fixture."})
		return
	}
	l := s.driverLab
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.prune(now)
	if req.Action == "list" {
		var latest int64
		for _, grant := range l.grants {
			latest = max(latest, grant.expires.UnixMilli())
		}
		writeJSON(w, http.StatusOK, map[string]any{"drafts": s.labList(""), "targets": s.driverLabTargets(), "authorized": latest != 0, "authorization_expires_at_ms": latest})
		return
	}
	if req.Action == "revoke" {
		for _, draft := range l.drafts {
			if draft.cancel != nil {
				draft.cancel()
			}
		}
		clear(l.grants)
		slog.Info("owner ended assistant driver tests", "owner", caller.Subject)
		writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
		return
	}
	d := l.drafts[req.ID]
	if d == nil || req.SHA256 != d.SHA256 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "This exact draft is no longer available."})
		return
	}
	switch req.Action {
	case "read":
		if d.State != "uploading" {
			view := d.labDraftView
			view.Source = d.source
			writeJSON(w, http.StatusOK, map[string]any{"draft": view})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Wait for the assistant to finish uploading this draft."})
	case "test":
		target, found := s.configuredDriver(req.Target)
		mode := s.labProtocol(target)
		if !found || mode == "" || (mode == "mqtt" && !validLabTopic(req.Topic)) ||
			(mode != "mqtt" && req.Topic != "") || (mode != "http" && len(req.ReadURLs) != 0) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a supported device and approve the connection shown in FTW."})
			return
		}
		var readURLs []string
		if mode == "http" {
			var err error
			readURLs, err = approvedTrialURLs(target, req.ReadURLs)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		if !s.startLabTest(d, target, req.Topic, readURLs, ctx, cancel, nil) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Finish the upload or wait for the current hardware test."})
			return
		}
		if req.Followups {
			l.grants[d.owner] = labAuthorization{target: target.Name, topic: req.Topic, readURLs: readURLs, fingerprint: labTargetFingerprint(target), expires: now.Add(labGrantLife)}
		} else {
			delete(l.grants, d.owner)
		}
		slog.Info("owner approved assistant driver test", "draft", d.ID, "owner", caller.Subject, "target", target.Name)
		writeJSON(w, http.StatusAccepted, map[string]any{"draft": d.labDraftView})
	case "temporary_editor":
		s.showLabTemporaryEditor(w, d, req.Target)
	case "save_local":
		if d.State == "uploading" || d.State == "invalid" || d.State == "testing" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Review the complete Lua draft before saving it."})
			return
		}
		s.saveLabDriver(w, d)
	case "handoff":
		if d.State != "passed" || d.Probe == nil || now.Sub(time.UnixMilli(d.Probe.ObservedMS)) >= labProofLife {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Test this version again before taking the source to the local driver editor."})
			return
		}
		target, found := s.configuredDriver(d.Probe.Target)
		if !found || d.Probe.fingerprint != labTargetFingerprint(target) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "The device connection changed. Test this version again."})
			return
		}
		view := d.labDraftView
		view.Source = d.source
		slog.Info("owner took tested assistant driver source", "draft", d.ID, "owner", caller.Subject, "target", target.Name)
		writeJSON(w, http.StatusOK, map[string]any{"draft": view})
	case "discard":
		if d.State == "testing" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Wait for the current hardware read to end before discarding this draft."})
			return
		}
		delete(l.drafts, d.ID)
		writeJSON(w, http.StatusOK, map[string]bool{"discarded": true})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Unknown driver review action."})
	}
}

// startLabTest is called under the lab lock. Capability and approval checks
// run on one target before the worker gets any data.
func (s *Server) startLabTest(d *labDraft, target config.Driver, topic string, readURLs []string, ctx context.Context, cancel context.CancelFunc, authorize func() error) bool {
	mode := s.labProtocol(target)
	if mode == "" {
		cancel()
		return false
	}
	if !s.driverLab.reserve(d, cancel) {
		return false
	}
	if mode == "mqtt" {
		go s.testLabDraft(ctx, d, target, topic, authorize)
	} else {
		go s.runHardwareDraft(ctx, d, target, mode, readURLs, authorize)
	}
	return true
}

func (l *driverLab) reserve(d *labDraft, cancel context.CancelFunc) bool {
	if d.State == "uploading" {
		cancel()
		return false
	}
	for _, active := range l.drafts {
		if active.State == "testing" {
			cancel()
			return false
		}
	}
	d.State, d.Error, d.Probe, d.FixtureResult, d.updated, d.cancel = "testing", "", nil, nil, time.Now(), cancel
	return true
}

func (l *driverLab) testFixture(ctx context.Context, d *labDraft, fixture string, authorize func() error) {
	var result driverlab.ReplayResult
	var replayErr error
	started := ctx.Err() == nil && (authorize == nil || authorize() == nil)
	if started {
		result, replayErr = l.replayFixture(ctx, d.source, fixture)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	defer d.cancel()
	d.updated, d.State = time.Now(), "failed"
	if !started || ctx.Err() != nil || authorize != nil && authorize() != nil {
		d.Error = "The assistant's access ended or the test was stopped."
		d.FixtureResult = nil
	} else if replayErr != nil {
		d.Error = "The isolated FTW Lua worker could not finish this fixture test."
	} else {
		d.FixtureResult = &labFixtureResult{
			Fixture: fixture, Input: "synthetic_http", Runtime: "ftw_lua", Result: &result,
		}
		if result.SampleConsumed && result.Problem == "" {
			d.State = "passed"
		} else {
			d.Error = "The Lua draft did not pass the synthetic HTTP fixture."
		}
	}
	d.cancel = nil
}

func (s *Server) testLabDraft(ctx context.Context, d *labDraft, target config.Driver, topic string, authorize func() error) {
	l := s.driverLab
	finish := func(state, message string, proof *labProbe) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if ctx.Err() != nil {
			state, message, proof = "failed", "The owner ended this test or its permission expired.", nil
		}
		d.cancel()
		d.cancel = nil
		d.State, d.Error, d.Probe, d.updated = state, message, proof, time.Now()
	}
	mqttConfig := *target.EffectiveMQTT()
	broker, err := s.deps.DriverMQTTFactory("__lab_"+d.ID, &mqttConfig)
	if err != nil {
		finish("failed", "FTW could not connect to the configured MQTT broker.", nil)
		return
	}
	defer broker.Close()
	if err := broker.Subscribe(topic); err != nil {
		finish("failed", "The MQTT broker did not accept the state topic subscription.", nil)
		return
	}
	deadline := time.NewTimer(labMQTTWait)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			finish("failed", "", nil)
			return
		case <-deadline.C:
			finish("failed", "No message on that state topic. In Home Assistant, run the state automation while the test is waiting.", nil)
			return
		case <-ticker.C:
			for _, msg := range broker.PopMessages() {
				if msg.Topic != topic || msg.Retained {
					continue
				}
				if len(msg.Payload) > labSampleMax {
					finish("failed", "The state message is too large for a driver test.", nil)
					return
				}
				proof := &labProbe{Target: target.Name, Topic: topic, Input: "fresh_mqtt", ObservedMS: time.Now().UnixMilli(), fingerprint: labTargetFingerprint(target)}
				if authorize != nil && authorize() != nil {
					finish("failed", "Assistant access ended. Open the driver draft again in FTW.", nil)
					return
				}
				result, err := l.replay(ctx, d.source, topic, []byte(msg.Payload))
				if err == nil {
					proof.Runtime = "ftw_lua"
				}
				if authorize != nil && authorize() != nil {
					finish("failed", "Assistant access ended. Open the driver draft again in FTW.", nil)
					return
				}
				if err != nil || !result.SampleConsumed || result.Reading == nil || result.Problem != "" {
					finish("failed", labReplayFailure(result, err), proof)
					return
				}
				current, found := s.configuredDriver(target.Name)
				if !found || labTargetFingerprint(current) != proof.fingerprint {
					finish("failed", "The MQTT connection changed during the test. Run it again with the current settings.", nil)
					return
				}
				proof.Readings = []driverlab.ReplayReading{*result.Reading}
				finish("passed", "", proof)
				return
			}
		}
	}
}

func labReplayFailure(result driverlab.ReplayResult, err error) string {
	if err != nil {
		return "FTW received the MQTT state message. The isolated Lua worker could not finish this test."
	}
	message := "FTW received the MQTT state message. The Lua draft did not turn it into a valid reading."
	if result.Problem != "" {
		message += " Lua result: " + result.Problem + "."
	}
	if result.Line > 0 {
		message += fmt.Sprintf(" Check line %d.", result.Line)
	}
	return message
}
