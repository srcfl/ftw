// Package communitycase keeps the box's outbox of fixes and reports. A case
// leaves only after the user confirmed it, carries the box's FTW Cloud
// signature, and can be withdrawn from the box.
package communitycase

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/protocol"
)

const caseLimit = 16
const outboxLimit = caseLimit * (protocol.CommunityCaseMaxBytes + 2048)
const outboxFile = "outbox.json"

// legacyFile held typed reports and the automatic sharing choice of an
// earlier release. FTW Cloud dropped those reports, so the box drops them.
const legacyFile = "cases.json"

// Why FTW did not take a case. Each stops retries until someone sends again.
const (
	RefusedClosed      = "closed"       // FTW is not accepting cases now
	RefusedNotEnrolled = "not_enrolled" // FTW Cloud does not know this box
	RefusedNotLinked   = "not_linked"   // the box has no FTW Cloud key
)

type View struct {
	ID       string                         `json:"id"`
	Title    string                         `json:"title"`
	Kind     string                         `json:"kind"`
	DriverID string                         `json:"driver_id,omitempty"`
	State    string                         `json:"state"`
	Refused  string                         `json:"refused,omitempty"`
	Receipt  *protocol.CommunityCaseReceipt `json:"receipt,omitempty"`
}

type entry struct {
	Token      string                         `json:"token"`
	Report     protocol.CommunityCaseReport   `json:"report"`
	ApprovedAt time.Time                      `json:"approved_at"`
	Receipt    *protocol.CommunityCaseReceipt `json:"receipt,omitempty"`
	Attempts   int                            `json:"attempts,omitempty"`
	NextTry    time.Time                      `json:"next_try,omitempty"`
	Rejected   bool                           `json:"rejected,omitempty"`
	Refused    string                         `json:"refused,omitempty"`
	// MayHaveSent stays true once any attempt ended without an answer
	// that proves FTW kept nothing. Sending marks an attempt in flight; one
	// still marked after a restart counts as unanswered.
	MayHaveSent bool   `json:"may_have_sent,omitempty"`
	Sending     bool   `json:"sending,omitempty"`
	Withdrawing bool   `json:"withdrawing,omitempty"`
	Assistant   string `json:"assistant,omitempty"`
}

type diskState struct {
	Entries []entry `json:"entries"`
}

type Box struct {
	mu       sync.Mutex
	path     string
	state    diskState
	Service  *Service
	sign     Signer
	wake     chan struct{}
	sending  string
	unsynced bool
}

// Open reads the outbox in directory. sign may be nil on a build without
// FTW Cloud; cases then wait as not linked.
func Open(directory string, service *Service, sign Signer) (*Box, error) {
	if directory == "" || service == nil {
		return nil, errors.New("community cases need a local data directory and service")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	if err := syncDirectory(filepath.Dir(directory)); err != nil {
		return nil, err
	}
	if err := os.Remove(filepath.Join(directory, legacyFile)); err == nil {
		if err := syncDirectory(directory); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	box := &Box{path: filepath.Join(directory, outboxFile), Service: service, sign: sign, wake: make(chan struct{}, 1)}
	f, err := os.Open(box.path)
	if errors.Is(err, os.ErrNotExist) {
		return box, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, outboxLimit+1))
	if err != nil || len(data) > outboxLimit || json.Unmarshal(data, &box.state) != nil || len(box.state.Entries) > caseLimit {
		return nil, errors.New("could not read local community cases")
	}
	for _, e := range box.state.Entries {
		token, err := hex.DecodeString(e.Token)
		if err != nil || len(token) != sha256.Size || e.Report.Validate() != nil || e.Attempts < 0 ||
			e.Receipt != nil && e.Receipt.ID != caseID(e.Token) {
			return nil, errors.New("invalid local community case")
		}
	}
	return box, nil
}

func Hash(report protocol.CommunityCaseReport) string {
	body, _ := json.Marshal(report)
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// List returns the cases newest first; with an assistant, only its own.
func (b *Box) List(assistant string) []View {
	b.mu.Lock()
	defer b.mu.Unlock()
	views := make([]View, 0, len(b.state.Entries))
	for i := len(b.state.Entries) - 1; i >= 0; i-- {
		item := b.state.Entries[i]
		if assistant != "" && item.Assistant != assistant {
			continue
		}
		views = append(views, item.view())
	}
	return views
}

func (e entry) view() View {
	state := "queued"
	switch {
	case e.Withdrawing:
		state = "withdrawing"
	case e.Receipt != nil && e.Receipt.IssueURL != "":
		state = "published"
	case e.Receipt != nil:
		state = "received"
	case e.Rejected:
		state = "rejected"
	case e.Refused != "":
		state = "not_accepted"
	}
	return View{ID: caseID(e.Token), Title: e.Report.Title, Kind: e.Report.Fix.Kind, DriverID: e.Report.Fix.DriverID,
		State: state, Refused: e.Refused, Receipt: e.Receipt}
}

func (e entry) mayBeRemote() bool { return e.MayHaveSent || e.Sending || e.Receipt != nil }

// Approve queues a confirmed case. Sending the same case again returns the
// queued one and retries it if FTW had not accepted it.
func (b *Box) Approve(report protocol.CommunityCaseReport, assistant string) (View, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := report.Validate(); err != nil {
		return View{}, err
	}
	wanted := Hash(report)
	for i, prior := range b.state.Entries {
		if prior.Rejected || prior.Withdrawing || prior.Assistant != assistant || Hash(prior.Report) != wanted {
			continue
		}
		if prior.Refused != "" {
			next := b.clone()
			next.Entries[i].Refused, next.Entries[i].Attempts, next.Entries[i].NextTry = "", 0, time.Time{}
			if err := b.save(next); err != nil {
				return View{}, err
			}
			prior = next.Entries[i]
		} else if err := b.syncState(); err != nil {
			return View{}, err
		}
		b.signalWake()
		return prior.view(), nil
	}
	next := b.clone()
	if len(next.Entries) >= caseLimit {
		index := -1
		for i, old := range next.Entries {
			if !old.Withdrawing && (old.Receipt != nil || !old.mayBeRemote() && (old.Rejected || old.Refused != "")) {
				index = i
				break
			}
		}
		if index < 0 {
			return View{}, ErrQueueFull
		}
		next.Entries = append(next.Entries[:index], next.Entries[index+1:]...)
	}
	var token [sha256.Size]byte
	_, _ = rand.Read(token[:])
	item := entry{Token: hex.EncodeToString(token[:]), Report: report, ApprovedAt: time.Now().UTC(), Assistant: assistant}
	next.Entries = append(next.Entries, item)
	if err := b.save(next); err != nil {
		return View{}, err
	}
	b.signalWake()
	return item.view(), nil
}

// ErrQueueFull means every queued case still waits for FTW.
var ErrQueueFull = errors.New("the local case queue is full")

// ErrUnknown means the box holds no such case.
var ErrUnknown = errors.New("case is not available on this box")

func (b *Box) clone() diskState {
	next := b.state
	next.Entries = append([]entry(nil), b.state.Entries...)
	return next
}

func (b *Box) signalWake() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// Refresh asks FTW for a received case's status and issue link.
func (b *Box) Refresh(ctx context.Context, id string) (View, error) {
	b.mu.Lock()
	var token string
	for _, item := range b.state.Entries {
		if caseID(item.Token) == id && item.Receipt != nil && !item.Withdrawing {
			token = item.Token
			break
		}
	}
	b.mu.Unlock()
	if token == "" {
		return View{}, ErrUnknown
	}
	receipt, err := b.Service.Status(ctx, token)
	if err != nil {
		return View{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	next := b.clone()
	for i := range next.Entries {
		if next.Entries[i].Token == token {
			next.Entries[i].Receipt = &receipt
			return next.Entries[i].view(), b.save(next)
		}
	}
	return View{}, ErrUnknown
}

// Retry sends again a case FTW did not take, after the owner fixed the cause.
func (b *Box) Retry(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, item := range b.state.Entries {
		if caseID(item.Token) != id || item.Refused == "" || item.Withdrawing {
			continue
		}
		next := b.clone()
		next.Entries[i].Refused, next.Entries[i].Attempts, next.Entries[i].NextTry = "", 0, time.Time{}
		if err := b.save(next); err != nil {
			return err
		}
		b.signalWake()
		return nil
	}
	return ErrUnknown
}

// Withdraw cancels a case FTW never received on the box alone. Once it may
// have reached FTW, the box keeps asking FTW to delete it with its token.
func (b *Box) Withdraw(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, item := range b.state.Entries {
		if caseID(item.Token) != id {
			continue
		}
		if !item.mayBeRemote() {
			return b.remove(item.Token)
		}
		if item.Withdrawing {
			return b.syncState()
		}
		next := b.clone()
		next.Entries[i].Withdrawing = true
		next.Entries[i].Attempts = 0
		next.Entries[i].NextTry = time.Time{}
		if err := b.save(next); err != nil {
			return err
		}
		b.signalWake()
		return nil
	}
	return ErrUnknown
}

func (b *Box) remove(token string) error {
	next := b.state
	next.Entries = make([]entry, 0, len(b.state.Entries))
	for _, item := range b.state.Entries {
		if item.Token != token {
			next.Entries = append(next.Entries, item)
		}
	}
	return b.save(next)
}

func (b *Box) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		for ctx.Err() == nil && b.sendNext(ctx) {
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-b.wake:
		}
	}
}

func (b *Box) sendNext(ctx context.Context) bool {
	b.mu.Lock()
	next, err := b.reserve(ctx)
	b.mu.Unlock()
	if err != nil || next.Token == "" {
		return false
	}
	defer func() {
		b.mu.Lock()
		b.sending = ""
		b.mu.Unlock()
	}()
	if next.Withdrawing {
		return b.sendWithdrawal(ctx, next.Token) == nil
	}
	receipt, err := b.Service.Submit(ctx, next.Token, next.Report, b.sign)
	return b.recordAttempt(next.Token, receipt, err) == nil
}

func (b *Box) reserve(ctx context.Context) (entry, error) {
	if ctx.Err() != nil || b.sending != "" {
		return entry{}, nil
	}
	if err := b.syncState(); err != nil {
		return entry{}, err
	}
	now := time.Now()
	// A requested withdrawal goes before any new case.
	for _, e := range b.state.Entries {
		if e.Withdrawing && !now.Before(e.NextTry) {
			b.sending = e.Token
			return e, nil
		}
	}
	for i, e := range b.state.Entries {
		if e.Withdrawing || e.Receipt != nil || e.Rejected || e.Refused != "" || now.Before(e.NextTry) {
			continue
		}
		// A power cut after transmission may hide an accepted reply. Mark
		// the attempt on disk before any network I/O; a mark left by an
		// earlier attempt means that attempt never got its answer.
		next := b.clone()
		next.Entries[i].MayHaveSent = e.MayHaveSent || e.Sending
		next.Entries[i].Sending = true
		if err := b.save(next); err != nil {
			return entry{}, err
		}
		e = next.Entries[i]
		b.sending = e.Token
		return e, nil
	}
	return entry{}, nil
}

func (b *Box) sendWithdrawal(ctx context.Context, token string) error {
	err := b.Service.Withdraw(ctx, token)
	b.mu.Lock()
	defer b.mu.Unlock()
	switch statusOf(err) {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusGone, http.StatusNotImplemented:
		// FTW holds no such case, or takes no cases at all.
		err = nil
	}
	if err == nil {
		return b.remove(token)
	}
	next := b.clone()
	for i := range next.Entries {
		if next.Entries[i].Token == token {
			retryLater(&next.Entries[i])
			return b.save(next)
		}
	}
	return nil
}

func retryLater(item *entry) {
	item.Attempts = min(item.Attempts, 7) + 1
	item.NextTry = time.Now().Add(time.Duration(1<<item.Attempts) * time.Minute)
}

// recordAttempt stores what one submission learned. A refusal proves only
// that this attempt left nothing at FTW. An earlier attempt without an
// answer may still have been stored, so its mark stays and a withdrawal
// still asks FTW.
func (b *Box) recordAttempt(token string, receipt protocol.CommunityCaseReceipt, failure error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := b.clone()
	for i := range next.Entries {
		item := &next.Entries[i]
		if item.Token != token {
			continue
		}
		if item.Withdrawing {
			return nil
		}
		item.Sending = false
		switch status := statusOf(failure); {
		case failure == nil:
			item.Receipt, item.Attempts, item.NextTry = &receipt, 0, time.Time{}
		case errors.Is(failure, ErrNotLinked):
			item.Refused = RefusedNotLinked
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented:
			item.Refused = RefusedClosed
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			item.Refused = RefusedNotEnrolled
		case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge ||
			status == http.StatusUnsupportedMediaType || status == http.StatusUnprocessableEntity:
			item.Rejected = true
		case status == http.StatusTooManyRequests:
			// FTW kept nothing and asks the box to wait: a daily limit, or a
			// box FTW Cloud has known for less than an hour.
			retryLater(item)
		case status == http.StatusConflict || status == http.StatusGone:
			// FTW holds something under this token.
			item.Rejected, item.MayHaveSent = true, true
		default:
			item.MayHaveSent = true
			retryLater(item)
		}
		return b.save(next)
	}
	return ErrUnknown
}

func (b *Box) save(next diskState) error {
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(next); err != nil || data.Len() > outboxLimit {
		return errors.New("local community case data exceeds its limit")
	}
	f, err := os.CreateTemp(filepath.Dir(b.path), ".cases-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data.Bytes()); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), b.path); err != nil {
		return err
	}
	b.state = next
	b.unsynced = true
	return b.syncState()
}

func (b *Box) syncState() error {
	if !b.unsynced {
		return nil
	}
	if err := syncDirectory(filepath.Dir(b.path)); err != nil {
		return err
	}
	b.unsynced = false
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
