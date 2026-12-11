package nearby

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBox is a box a test owns: new until told otherwise, with a link that
// counts how often it was made.
type fakeBox struct {
	name string
	// link is what PairingLink hands out, or fakeLink when empty.
	link   string
	owned  atomic.Bool
	made   atomic.Int32
	err    error
	during func()
}

func (b *fakeBox) Name() string { return b.name }
func (b *fakeBox) New() bool    { return !b.owned.Load() }
func (b *fakeBox) PairingLink(context.Context) (string, error) {
	b.made.Add(1)
	if b.during != nil {
		b.during()
	}
	if b.link != "" {
		return b.link, b.err
	}
	return fakeLink, b.err
}

const fakeLink = "https://app.ftw.energy/p#v3.fake"

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func ask(t *testing.T) (*ecdh.PrivateKey, []byte) {
	t.Helper()
	phone, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return phone, append([]byte{Version}, phone.PublicKey().Bytes()...)
}

func TestANewBoxHandsItsLinkToThePhoneBesideIt(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	desk := NewDesk(box, time.Now().Add(time.Hour), quiet())
	var info Info
	if err := json.Unmarshal(desk.Info(), &info); err != nil || info != (Info{V: 1, Name: "FTW-A1B2C3", State: StateNew}) {
		t.Fatalf("%+v, %v", info, err)
	}
	phone, request := ask(t)
	link, why, err := open(phone, desk.Ask(context.Background(), request))
	if err != nil || why != "" || link != "https://app.ftw.energy/p#v3.fake" {
		t.Fatalf("link %q, refusal %q, %v", link, why, err)
	}
	if box.made.Load() != 1 {
		t.Fatalf("made %d links", box.made.Load())
	}
}

func TestABoxWithAnOwnerRefusesAndMakesNoLink(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	box.owned.Store(true)
	desk := NewDesk(box, time.Now().Add(time.Hour), quiet())
	if !strings.Contains(string(desk.Info()), `"state":"owned"`) {
		t.Fatalf("%s", desk.Info())
	}
	phone, request := ask(t)
	if _, why, _ := open(phone, desk.Ask(context.Background(), request)); why != ReasonOwned {
		t.Fatalf("refusal %q", why)
	}
	if box.made.Load() != 0 {
		t.Fatal("an owned box made a link")
	}
}

func TestAfterSetupTimeTheBoxRefuses(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	now := time.Now()
	desk := NewDesk(box, now.Add(time.Minute), quiet())
	desk.now = func() time.Time { return now.Add(time.Minute) }
	phone, request := ask(t)
	if _, why, _ := open(phone, desk.Ask(context.Background(), request)); why != ReasonOwned {
		t.Fatalf("refusal %q", why)
	}
	if box.made.Load() != 0 || !strings.Contains(string(desk.Info()), `"state":"owned"`) {
		t.Fatalf("made %d, info %s", box.made.Load(), desk.Info())
	}
}

func TestAnOwnerWhoArrivesWhileTheLinkIsMadeEndsTheAsk(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	box.during = func() { box.owned.Store(true) }
	desk := NewDesk(box, time.Now().Add(time.Hour), quiet())
	phone, request := ask(t)
	if _, why, _ := open(phone, desk.Ask(context.Background(), request)); why != ReasonOwned {
		t.Fatalf("refusal %q", why)
	}
}

func TestAnAskNobodyCouldOpenMakesNoLink(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	desk := NewDesk(box, time.Now().Add(time.Hour), quiet())
	for _, request := range [][]byte{nil, {Version}, append([]byte{Version}, make([]byte, keyBytes)...), bytes.Repeat([]byte{9}, 33)} {
		reply := desk.Ask(context.Background(), request)
		if len(reply) == 0 || reply[0] != refused || string(reply[1:]) != ReasonFailed {
			t.Fatalf("%x: reply %x", request, reply)
		}
	}
	if box.made.Load() != 0 {
		t.Fatal("a link was made for an ask nobody could open")
	}
}

func TestABoxThatCannotMakeALinkSaysFailed(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3", err: errors.New("FTW Cloud did not answer")}
	desk := NewDesk(box, time.Now().Add(time.Hour), quiet())
	phone, request := ask(t)
	if _, why, _ := open(phone, desk.Ask(context.Background(), request)); why != ReasonFailed {
		t.Fatalf("refusal %q", why)
	}
}

func TestOneAskAtATime(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	inside, release := make(chan struct{}), make(chan struct{})
	box.during = func() {
		close(inside)
		<-release
	}
	desk := NewDesk(box, time.Now().Add(time.Hour), quiet())
	phone, request := ask(t)
	var first []byte
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		first = desk.Ask(context.Background(), request)
	}()
	<-inside
	other, second := ask(t)
	if _, why, _ := open(other, desk.Ask(context.Background(), second)); why != ReasonBusy {
		t.Fatalf("the second ask: refusal %q", why)
	}
	close(release)
	done.Wait()
	if link, _, err := open(phone, first); err != nil || link == "" {
		t.Fatalf("the first ask: %q, %v", link, err)
	}
	if box.made.Load() != 1 {
		t.Fatalf("made %d links", box.made.Load())
	}
}

func TestANameThePhoneAccepts(t *testing.T) {
	if got := Name(&fakeBox{}); got != "FTW" {
		t.Fatalf("%q", got)
	}
	if got := Name(&fakeBox{name: strings.Repeat("x", 40)}); len(got) != MaxName {
		t.Fatalf("%d characters", len(got))
	}
}

// fakeRadio serves until told to stop or to fail.
type fakeRadio struct {
	mu      sync.Mutex
	serves  int
	fail    error
	serving chan struct{}
	stopped chan struct{}
}

func newFakeRadio() *fakeRadio {
	return &fakeRadio{serving: make(chan struct{}, 16), stopped: make(chan struct{}, 16)}
}

func (r *fakeRadio) Serve(ctx context.Context, _ *Desk) error {
	r.mu.Lock()
	r.serves++
	fail := r.fail
	r.mu.Unlock()
	if fail != nil {
		return fail
	}
	r.serving <- struct{}{}
	<-ctx.Done()
	r.stopped <- struct{}{}
	return nil
}

func (r *fakeRadio) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.serves
}

func within(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("waited five seconds: %s", what)
	}
}

func TestRunIsOnTheAirOnlyWhileTheBoxIsNew(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	radio := newFakeRadio()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		Run(ctx, box, radio, time.Now().Add(time.Hour), quiet())
		close(done)
	}()
	within(t, "the radio to serve a new box", radio.serving)
	// An owner arrives: the service leaves the air within one look.
	box.owned.Store(true)
	within(t, "the radio to stop for an owned box", radio.stopped)
	// A reset makes the box new again inside its setup time.
	box.owned.Store(false)
	within(t, "the radio to serve again after a reset", radio.serving)
	cancel()
	within(t, "the radio to stop with the process", radio.stopped)
	within(t, "Run to return", done)
}

func TestRunEndsWithSetupTimeAndStaysOff(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	radio := newFakeRadio()
	done := make(chan struct{})
	go func() {
		Run(context.Background(), box, radio, time.Now().Add(150*time.Millisecond), quiet())
		close(done)
	}()
	within(t, "the radio to serve", radio.serving)
	within(t, "the radio to stop when setup time passed", radio.stopped)
	within(t, "Run to return", done)
	if radio.count() != 1 {
		t.Fatalf("served %d times", radio.count())
	}
}

func TestRunNeverStartsAfterSetupTime(t *testing.T) {
	radio := newFakeRadio()
	Run(context.Background(), &fakeBox{name: "FTW-A1B2C3"}, radio, time.Now().Add(-time.Second), quiet())
	if radio.count() != 0 {
		t.Fatalf("served %d times", radio.count())
	}
}

func TestARadioThatFailsIsTriedAgainNotSpun(t *testing.T) {
	box := &fakeBox{name: "FTW-A1B2C3"}
	radio := newFakeRadio()
	radio.fail = errors.New("no Bluetooth here")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	Run(ctx, box, radio, time.Now().Add(time.Hour), quiet())
	// The first try, and no second inside the first wait.
	if radio.count() != 1 {
		t.Fatalf("tried %d times in 300 ms", radio.count())
	}
}
