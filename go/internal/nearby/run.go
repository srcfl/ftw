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

// Run keeps the setup service on the air for as long as the box runs,
// whatever network the box has and whether or not it has an owner: a new box
// is paired through it, and an owner's phone resets the box through it. It
// returns when ctx ends.
//
// It never touches the control loop: one goroutine, one ask at a time, and a
// radio that fails only costs a log line and a later try.
func Run(ctx context.Context, box Box, radio Radio, log *slog.Logger) {
	desk := NewDesk(box, log)
	wait := retryFirst
	var said string
	for ctx.Err() == nil {
		started := time.Now()
		err := radio.Serve(ctx, desk)
		if ctx.Err() != nil {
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
