package nearby

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Radio carries the setup service. The service is on the air while Serve
// runs: it returns nil once ctx ends, or the reason it could not go on.
type Radio interface {
	Serve(ctx context.Context, desk *Desk) error
}

const (
	// A radio that cannot serve is tried again, at first soon and then less
	// often: Bluetooth may come up after Core, or be switched on later.
	retryFirst = 10 * time.Second
	retryMost  = 5 * time.Minute
	// steady is how long a radio serves before a failure counts as new.
	steady = time.Minute
)

// Awake is how long the setup service stays on the air with no phone
// there: from the moment the box starts, and again after the last phone
// left or asked something. A box is set up in its first minutes; after
// that it is not there for a stranger in range to find.
const Awake = 90 * time.Second

// ErrAsleep is a Serve that ended because no phone was there for as long
// as the service stays awake. It is not tried again: the service comes
// back when the box starts again.
var ErrAsleep = errors.New("nearby: nobody was there, and the setup service went off the air")

// Run puts the setup service on the air when the box starts, whatever
// network the box has and whether or not it has an owner: a new box is
// paired through it, and an owner's phone resets the box through it. With
// no phone connected and nothing asked for awake, the service goes off the
// air and stays off until the box starts again; a phone that is connected
// keeps it on for as long as it is. An awake of zero keeps the service on
// for as long as the box runs. Run returns when ctx ends, or when the
// service has gone off the air.
//
// It never touches the control loop: one goroutine, one ask at a time, and a
// radio that fails only costs a log line and a later try.
func Run(ctx context.Context, box Box, radio Radio, log *slog.Logger, awake time.Duration) {
	desk := NewDesk(box, log)
	desk.StayAwake(awake)
	wait := retryFirst
	var said string
	for ctx.Err() == nil {
		started := time.Now()
		err := radio.Serve(ctx, desk)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrAsleep) {
			log.Info("nearby: no phone for a while; Bluetooth setup is off the air until the box starts again", "after", awake.String())
			return
		}
		if err == nil {
			err = errors.New("the radio stopped serving")
		}
		if time.Since(started) > steady {
			wait, said = retryFirst, ""
		}
		// The same reason is said once, not at every try, and as a fact: a
		// computer without Bluetooth has nothing to fix.
		if msg := err.Error(); msg != said {
			log.Info("nearby: Bluetooth setup is not available", "err", err, "retry_in", wait.String())
			said = msg
		}
		if !sleep(ctx, wait) {
			return
		}
		wait = min(wait*2, retryMost)
	}
}

// sleep waits d, or returns false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
