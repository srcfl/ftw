package research

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sharing research data is the owner's own yes, off until they turn it on,
// with or without FTW Cloud (Fredrik, 1 December 2026). While it is on the
// box sends every day it still holds, newest first, then each new day once
// it has closed. Turning it off stops the uploads and forgets the key; the
// days already sent stay with research (Fredrik, 8 December 2026). Deleting
// them is a request by email, with the id Settings shows while sharing is on.
//
// A key made before that rule came with the promise that turning sharing off
// deletes everything sent. The box keeps that promise for such a key: off
// asks the receiver to delete everything under its id and retries until the
// receiver confirms.
//
// The household's id is derived from a random key the box keeps. Only the
// key's holder can add or delete episodes under that id, and nobody can get
// the key back from the id. A new yes after a no makes a new key.

const (
	DefaultEndpoint = "https://research.ftw.energy/v1"

	keyKey        = "research.key"
	forwardKey    = "research.forward_day"
	backKey       = "research.back_day"
	deleteKeys    = "research.delete_keys"
	sentKey       = "research.sent_episodes"
	lastUploadKey = "research.last_upload_ms"
	lastErrorKey  = "research.last_error"
	// askedKey records that the owner answered the question, yes or not
	// now, so the box and the apps ask once.
	askedKey = "research.asked"
	// keepsKey marks a key made under the rule that turning sharing off
	// keeps what was sent. A key without it deletes on off.
	keepsKey = "research.stop_keeps"

	backDone = "done"

	// MaxBodyBytes stays under the receiver's 256 KiB limit with room for
	// gzip's variance.
	MaxBodyBytes = 240 << 10
	MaxEpisodes  = 14

	// maxScanDays bounds the days one backfill step looks at, so a long run
	// of empty days never holds the box busy.
	maxScanDays = 21
	// maxHistory is the oldest data Core keeps: five years of hourly history.
	maxHistory = 5 * 366 * 24 * time.Hour
	// settle waits after midnight before a closed day counts, so its last
	// readings are in.
	settle = time.Hour
)

// KV is where the choice and the cursors live: the box's own config table.
type KV interface {
	LoadConfig(key string) (string, bool)
	SaveConfig(key, value string) error
}

type Options struct {
	KV          KV
	Source      Source
	Zone        func() string
	Location    func() *time.Location
	Site        func() SiteShape
	CoreVersion string

	// Allowed is false while a partner controls the site: the partner's
	// contract has to let research in first. Deletions still go.
	Allowed func() bool

	// Endpoint defaults to DefaultEndpoint. HTTP defaults to a client with a
	// 60 s timeout. Tests set both.
	Endpoint    string
	HTTP        *http.Client
	Now         func() time.Time
	ClockSynced func() bool
	Logger      *slog.Logger
}

type Sharer struct {
	opts Options
	log  *slog.Logger
	mu   sync.Mutex // serialises Step and the owner's choice
	wake chan struct{}
}

func New(opts Options) (*Sharer, error) {
	if opts.KV == nil || opts.Source == nil || opts.Zone == nil || opts.Location == nil || opts.Site == nil {
		return nil, errors.New("research: KV, Source, Zone, Location and Site are required")
	}
	if opts.Endpoint == "" {
		opts.Endpoint = DefaultEndpoint
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 60 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ClockSynced == nil {
		opts.ClockSynced = func() bool { return true }
	}
	if opts.Allowed == nil {
		opts.Allowed = func() bool { return true }
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Sharer{opts: opts, log: log.With("component", "research"), wake: make(chan struct{}, 1)}, nil
}

// Status is what Settings shows.
type Status struct {
	Sharing      bool   `json:"sharing"`
	Allowed      bool   `json:"allowed"`
	Asked        bool   `json:"asked"`
	ResearchID   string `json:"research_id,omitempty"`
	Endpoint     string `json:"endpoint"`
	SentEpisodes int    `json:"sent_episodes"`
	LastUploadMS int64  `json:"last_upload_ms,omitempty"`
	// HandledThrough is the newest day the box has sent or skipped for lack
	// of data; BackfillNext is the next older day it will look at.
	HandledThrough string `json:"handled_through_day,omitempty"`
	BackfillNext   string `json:"backfill_next_day,omitempty"`
	BackfillDone   bool   `json:"backfill_done"`
	DeletesPending int    `json:"deletes_pending"`
	// StopDeletes says that turning sharing off deletes what was sent: true
	// only for a key made before off kept the days.
	StopDeletes bool   `json:"stop_deletes"`
	LastError   string `json:"last_error,omitempty"`
}

func (s *Sharer) Status() Status {
	kv := s.opts.KV
	st := Status{Endpoint: s.opts.Endpoint, Allowed: s.opts.Allowed(), Asked: s.load(askedKey) != ""}
	if key := s.load(keyKey); key != "" {
		st.Sharing = true
		st.ResearchID = ResearchID(key)
		st.StopDeletes = s.load(keepsKey) != "1"
	}
	st.SentEpisodes, _ = strconv.Atoi(s.load(sentKey))
	st.LastUploadMS, _ = strconv.ParseInt(s.load(lastUploadKey), 10, 64)
	if st.Sharing {
		if f := s.load(forwardKey); f != "" {
			st.HandledThrough = f
		}
		if b := s.load(backKey); b == backDone {
			st.BackfillDone = true
		} else if b != "" {
			st.BackfillNext = b
		}
	}
	st.DeletesPending = len(splitKeys(s.load(deleteKeys)))
	st.LastError, _ = kv.LoadConfig(lastErrorKey)
	return st
}

// SetSharing records the owner's answer, which also ends the question. Off
// stops the uploads and forgets the key. For a key made before off kept the
// days, off also queues the deletion of every episode under its id.
func (s *Sharer) SetSharing(on bool) (Status, error) {
	s.mu.Lock()
	err := s.setSharing(on)
	s.mu.Unlock()
	if err != nil {
		return s.Status(), err
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return s.Status(), nil
}

func (s *Sharer) setSharing(on bool) error {
	if err := s.opts.KV.SaveConfig(askedKey, "1"); err != nil {
		return err
	}
	key := s.load(keyKey)
	if on == (key != "") {
		return nil
	}
	if on {
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		for _, k := range []string{forwardKey, backKey, sentKey, lastUploadKey, lastErrorKey} {
			if err := s.opts.KV.SaveConfig(k, ""); err != nil {
				return err
			}
		}
		if err := s.opts.KV.SaveConfig(keepsKey, "1"); err != nil {
			return err
		}
		return s.opts.KV.SaveConfig(keyKey, hex.EncodeToString(b[:]))
	}
	if s.load(keepsKey) != "1" {
		pending := append(splitKeys(s.load(deleteKeys)), key)
		if err := s.opts.KV.SaveConfig(deleteKeys, strings.Join(pending, ",")); err != nil {
			return err
		}
	}
	for _, k := range []string{keyKey, forwardKey, backKey, keepsKey} {
		if err := s.opts.KV.SaveConfig(k, ""); err != nil {
			return err
		}
	}
	return nil
}

// ResearchID is the public id for a hex key.
func ResearchID(key string) string {
	raw, err := hex.DecodeString(key)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// Run works through deletions, new days and the backlog until ctx ends.
func (s *Sharer) Run(ctx context.Context) {
	backoff := time.Duration(0)
	for {
		more, err := s.Step(ctx)
		wait := 30 * time.Minute
		switch {
		case err != nil:
			backoff = min(max(2*backoff, 5*time.Minute), 6*time.Hour)
			wait = backoff
			s.log.Warn("research upload", "err", err, "retry_in", wait)
		case more:
			backoff = 0
			wait = 30 * time.Second
		default:
			backoff = 0
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// Step does one unit of work: one deletion or one upload. more says there
// is work left.
func (s *Sharer) Step(ctx context.Context) (more bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		_ = s.opts.KV.SaveConfig(lastErrorKey, msg)
	}()

	if pending := splitKeys(s.load(deleteKeys)); len(pending) > 0 {
		if err := s.delete(ctx, pending[0]); err != nil {
			return false, err
		}
		rest := strings.Join(pending[1:], ",")
		if err := s.opts.KV.SaveConfig(deleteKeys, rest); err != nil {
			return false, err
		}
		return true, nil
	}
	key := s.load(keyKey)
	if key == "" || !s.opts.ClockSynced() || !s.opts.Allowed() {
		return false, nil
	}
	zone, loc := s.opts.Zone(), s.opts.Location()
	if zone == "" || loc == nil {
		return false, errors.New("research: the box has no price zone or time zone yet")
	}
	newest := newestDay(s.opts.Now(), loc)

	forward, back := s.load(forwardKey), s.load(backKey)
	if forward == "" {
		start := newest.AddDate(0, 0, -1).Format(time.DateOnly)
		if err := s.opts.KV.SaveConfig(forwardKey, start); err != nil {
			return false, err
		}
		if err := s.opts.KV.SaveConfig(backKey, start); err != nil {
			return false, err
		}
		forward, back = start, start
	}
	fwd, err := time.ParseInLocation(time.DateOnly, forward, loc)
	if err != nil {
		return false, err
	}
	if fwd.Before(newest) {
		var days []time.Time
		for d := fwd.AddDate(0, 0, 1); !d.After(newest) && len(days) < maxScanDays; d = d.AddDate(0, 0, 1) {
			days = append(days, d)
		}
		used, err := s.send(ctx, key, zone, loc, days)
		if err != nil {
			return false, err
		}
		if used > 0 {
			if err := s.opts.KV.SaveConfig(forwardKey, days[used-1].Format(time.DateOnly)); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	if back == backDone {
		return false, nil
	}
	from, err := time.ParseInLocation(time.DateOnly, back, loc)
	if err != nil {
		return false, err
	}
	oldestMS, err := s.opts.Source.OldestHistoryMS(ctx)
	if err != nil {
		return false, err
	}
	floor := midnight(s.opts.Now().Add(-maxHistory), loc)
	if oldestMS > 0 {
		floor = maxTime(floor, midnight(time.UnixMilli(oldestMS), loc))
	} else {
		floor = from.AddDate(0, 0, 1) // no history at all: nothing to send
	}
	var days []time.Time
	for d := from; !d.Before(floor) && len(days) < maxScanDays; d = d.AddDate(0, 0, -1) {
		days = append(days, d)
	}
	used, err := s.send(ctx, key, zone, loc, days)
	if err != nil {
		return false, err
	}
	next := backDone
	if used < len(days) || (len(days) > 0 && days[len(days)-1].After(floor)) {
		if used > 0 {
			next = days[used-1].AddDate(0, 0, -1).Format(time.DateOnly)
		} else {
			next = back
		}
	}
	if err := s.opts.KV.SaveConfig(backKey, next); err != nil {
		return false, err
	}
	return next != backDone, nil
}

// send builds episodes for days in order and uploads as many as fit in one
// body. used is how many days it dealt with, sent or skipped for lack of
// data; the rest wait for the next step.
func (s *Sharer) send(ctx context.Context, key, zone string, loc *time.Location, days []time.Time) (used int, err error) {
	id := ResearchID(key)
	base := Inputs{ResearchID: id, CoreVersion: s.opts.CoreVersion, Zone: zone, Location: loc, Site: s.opts.Site()}
	env := Envelope{Schema: SchemaName, ResearchID: id}
	var body []byte
	for _, day := range days {
		if len(env.Episodes) == MaxEpisodes {
			break
		}
		in, err := Gather(ctx, s.opts.Source, day, base)
		if err != nil {
			return used, fmt.Errorf("research: read %s: %w", day.Format(time.DateOnly), err)
		}
		ep, reason := Build(in)
		if reason != "" {
			s.log.Debug("research day skipped", "day", day.Format(time.DateOnly), "reason", reason)
			used++
			continue
		}
		trial := env
		trial.Episodes = append(append([]Episode(nil), env.Episodes...), ep)
		next, err := encode(trial)
		if err != nil {
			return used, err
		}
		if len(next) > MaxBodyBytes {
			if len(env.Episodes) == 0 {
				// One day alone is too big: say so and move past it rather
				// than stall every later day behind it.
				s.log.Warn("research episode too large to send", "day", day.Format(time.DateOnly), "bytes", len(next))
				used++
				continue
			}
			break
		}
		env, body = trial, next
		used++
	}
	if len(env.Episodes) == 0 {
		return used, nil
	}
	if err := s.post(ctx, key, body); err != nil {
		var refused *refusedError
		if errors.As(err, &refused) {
			// The receiver will refuse these days every time. Record it and
			// move on so later days still go.
			s.log.Warn("research upload refused", "status", refused.status, "reason", refused.reason)
			return used, nil
		}
		return 0, err
	}
	sent, _ := strconv.Atoi(s.load(sentKey))
	_ = s.opts.KV.SaveConfig(sentKey, strconv.Itoa(sent+len(env.Episodes)))
	_ = s.opts.KV.SaveConfig(lastUploadKey, strconv.FormatInt(s.opts.Now().UnixMilli(), 10))
	s.log.Info("research episodes sent", "episodes", len(env.Episodes), "bytes", len(body))
	return used, nil
}

// encode gzips the envelope after checking it holds no forbidden key.
func encode(env Envelope) ([]byte, error) {
	plain, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	if err := CheckForbidden(plain); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	z, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if _, err := z.Write(plain); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type refusedError struct {
	status int
	reason string
}

func (e *refusedError) Error() string {
	return fmt.Sprintf("research: receiver refused the upload (%d): %s", e.status, e.reason)
}

func (s *Sharer) post(ctx context.Context, key string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.opts.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	return s.do(req, key)
}

func (s *Sharer) delete(ctx context.Context, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.opts.Endpoint, nil)
	if err != nil {
		return err
	}
	return s.do(req, key)
}

func (s *Sharer) do(req *http.Request, key string) error {
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := s.opts.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("research: %s %s: %w", req.Method, req.URL.Host, err)
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge || resp.StatusCode == http.StatusUnsupportedMediaType:
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(reply, &e)
		return &refusedError{status: resp.StatusCode, reason: short(e.Error, 200)}
	default:
		return fmt.Errorf("research: %s answered %d", req.URL.Host, resp.StatusCode)
	}
}

// Preview builds the newest closed day as it would go out, for Settings.
func (s *Sharer) Preview(ctx context.Context) (*Episode, string, error) {
	zone, loc := s.opts.Zone(), s.opts.Location()
	if zone == "" || loc == nil {
		return nil, "the box has no price zone or time zone yet", nil
	}
	id := ResearchID(s.load(keyKey))
	if id == "" {
		id = strings.Repeat("0", 32)
	}
	day := newestDay(s.opts.Now(), loc)
	in, err := Gather(ctx, s.opts.Source, day, Inputs{ResearchID: id, CoreVersion: s.opts.CoreVersion, Zone: zone, Location: loc, Site: s.opts.Site()})
	if err != nil {
		return nil, "", err
	}
	ep, reason := Build(in)
	if reason != "" {
		return nil, reason, nil
	}
	return &ep, "", nil
}

func (s *Sharer) load(key string) string {
	v, _ := s.opts.KV.LoadConfig(key)
	return strings.TrimSpace(v)
}

func splitKeys(v string) []string {
	var out []string
	for _, k := range strings.Split(v, ",") {
		if k = strings.TrimSpace(k); len(k) == 64 {
			out = append(out, k)
		}
	}
	return out
}

// newestDay is the latest closed day, once an hour has passed for late
// readings.
func newestDay(now time.Time, loc *time.Location) time.Time {
	return midnight(now.Add(-settle), loc).AddDate(0, 0, -1)
}

func midnight(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
