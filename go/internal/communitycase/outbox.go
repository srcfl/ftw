package communitycase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/protocol"
)

const caseLimit = 24
const outboxLimit = 192 << 10

type View struct {
	ID       string                         `json:"id"`
	Title    string                         `json:"title"`
	Category string                         `json:"category"`
	State    string                         `json:"state"`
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
	Assistant  string                         `json:"assistant,omitempty"`
	AutoKey    string                         `json:"auto_key,omitempty"`
}

type diskState struct {
	Entries     []entry   `json:"entries"`
	AutoSince   time.Time `json:"auto_since,omitempty"`
	AutoSummary bool      `json:"auto_summary,omitempty"`
}

type Box struct {
	mu      sync.Mutex
	path    string
	state   diskState
	Service *Service
	wake    chan struct{}
	sending string
}

func Open(directory string, service *Service) (*Box, error) {
	if directory == "" || service == nil {
		return nil, errors.New("community cases need a local data directory and service")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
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
		if err != nil || len(token) != sha256.Size || e.Report.Validate() != nil ||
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
		if item.AutoKey != "" && item.Receipt == nil && !item.Rejected &&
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
	return View{ID: caseID(e.Token), Title: e.Report.Title, Category: e.Report.Category, State: state, Receipt: e.Receipt}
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
	if b.state.AutoSince.IsZero() || !at.After(b.state.AutoSince) || key == "" {
		return nil
	}
	for _, pending := range b.state.Entries {
		if pending.AutoKey == key {
			return nil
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
		if !prior.Rejected && prior.Assistant == assistant && Hash(prior.Report) == wanted {
			return prior.view(), nil
		}
	}
	next := b.state
	next.Entries = append([]entry(nil), b.state.Entries...)
	if len(next.Entries) == caseLimit {
		index := -1
		for i, pending := range next.Entries {
			if pending.Receipt != nil || pending.Rejected || (pending.AutoKey != "" && pending.Attempts == 0 &&
				(b.state.AutoSince.IsZero() || pending.ApprovedAt.Before(b.state.AutoSince))) {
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
	if err := b.save(next); err != nil {
		return View{}, err
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
	return item.view(), nil
}

func (b *Box) PrivateLink(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.state.Entries {
		if item.Receipt != nil && item.Receipt.ID == id {
			return b.Service.URL + "/community#" + id + ":" + item.Token
		}
	}
	return ""
}

func (b *Box) Refresh(ctx context.Context, id string) (View, error) {
	b.mu.Lock()
	var token string
	for _, item := range b.state.Entries {
		if caseID(item.Token) == id {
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

// Withdraw removes a private case only after the service has confirmed
// deletion, or cancels an item that has never been sent.
func (b *Box) Withdraw(ctx context.Context, id string) error {
	b.mu.Lock()
	var token string
	var localOnly bool
	for _, item := range b.state.Entries {
		if caseID(item.Token) != id {
			continue
		}
		if b.sending == item.Token {
			b.mu.Unlock()
			return errors.New("wait for the current case request to finish")
		}
		token = item.Token
		localOnly = item.Receipt == nil && item.Attempts == 0
		break
	}
	if token == "" {
		b.mu.Unlock()
		return errors.New("case is unavailable on this box")
	}
	if !localOnly {
		b.mu.Unlock()
		if err := b.Service.Withdraw(ctx, token); err != nil {
			return err
		}
		b.mu.Lock()
	}
	defer b.mu.Unlock()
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
	if ctx.Err() != nil {
		return false
	}
	b.mu.Lock()
	if b.sending != "" {
		b.mu.Unlock()
		return false
	}
	var next entry
	now := time.Now()
	for _, e := range b.state.Entries {
		if e.AutoKey != "" && (b.state.AutoSince.IsZero() || e.ApprovedAt.Before(b.state.AutoSince)) {
			continue
		}
		if e.Receipt == nil && !e.Rejected && !now.Before(e.NextTry) {
			next = e
			break
		}
	}
	b.sending = next.Token
	b.mu.Unlock()
	if next.Token == "" {
		return false
	}
	defer func() {
		b.mu.Lock()
		b.sending = ""
		b.mu.Unlock()
	}()
	receipt, err := b.Service.Submit(ctx, next.Token, next.Report)
	var accepted *protocol.CommunityCaseReceipt
	if err == nil {
		accepted = &receipt
	}
	_, saveErr := b.updateAttempt(next.Token, accepted, err)
	return saveErr == nil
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
		} else {
			var rejection *serviceError
			if errors.As(failure, &rejection) &&
				(rejection.status == 400 || rejection.status == 409 || rejection.status == 413 || rejection.status == 422) {
				item.Rejected = true
			}
			item.Attempts++
			item.NextTry = time.Now().Add(time.Duration(1<<min(item.Attempts, 8)) * time.Minute)
		}
		return item.view(), b.save(next)
	}
	return View{}, errors.New("case is not available on this box")
}

func (b *Box) save(next diskState) error {
	data, err := json.Marshal(next)
	if err != nil || len(data) > outboxLimit {
		return errors.New("local community case data exceeds its limit")
	}
	f, err := os.CreateTemp(filepath.Dir(b.path), ".cases-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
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
	return nil
}
