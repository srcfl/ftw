package nearby

import (
	"context"
	"crypto/rand"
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
}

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

	mu         sync.Mutex
	nonce      []byte
	nonceUntil time.Time
}

// NewDesk answers for box.
func NewDesk(box Box, log *slog.Logger) *Desk {
	return &Desk{box: box, now: time.Now, random: rand.Reader, log: log}
}

// Info is what the box says of itself now.
func (d *Desk) Info() []byte {
	state := StateOwned
	if d.box.New() {
		state = StateNew
	}
	return InfoBytes(Name(d.box), state)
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
