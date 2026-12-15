package nearby

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Box is the box the setup service speaks for.
type Box interface {
	// Name is the box's own name: what the app calls the box once paired.
	Name() string
	// New reports that the box has no owner.
	New() bool
	// PairingLink makes the link an owner's phone pairs with, as the box's
	// Settings page shows it under its QR. It may wait a moment for FTW
	// Cloud, and gives up when ctx ends.
	PairingLink(ctx context.Context) (string, error)
	// Key is the box's own static public key, which a paired phone holds.
	Key() []byte
	// OwnerSecret is the secret the box shares with one of its owners'
	// phones: X25519 of the box's key and the phone's. ok is false for a
	// key that is not an owner's phone now.
	OwnerSecret(phoneKey []byte) (secret []byte, ok bool)
	// FactoryReset makes the box forget its home: its owner, phones,
	// settings, history and keys. It returns once the reset is certain,
	// with the step that ends this run so the box starts as new. The
	// caller takes that step after it has answered the phone. It fails
	// where the box cannot be reset this way.
	FactoryReset(ctx context.Context) (restart func(), err error)
	// Online reports that the box has a way out to the internet now. It
	// answers quickly: a phone reads it while it waits.
	Online() bool
	// JoinWifi saves a network and joins it. It returns once the box is on
	// it, or with the reason it is not: a *JoinError when the box knows why.
	JoinWifi(ctx context.Context, w Wifi) error
}

// JoinError says why the box did not join a network: WifiPassword,
// WifiNotFound, WifiAddress or WifiFailed, and what said so.
type JoinError struct {
	Reason string
	Err    error
}

func (e *JoinError) Error() string {
	if e.Err != nil {
		return "the box did not join the network (" + e.Reason + "): " + e.Err.Error()
	}
	return "the box did not join the network (" + e.Reason + ")"
}

func (e *JoinError) Unwrap() error { return e.Err }

// ErrNoCloud is a box that cannot reach FTW Cloud, which a phone pairs
// through: PairingLink says so with it.
var ErrNoCloud = errors.New("FTW Cloud is not reachable from this box")

// ErrOwned is a write a box with an owner does not take.
var ErrOwned = errors.New("nearby: the box has an owner")

// ErrBusy is a write that arrives while the box is still busy with one.
var ErrBusy = errors.New("nearby: the box is busy with another")

// joinPatience is how long a join may take: NetworkManager gives up on a
// network well before.
const joinPatience = 90 * time.Second

// StateOwned is Info.State once the box has an owner.
const StateOwned = "owned"

// nonceLife is how long the number a reset must answer is good for.
const nonceLife = time.Minute

// Desk answers a phone, whatever radio carried its ask. It hands a pairing
// link only to a new box's asker, and resets the box only for a phone that
// proves it is an owner's.
type Desk struct {
	box    Box
	now    func() time.Time
	random io.Reader
	log    *slog.Logger
	busy   atomic.Bool
	// joining is true while a network a phone gave is being joined.
	joining atomic.Bool

	// awake is how long the service stays on the air with no phone there;
	// zero keeps it on for as long as the box runs.
	awake time.Duration
	// seen is when a phone was last there, connected or asking, in
	// nanoseconds; before any, when the service first went on the air.
	seen atomic.Int64
	// met is the last time a phone was there (UnixNano), 0 for never.
	met atomic.Int64

	mu         sync.Mutex
	nonce      []byte
	nonceUntil time.Time
	// wifi is how the last network a phone gave went (Info.Wifi).
	wifi string
}

// NewDesk answers for box.
func NewDesk(box Box, log *slog.Logger) *Desk {
	return &Desk{box: box, now: time.Now, random: rand.Reader, log: log}
}

// StayAwake sets how long the setup service stays on the air with no phone
// there. Zero, as a new Desk has it, keeps it on for as long as the box runs.
func (d *Desk) StayAwake(awake time.Duration) { d.awake = awake }

// Sleeps reports that the service goes off the air when nobody is there.
func (d *Desk) Sleeps() bool { return d.awake > 0 }

// OnAir records the service going on the air. The time with nobody there
// counts from the first time: a radio that comes back does not start it
// over.
func (d *Desk) OnAir() { d.seen.CompareAndSwap(0, d.now().UnixNano()) }

// Seen records that a phone is there now: connected, or asking something.
func (d *Desk) Seen() {
	now := d.now().UnixNano()
	d.seen.Store(now)
	d.met.Store(now)
}

// Met is the last time a phone was at the box, connected or asking
// something; the zero time when none has been since the box started. Going
// on the air is not a phone.
func (d *Desk) Met() time.Time {
	met := d.met.Load()
	if met == 0 {
		return time.Time{}
	}
	return time.Unix(0, met)
}

// Asleep reports that no phone has been there for as long as the service
// stays awake.
func (d *Desk) Asleep() bool {
	if d.awake <= 0 {
		return false
	}
	seen := d.seen.Load()
	return seen != 0 && d.now().Sub(time.Unix(0, seen)) >= d.awake
}

// Info is what the box says of itself now.
func (d *Desk) Info() []byte {
	d.Seen()
	state := StateOwned
	if d.box.New() {
		state = StateNew
	}
	d.mu.Lock()
	wifi := d.wifi
	d.mu.Unlock()
	return Info{Name: Name(d.box), State: state, Online: d.box.Online(), Wifi: wifi}.Bytes()
}

// Wifi takes a network a phone gives the box and starts joining it. Only a
// new box takes one: an owned box's network is its owner's to change, on
// the box's page. One join runs at a time. The write is answered at once;
// the join goes on in the background, ctx bounding it, and Info says how it
// went. The password is never logged.
func (d *Desk) Wifi(ctx context.Context, request []byte) error {
	d.Seen()
	w, err := ParseWifi(request)
	if err != nil {
		d.log.Warn("nearby: a network this box does not understand", "bytes", len(request))
		return err
	}
	if !d.box.New() {
		return ErrOwned
	}
	if !d.joining.CompareAndSwap(false, true) {
		return ErrBusy
	}
	d.setWifi(WifiJoining)
	d.log.Info("nearby: a phone beside the box gave it a Wi-Fi network to join", "ssid", w.SSID,
		"open", w.Password == "", "hidden", w.Hidden)
	go func() {
		defer d.joining.Store(false)
		join, done := context.WithTimeout(ctx, joinPatience)
		defer done()
		err := d.box.JoinWifi(join, w)
		if err == nil {
			d.log.Info("nearby: the box joined the network the phone gave", "ssid", w.SSID)
			d.setWifi(WifiJoined)
			return
		}
		reason := WifiFailed
		var je *JoinError
		if errors.As(err, &je) && je.Reason != "" {
			reason = je.Reason
		}
		d.log.Warn("nearby: the box did not join the network the phone gave", "ssid", w.SSID, "reason", reason, "err", err)
		d.setWifi(reason)
	}()
	return nil
}

func (d *Desk) setWifi(state string) {
	d.mu.Lock()
	d.wifi = state
	d.mu.Unlock()
}

// Name is the box's name as the phone accepts it: never empty, never
// longer than MaxName.
func Name(box Box) string {
	name := box.Name()
	if name == "" {
		name = "FTW"
	}
	if len(name) > MaxName {
		name = name[:MaxName]
	}
	return name
}

// Ask answers one ask for a pairing link and always has a reply: the sealed
// link, or a refusal with its word. One ask runs at a time; a second one
// meanwhile is told the box is busy. The link is never logged.
func (d *Desk) Ask(ctx context.Context, request []byte) []byte {
	d.Seen()
	if !d.busy.CompareAndSwap(false, true) {
		return Refusal(ReasonBusy)
	}
	defer d.busy.Store(false)

	// The secret first: an ask nobody could open makes no link.
	seal, err := NewSeal(request, d.random)
	if err != nil {
		d.log.Warn("nearby: an ask this box does not understand", "bytes", len(request))
		return Refusal(ReasonFailed)
	}
	if !d.box.New() {
		return Refusal(ReasonOwned)
	}
	link, err := d.box.PairingLink(ctx)
	if err != nil {
		d.log.Warn("nearby: no pairing link for the phone beside the box", "err", err)
		if errors.Is(err, ErrNoCloud) {
			return Refusal(ReasonOffline)
		}
		return Refusal(ReasonFailed)
	}
	// The owner may have arrived while the link was made.
	if !d.box.New() {
		return Refusal(ReasonOwned)
	}
	d.log.Info("audit: pairing link handed to a phone beside the box over Bluetooth")
	return seal.Answer(link)
}

// Control answers one ask on the reset characteristic and always has a
// reply. A challenge gets a number to use once. A reset with a proof made
// from that number and an owner's phone key resets the box: the reply says
// done, and after is the step that ends this run, for the caller to take
// once the reply is on its way. Every other ask is refused, and nothing in a
// refusal says which check failed.
func (d *Desk) Control(ctx context.Context, request []byte) (reply []byte, after func()) {
	d.Seen()
	if !d.busy.CompareAndSwap(false, true) {
		return Refusal(ReasonBusy), nil
	}
	defer d.busy.Store(false)

	challenge, proof, err := ParseControl(request)
	if err != nil {
		d.log.Warn("nearby: a reset ask this box does not understand", "bytes", len(request))
		return Refusal(ReasonFailed), nil
	}
	if challenge {
		nonce := make([]byte, NonceBytes)
		if _, err := io.ReadFull(d.random, nonce); err != nil {
			return Refusal(ReasonFailed), nil
		}
		d.mu.Lock()
		d.nonce, d.nonceUntil = nonce, d.now().Add(nonceLife)
		d.mu.Unlock()
		return Challenge(nonce), nil
	}

	// The number is spent by the first reset that names it, right or wrong.
	d.mu.Lock()
	nonce, fresh := d.nonce, d.now().Before(d.nonceUntil)
	d.nonce = nil
	d.mu.Unlock()
	if nonce == nil || !fresh {
		return Refusal(ReasonDenied), nil
	}
	secret, owner := d.box.OwnerSecret(proof.PhoneKey)
	if !owner || !CheckResetTag(secret, nonce, proof.PhoneKey, d.box.Key(), proof.Tag) {
		d.log.Warn("audit: factory reset over Bluetooth refused: the asker did not prove it is an owner's phone")
		return Refusal(ReasonDenied), nil
	}
	restart, err := d.box.FactoryReset(ctx)
	if err != nil {
		d.log.Warn("nearby: an owner asked for a factory reset and the box could not do it", "err", err)
		return Refusal(ReasonFailed), nil
	}
	d.log.Info("audit: factory reset asked for by an owner's phone over Bluetooth; the box starts as new")
	return Done(), restart
}
