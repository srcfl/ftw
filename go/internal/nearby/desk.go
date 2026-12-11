package nearby

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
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
}

// StateOwned is Info.State once the box has an owner or its setup time has
// passed. The service is then on its way off the air.
const StateOwned = "owned"

// Desk answers a phone, whatever radio carried its ask. It hands a link only
// to a new box's asker and only until its setup time ends.
type Desk struct {
	box    Box
	until  time.Time
	now    func() time.Time
	random io.Reader
	log    *slog.Logger
	busy   atomic.Bool
}

// NewDesk answers for box until its setup time ends.
func NewDesk(box Box, until time.Time, log *slog.Logger) *Desk {
	return &Desk{box: box, until: until, now: time.Now, random: rand.Reader, log: log}
}

// Open reports that the box may be set up by whoever is beside it now: it
// has no owner and its setup time has not passed.
func (d *Desk) Open() bool {
	return d.now().Before(d.until) && d.box.New()
}

// Info is what the box says of itself now.
func (d *Desk) Info() []byte {
	state := StateNew
	if !d.Open() {
		state = StateOwned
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

// Ask answers one ask and always has a reply: the sealed link, or a refusal
// with its word. One ask runs at a time; a second one meanwhile is told the
// box is busy. The link is never logged.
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
	if !d.Open() {
		return Refusal(ReasonOwned)
	}
	link, err := d.box.PairingLink(ctx)
	if err != nil {
		d.log.Warn("nearby: no pairing link for the phone beside the box", "err", err)
		return Refusal(ReasonFailed)
	}
	// The owner may have arrived while the link was made.
	if !d.Open() {
		return Refusal(ReasonOwned)
	}
	d.log.Info("audit: pairing link handed to a phone beside the box over Bluetooth")
	return seal.Answer(link)
}
