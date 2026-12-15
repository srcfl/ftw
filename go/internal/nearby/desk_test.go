package nearby

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBox is a box a test owns: new until told otherwise, with a link that
// counts how often it was made, and a key its owners' phones share a secret
// with.
type fakeBox struct {
	name string
	// link is what PairingLink hands out, or fakeLink when empty.
	link   string
	owned  atomic.Bool
	made   atomic.Int32
	err    error
	during func()

	key      *ecdh.PrivateKey
	mu       sync.Mutex
	owners   [][]byte
	resetErr error
	resets   atomic.Int32
	// restarted is closed when the step a reset returns is taken.
	restarted chan struct{}

	online atomic.Bool
	// join is what JoinWifi does; nil joins at once. joins hears each
	// network the box is given.
	join  func(context.Context, Wifi) error
	joins chan Wifi
}

func newFakeBox(t *testing.T, name string) *fakeBox {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeBox{name: name, key: key, restarted: make(chan struct{}), joins: make(chan Wifi, 8)}
}

func (b *fakeBox) Online() bool { return b.online.Load() }

func (b *fakeBox) JoinWifi(ctx context.Context, w Wifi) error {
	b.joins <- w
	if b.join != nil {
		return b.join(ctx, w)
	}
	b.online.Store(true)
	return nil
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

func (b *fakeBox) Key() []byte { return b.key.PublicKey().Bytes() }

func (b *fakeBox) OwnerSecret(phoneKey []byte) ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, owner := range b.owners {
		if bytes.Equal(owner, phoneKey) {
			peer, err := ecdh.X25519().NewPublicKey(phoneKey)
			if err != nil {
				return nil, false
			}
			secret, err := b.key.ECDH(peer)
			return secret, err == nil
		}
	}
	return nil, false
}

func (b *fakeBox) FactoryReset(context.Context) (func(), error) {
	if b.resetErr != nil {
		return nil, b.resetErr
	}
	b.resets.Add(1)
	return func() { close(b.restarted) }, nil
}

// pairs makes phone an owner's phone of the box.
func (b *fakeBox) pairs(phone *ecdh.PrivateKey) {
	b.mu.Lock()
	b.owners = append(b.owners, phone.PublicKey().Bytes())
	b.mu.Unlock()
	b.owned.Store(true)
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

// The phone's side of a reset: the ask for a number, and the reset that
// answers it.
var challengeAsk = []byte{Version, askChallenge}

func resetAsk(t *testing.T, phone *ecdh.PrivateKey, boxKey, challenge []byte) []byte {
	t.Helper()
	if len(challenge) != 1+NonceBytes || challenge[0] != Version {
		t.Fatalf("not a challenge: %x", challenge)
	}
	box, err := ecdh.X25519().NewPublicKey(boxKey)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := phone.ECDH(box)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := ResetTag(shared, challenge[1:], phone.PublicKey().Bytes(), boxKey)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]byte{Version, askReset}, phone.PublicKey().Bytes()...)
	return append(out, tag...)
}

func refusalOf(reply []byte) string {
	if len(reply) == 0 || reply[0] != refused {
		return ""
	}
	return string(reply[1:])
}

func TestANewBoxHandsItsLinkToThePhoneBesideIt(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	desk := NewDesk(box, quiet())
	var info Info
	if err := json.Unmarshal(desk.Info(), &info); err != nil || info != (Info{V: 1, Name: "FTW-A1B2C3", State: StateNew}) {
		t.Fatalf("%+v, %v", info, err)
	}
	phone, request := ask(t)
	link, why, err := open(phone, desk.Ask(context.Background(), request))
	if err != nil || why != "" || link != fakeLink {
		t.Fatalf("link %q, refusal %q, %v", link, why, err)
	}
	if box.made.Load() != 1 {
		t.Fatalf("made %d links", box.made.Load())
	}
}

func TestABoxWithAnOwnerRefusesAndMakesNoLink(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	box.owned.Store(true)
	desk := NewDesk(box, quiet())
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

func TestAnOwnerWhoArrivesWhileTheLinkIsMadeEndsTheAsk(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	box.during = func() { box.owned.Store(true) }
	desk := NewDesk(box, quiet())
	phone, request := ask(t)
	if _, why, _ := open(phone, desk.Ask(context.Background(), request)); why != ReasonOwned {
		t.Fatalf("refusal %q", why)
	}
}

func TestAnAskNobodyCouldOpenMakesNoLink(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	desk := NewDesk(box, quiet())
	for _, request := range [][]byte{nil, {Version}, append([]byte{Version}, make([]byte, keyBytes)...), bytes.Repeat([]byte{9}, 33)} {
		if why := refusalOf(desk.Ask(context.Background(), request)); why != ReasonFailed {
			t.Fatalf("%x: refusal %q", request, why)
		}
	}
	if box.made.Load() != 0 {
		t.Fatal("a link was made for an ask nobody could open")
	}
}

func TestABoxThatCannotReachFTWCloudSaysOffline(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	box.err = fmt.Errorf("waited: %w", ErrNoCloud)
	phone, request := ask(t)
	reply := NewDesk(box, quiet()).Ask(context.Background(), request)
	if _, why, _ := open(phone, reply); why != ReasonOffline {
		t.Fatalf("refusal %q", why)
	}
}

func TestABoxThatCannotMakeALinkSaysFailed(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	box.err = errors.New("FTW Cloud did not answer")
	desk := NewDesk(box, quiet())
	phone, request := ask(t)
	if _, why, _ := open(phone, desk.Ask(context.Background(), request)); why != ReasonFailed {
		t.Fatalf("refusal %q", why)
	}
}

func TestOneAskAtATime(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	inside, release := make(chan struct{}), make(chan struct{})
	box.during = func() {
		close(inside)
		<-release
	}
	desk := NewDesk(box, quiet())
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
	// A reset waits its turn too.
	if reply, _ := desk.Control(context.Background(), challengeAsk); refusalOf(reply) != ReasonBusy {
		t.Fatalf("a reset ask meanwhile: %x", reply)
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

func TestAnOwnersPhoneResetsTheBox(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	owner, _ := ask(t)
	box.pairs(owner)
	desk := NewDesk(box, quiet())

	challenge, after := desk.Control(context.Background(), challengeAsk)
	if after != nil || len(challenge) != 1+NonceBytes || challenge[0] != Version {
		t.Fatalf("challenge %x", challenge)
	}
	reply, after := desk.Control(context.Background(), resetAsk(t, owner, box.Key(), challenge))
	if !bytes.Equal(reply, Done()) || after == nil {
		t.Fatalf("reply %x, a step after it %v", reply, after != nil)
	}
	if box.resets.Load() != 1 {
		t.Fatalf("%d resets", box.resets.Load())
	}
	// The run ends only when the caller says the reply has left.
	select {
	case <-box.restarted:
		t.Fatal("the box restarted before its reply was sent")
	default:
	}
	after()
	<-box.restarted
}

func TestNobodyElseResetsTheBox(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	owner, _ := ask(t)
	box.pairs(owner)
	desk := NewDesk(box, quiet())
	ctx := context.Background()
	fresh := func() []byte {
		t.Helper()
		challenge, _ := desk.Control(ctx, challengeAsk)
		return challenge
	}
	denied := func(what string, request []byte) {
		t.Helper()
		reply, after := desk.Control(ctx, request)
		if refusalOf(reply) != ReasonDenied || after != nil {
			t.Fatalf("%s: reply %x", what, reply)
		}
	}

	// A phone that is not an owner's, with a proof right in every other way.
	stranger, _ := ask(t)
	denied("a stranger", resetAsk(t, stranger, box.Key(), fresh()))

	// An owner's key with a tag that is not its own.
	forged := resetAsk(t, owner, box.Key(), fresh())
	forged[len(forged)-1] ^= 1
	denied("a changed tag", forged)

	// A reset with no number asked for: the last one was spent by the
	// refusal above.
	spent := fresh()
	good := resetAsk(t, owner, box.Key(), spent)
	denied("a wrong first try", resetAsk(t, stranger, box.Key(), spent))
	denied("the number used again", good)

	// A proof for another number: one heard earlier and sent again.
	old := resetAsk(t, owner, box.Key(), fresh())
	fresh()
	denied("an earlier number's proof", old)

	// A number that has grown old.
	stale := fresh()
	desk.now = func() time.Time { return time.Now().Add(nonceLife + time.Second) }
	denied("an old number", resetAsk(t, owner, box.Key(), stale))
	desk.now = time.Now

	// A box nobody owns has no owner to prove: it is not reset by whoever
	// stands beside it.
	unowned := newFakeBox(t, "FTW-D4E5F6")
	other := NewDesk(unowned, quiet())
	challenge, _ := other.Control(ctx, challengeAsk)
	if reply, _ := other.Control(ctx, resetAsk(t, owner, unowned.Key(), challenge)); refusalOf(reply) != ReasonDenied {
		t.Fatalf("a box with no owner: %x", reply)
	}

	// Asks that are not asks.
	for _, request := range [][]byte{nil, {Version}, {Version, 9}, {2, askChallenge}, bytes.Repeat([]byte{Version}, 66)} {
		if reply, after := desk.Control(ctx, request); refusalOf(reply) != ReasonFailed || after != nil {
			t.Fatalf("%x: reply %x", request, reply)
		}
	}
	if box.resets.Load() != 0 || unowned.resets.Load() != 0 {
		t.Fatal("a box was reset")
	}
}

func TestABoxThatCannotBeResetSaysFailed(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	box.resetErr = errors.New("not installed with release slots")
	owner, _ := ask(t)
	box.pairs(owner)
	desk := NewDesk(box, quiet())
	challenge, _ := desk.Control(context.Background(), challengeAsk)
	reply, after := desk.Control(context.Background(), resetAsk(t, owner, box.Key(), challenge))
	if refusalOf(reply) != ReasonFailed || after != nil {
		t.Fatalf("reply %x", reply)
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

func TestRunIsOnTheAirWhetherOrNotTheBoxHasAnOwner(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	radio := newFakeRadio()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		Run(ctx, box, radio, quiet(), 0, nil)
		close(done)
	}()
	within(t, "the radio to serve a new box", radio.serving)
	// An owner arrives: the service stays on the air, for the reset an
	// owner may ask for.
	box.owned.Store(true)
	select {
	case <-radio.stopped:
		t.Fatal("the service left the air when the box got an owner")
	case <-time.After(200 * time.Millisecond):
	}
	if radio.count() != 1 {
		t.Fatalf("served %d times", radio.count())
	}
	cancel()
	within(t, "the radio to stop with the process", radio.stopped)
	within(t, "Run to return", done)
}

func TestARadioThatFailsIsTriedAgainNotSpun(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	radio := newFakeRadio()
	radio.fail = errors.New("no Bluetooth here")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	Run(ctx, box, radio, quiet(), 0, nil)
	// The first try, and no second inside the first wait.
	if radio.count() != 1 {
		t.Fatalf("tried %d times in 300 ms", radio.count())
	}
}

// The service is on the air for a minute and a half after the box starts,
// and again after the last phone left or asked something.
func TestTheServiceSleepsOnceNobodyHasBeenThereForAWhile(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	desk := NewDesk(box, quiet())
	at := time.Unix(1_800_000_000, 0)
	desk.now = func() time.Time { return at }

	// A desk told nothing never sleeps: the service stays on the air.
	if desk.Sleeps() || desk.Asleep() {
		t.Fatal("a desk with no time to stay awake sleeps")
	}
	desk.StayAwake(Awake)
	if !desk.Sleeps() {
		t.Fatal("told to sleep, it does not")
	}
	// Before the service is on the air nothing counts: Bluetooth that
	// comes up late still gets its whole time.
	at = at.Add(time.Hour)
	if desk.Asleep() {
		t.Fatal("asleep before it was ever on the air")
	}
	desk.OnAir()
	at = at.Add(Awake - time.Second)
	if desk.Asleep() {
		t.Fatal("asleep a second early")
	}
	at = at.Add(time.Second)
	if !desk.Asleep() {
		t.Fatal("still awake after its time with nobody there")
	}
	// A radio that comes back does not start the time over.
	desk.OnAir()
	if !desk.Asleep() {
		t.Fatal("going on the air again started the time over")
	}

	// Whatever a phone asks is a phone being there.
	asks := map[string]func(){
		"a read":    func() { desk.Info() },
		"an ask":    func() { desk.Ask(context.Background(), []byte{9}) },
		"a network": func() { _ = desk.Wifi(context.Background(), []byte{9}) },
		"a reset":   func() { desk.Control(context.Background(), []byte{9}) },
		"connected": desk.Seen,
	}
	for what, ask := range asks {
		at = at.Add(Awake)
		if !desk.Asleep() {
			t.Fatalf("before %s: awake after its time", what)
		}
		ask()
		if desk.Asleep() {
			t.Fatalf("%s did not count as a phone being there", what)
		}
		at = at.Add(Awake - time.Second)
		if desk.Asleep() {
			t.Fatalf("after %s: asleep a second early", what)
		}
	}
}

// A service that went to sleep is not put on the air again: that takes the
// box starting again.
func TestRunEndsWhenTheServiceSleepsAndDoesNotTryAgain(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	radio := newFakeRadio()
	radio.fail = fmt.Errorf("the radio says: %w", ErrAsleep)
	done := make(chan struct{})
	go func() {
		Run(context.Background(), box, radio, quiet(), Awake, nil)
		close(done)
	}()
	within(t, "Run to return once the service slept", done)
	if radio.count() != 1 {
		t.Fatalf("served %d times", radio.count())
	}
}

// infoOf is what the phone reads now.
func infoOf(t *testing.T, d *Desk) Info {
	t.Helper()
	var info Info
	if err := json.Unmarshal(d.Info(), &info); err != nil {
		t.Fatal(err)
	}
	return info
}

// wifiBecomes waits for the info to say how the join went.
func wifiBecomes(t *testing.T, d *Desk, want string) Info {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		info := infoOf(t, d)
		if info.Wifi == want {
			return info
		}
		if time.Now().After(deadline) {
			t.Fatalf("wifi %q after five seconds, want %q", info.Wifi, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestANewBoxJoinsTheNetworkThePhoneGives(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	release := make(chan struct{})
	box.join = func(context.Context, Wifi) error {
		<-release
		box.online.Store(true)
		return nil
	}
	d := NewDesk(box, quiet())
	if info := infoOf(t, d); info.Online || info.Wifi != "" || info.State != StateNew {
		t.Fatalf("before: %+v", info)
	}
	given := Wifi{SSID: "Orion", Password: "correct horse"}
	if err := d.Wifi(context.Background(), given.Bytes()); err != nil {
		t.Fatal(err)
	}
	if got := <-box.joins; got != given {
		t.Fatalf("joined %+v", got)
	}
	// The write is answered while the box still joins.
	if info := infoOf(t, d); info.Wifi != WifiJoining || info.Online {
		t.Fatalf("while joining: %+v", info)
	}
	close(release)
	if info := wifiBecomes(t, d, WifiJoined); !info.Online {
		t.Fatalf("after: %+v", info)
	}
}

func TestABoxWithAnOwnerTakesNoNetwork(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	box.owned.Store(true)
	d := NewDesk(box, quiet())
	if err := d.Wifi(context.Background(), Wifi{SSID: "Orion", Password: "correct horse"}.Bytes()); !errors.Is(err, ErrOwned) {
		t.Fatalf("%v", err)
	}
	select {
	case w := <-box.joins:
		t.Fatalf("an owned box joined %q", w.SSID)
	default:
	}
	if info := infoOf(t, d); info.Wifi != "" {
		t.Fatalf("%+v", info)
	}
}

func TestOneJoinAtATime(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	release := make(chan struct{})
	box.join = func(context.Context, Wifi) error { <-release; return nil }
	d := NewDesk(box, quiet())
	if err := d.Wifi(context.Background(), Wifi{SSID: "Orion"}.Bytes()); err != nil {
		t.Fatal(err)
	}
	<-box.joins
	if err := d.Wifi(context.Background(), Wifi{SSID: "Other"}.Bytes()); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second network while joining: %v", err)
	}
	close(release)
	wifiBecomes(t, d, WifiJoined)
	// Done, the box takes the next.
	if err := d.Wifi(context.Background(), Wifi{SSID: "Other"}.Bytes()); err != nil {
		t.Fatalf("the next network: %v", err)
	}
}

func TestAJoinThatFailsSaysWhy(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&JoinError{Reason: WifiPassword}, WifiPassword},
		{fmt.Errorf("wrapped: %w", &JoinError{Reason: WifiNotFound}), WifiNotFound},
		{errors.New("no NetworkManager"), WifiFailed},
	} {
		box := newFakeBox(t, "FTW-A1B2C3")
		box.join = func(context.Context, Wifi) error { return c.err }
		d := NewDesk(box, quiet())
		if err := d.Wifi(context.Background(), Wifi{SSID: "Orion", Password: "wrong password"}.Bytes()); err != nil {
			t.Fatal(err)
		}
		if info := wifiBecomes(t, d, c.want); info.Online {
			t.Fatalf("%v: online after a failed join", c.err)
		}
	}
}

func TestAJoinEndsWithTheService(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	box.join = func(ctx context.Context, _ Wifi) error {
		<-ctx.Done()
		return &JoinError{Reason: WifiFailed, Err: ctx.Err()}
	}
	d := NewDesk(box, quiet())
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.Wifi(ctx, Wifi{SSID: "Orion"}.Bytes()); err != nil {
		t.Fatal(err)
	}
	<-box.joins
	cancel()
	wifiBecomes(t, d, WifiFailed)
}

func TestANetworkThisBoxDoesNotUnderstandIsRefused(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	d := NewDesk(box, quiet())
	if err := d.Wifi(context.Background(), []byte{Version, 0, 0}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("%v", err)
	}
	select {
	case w := <-box.joins:
		t.Fatalf("joined %q", w.SSID)
	default:
	}
}
