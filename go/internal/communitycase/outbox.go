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

const caseLimit = 24
const outboxLimit = caseLimit * (protocol.CommunityCaseMaxBytes + 1024)

type View struct {
	ID       string                         `json:"id"`
	Title    string                         `json:"title"`
	Category string                         `json:"category"`
	State    string                         `json:"state"`
	Receipt  *protocol.CommunityCaseReceipt `json:"receipt,omitempty"`
}

type entry struct {
	Token       string                         `json:"token"`
	Report      protocol.CommunityCaseReport   `json:"report"`
	ApprovedAt  time.Time                      `json:"approved_at"`
	Receipt     *protocol.CommunityCaseReceipt `json:"receipt,omitempty"`
	Attempts    int                            `json:"attempts,omitempty"`
	NextTry     time.Time                      `json:"next_try,omitempty"`
	Rejected    bool                           `json:"rejected,omitempty"`
	MayHaveSent bool                           `json:"may_have_sent,omitempty"`
	Withdrawing bool                           `json:"withdrawing,omitempty"`
	Assistant   string                         `json:"assistant,omitempty"`
	AutoKey     string                         `json:"auto_key,omitempty"`
}

type diskState struct {
	Entries     []entry   `json:"entries"`
	AutoSince   time.Time `json:"auto_since,omitempty"`
	AutoSummary bool      `json:"auto_summary,omitempty"`
	LastAutoKey string    `json:"last_auto_key,omitempty"`
}

type Box struct {
	mu       sync.Mutex
	path     string
	state    diskState
	Service  *Service
	wake     chan struct{}
	sending  string
	unsynced bool
}

func Open(directory string, service *Service) (*Box, error) {
	if directory == "" || service == nil {
		return nil, errors.New("community cases need a local data directory and service")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	if err := syncDirectory(filepath.Dir(directory)); err != nil {
		return nil, err
	}
	box := &Box{path: filepath.Join(directory, "cases.json"), Service: service, wake: make(chan struct{}, 1)}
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

func (b *Box) List(assistant string) []View {
	b.mu.Lock()
	defer b.mu.Unlock()
	views := make([]View, 0, len(b.state.Entries))
	for i := len(b.state.Entries) - 1; i >= 0; i-- {
		item := b.state.Entries[i]
		if assistant != "" && item.Assistant != assistant {
			continue
		}
		view := item.view()
		if item.AutoKey != "" && item.Receipt == nil && !item.Rejected && !item.Withdrawing &&
			(b.state.AutoSince.IsZero() || item.ApprovedAt.Before(b.state.AutoSince)) {
			view.State = "paused"
		}
		views = append(views, view)
	}
	return views
}

func (e entry) view() View {
	state := "queued"
	if e.Rejected {
		state = "rejected"
	}
	if e.Receipt != nil {
		state = "received"
	}
	if e.Withdrawing {
		state = "withdrawing"
	}
	return View{ID: caseID(e.Token), Title: e.Report.Title, Category: e.Report.Category, State: state, Receipt: e.Receipt}
}

func (e entry) mayBeRemote() bool {
	// Attempts predates the durable pre-request mark. Preserve those cases
	// when opening an outbox written by the old worker.
	return e.MayHaveSent || e.Attempts > 0 || e.Receipt != nil
}

func (b *Box) Auto() (enabled, publicSummary bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.state.AutoSince.IsZero(), b.state.AutoSummary
}

func (b *Box) SetAuto(enabled, publicSummary bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := b.state
	if enabled {
		if next.AutoSince.IsZero() {
			next.AutoSince = time.Now().UTC()
		}
		next.AutoSummary = publicSummary
	} else {
		next.AutoSince, next.AutoSummary = time.Time{}, false
	}
	return b.save(next)
}

func (b *Box) Approve(report protocol.CommunityCaseReport, assistant string) (View, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.queue(report, "", assistant)
}

// Observe sends only a typed event that occurred after the separate
// community crash opt-in. The caller supplies the normalized boot key.
func (b *Box) Observe(report protocol.CommunityCaseReport, at time.Time, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state.AutoSince.IsZero() || !at.After(b.state.AutoSince) || key == "" || key == b.state.LastAutoKey {
		return nil
	}
	for _, pending := range b.state.Entries {
		if pending.AutoKey == key {
			next := b.state
			next.LastAutoKey = key
			return b.save(next)
		}
	}
	report.PublicSummary = b.state.AutoSummary
	_, err := b.queue(report, key, "")
	return err
}

func (b *Box) queue(report protocol.CommunityCaseReport, automaticKey, assistant string) (View, error) {
	if err := report.Validate(); err != nil {
		return View{}, err
	}
	wanted := Hash(report)
	for _, prior := range b.state.Entries {
		if !prior.Rejected && !prior.Withdrawing && prior.Assistant == assistant && Hash(prior.Report) == wanted {
			if automaticKey != "" {
				next := b.state
				next.LastAutoKey = automaticKey
				if err := b.save(next); err != nil {
					return View{}, err
				}
			}
			if err := b.syncState(); err != nil {
				return View{}, err
			}
			b.signalWake()
			return prior.view(), nil
		}
	}
	next := b.state
	next.Entries = append([]entry(nil), b.state.Entries...)
	if len(next.Entries) == caseLimit {
		index := -1
		for i, pending := range next.Entries {
			pausedAuto := pending.AutoKey != "" &&
				(b.state.AutoSince.IsZero() || pending.ApprovedAt.Before(b.state.AutoSince))
			if !pending.Withdrawing && (pending.Receipt != nil ||
				!pending.mayBeRemote() && (pending.Rejected || pausedAuto)) {
				index = i
				break
			}
		}
		if index < 0 {
			return View{}, errors.New("the local case queue is full")
		}
		next.Entries = append(next.Entries[:index], next.Entries[index+1:]...)
	}
	var token [sha256.Size]byte
	_, _ = rand.Read(token[:])
	item := entry{Token: hex.EncodeToString(token[:]), Report: report, ApprovedAt: time.Now().UTC(), AutoKey: automaticKey, Assistant: assistant}
	next.Entries = append(next.Entries, item)
	if automaticKey != "" {
		next.LastAutoKey = automaticKey
	}
	if err := b.save(next); err != nil {
		return View{}, err
	}
	b.signalWake()
	return item.view(), nil
}

func (b *Box) signalWake() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *Box) PrivateLink(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.state.Entries {
		if item.Receipt != nil && item.Receipt.ID == id && !item.Withdrawing {
			return b.Service.URL + "/community#" + id + ":" + item.Token
		}
	}
	return ""
}

func (b *Box) Refresh(ctx context.Context, id string) (View, error) {
	b.mu.Lock()
	var token string
	for _, item := range b.state.Entries {
		if caseID(item.Token) == id && !item.Withdrawing {
			token = item.Token
			break
		}
	}
	b.mu.Unlock()
	if token == "" {
		return View{}, errors.New("case is not available on this box")
	}
	receipt, err := b.Service.Status(ctx, token)
	if err != nil {
		return View{}, err
	}
	return b.updateAttempt(token, &receipt, nil)
}

// Withdraw cancels a never-sent case locally. Once a submission may have
// reached the service, it durably queues a withdrawal using the same token.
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
		next := b.state
		next.Entries = append([]entry(nil), b.state.Entries...)
		next.Entries[i].Withdrawing = true
		next.Entries[i].MayHaveSent = true
		next.Entries[i].Attempts = 0
		next.Entries[i].NextTry = time.Time{}
		if err := b.save(next); err != nil {
			return err
		}
		b.signalWake()
		return nil
	}
	return errors.New("case is unavailable on this box")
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

func (b *Box) Run(ctx context.Context, observe func()) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		if observe != nil {
			observe()
		}
		for b.sendNext(ctx) {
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
	receipt, err := b.Service.Submit(ctx, next.Token, next.Report)
	var accepted *protocol.CommunityCaseReceipt
	if err == nil {
		accepted = &receipt
	}
	_, saveErr := b.updateAttempt(next.Token, accepted, err)
	return saveErr == nil
}

func (b *Box) reserve(ctx context.Context) (entry, error) {
	if ctx.Err() != nil || b.sending != "" {
		return entry{}, nil
	}
	if err := b.syncState(); err != nil {
		return entry{}, err
	}
	now := time.Now()

	// Finishing an already requested withdrawal takes precedence over
	// sending new reports and remains allowed after automatic sharing stops.
	for _, e := range b.state.Entries {
		if e.Withdrawing && !now.Before(e.NextTry) {
			b.sending = e.Token
			return e, nil
		}
	}
	for i, e := range b.state.Entries {
		if e.Withdrawing || e.Receipt != nil || e.Rejected || now.Before(e.NextTry) {
			continue
		}
		if e.AutoKey != "" && (b.state.AutoSince.IsZero() || e.ApprovedAt.Before(b.state.AutoSince)) {
			continue
		}
		if !e.MayHaveSent {
			// A power cut after transmission may hide an accepted reply.
			// Register that possibility on disk before any network I/O.
			e.MayHaveSent = true
			next := b.state
			next.Entries = append([]entry(nil), b.state.Entries...)
			next.Entries[i] = e
			if err := b.save(next); err != nil {
				return entry{}, err
			}
		}
		b.sending = e.Token
		return e, nil
	}
	return entry{}, nil
}

func (b *Box) sendWithdrawal(ctx context.Context, token string) error {
	err := b.Service.Withdraw(ctx, token)
	b.mu.Lock()
	defer b.mu.Unlock()
	var response *serviceError
	if err == nil || errors.As(err, &response) && response.status == http.StatusGone {
		return b.remove(token)
	}
	next := b.state
	next.Entries = append([]entry(nil), b.state.Entries...)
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

func (b *Box) updateAttempt(token string, receipt *protocol.CommunityCaseReceipt, failure error) (View, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := b.state
	next.Entries = append([]entry(nil), b.state.Entries...)
	for i := range next.Entries {
		item := &next.Entries[i]
		if item.Token != token {
			continue
		}
		if receipt != nil {
			item.Receipt = receipt
		} else if !item.Withdrawing {
			var rejection *serviceError
			if errors.As(failure, &rejection) {
				switch rejection.status {
				case http.StatusBadRequest, http.StatusConflict, http.StatusGone, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
					item.Rejected = true
				}
			}
			retryLater(item)
		}
		return item.view(), b.save(next)
	}
	return View{}, errors.New("case is not available on this box")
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
