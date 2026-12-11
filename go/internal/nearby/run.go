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
	// watchEvery is how often Run asks the box whether it is still new. An
	// owner who arrives between two looks is refused by the desk at once.
	watchEvery = 2 * time.Second
	// A radio that cannot serve is tried again, at first soon and then less
	// often: Bluetooth may come up after Core, or be switched on later.
	retryFirst = 10 * time.Second
	retryMost  = 2 * time.Minute
	// steady is how long a radio serves before a failure counts as new.
	steady = time.Minute
)

// Run keeps the setup service on the air while the box is new, until its
// setup time ends at until. It returns then, or when ctx ends, and nothing
// reopens the service short of a new process: a box left alone does not
// stay findable.
//
// It never touches the control loop: one goroutine, one ask at a time, and a
// radio that fails only costs a log line and a later try.
func Run(ctx context.Context, box Box, radio Radio, until time.Time, log *slog.Logger) {
	ctx, stop := context.WithDeadline(ctx, until)
	defer stop()
	desk := NewDesk(box, until, log)
	wait := retryFirst
	var said string
	for ctx.Err() == nil {
		if !box.New() {
			if !sleep(ctx, watchEvery) {
				break
			}
			continue
		}
		started := time.Now()
		err := serveWhileNew(ctx, box, radio, desk)
		switch {
		case ctx.Err() != nil:
		case err == nil:
			log.Info("nearby: the box has an owner; Bluetooth setup is off")
			wait, said = retryFirst, ""
		default:
			// The same reason is said once, not at every try, and as a
			// fact: a computer without Bluetooth has nothing to fix.
			if msg := err.Error(); msg != said {
				log.Info("nearby: Bluetooth setup is not available", "err", err, "retry_in", wait.String())
				said = msg
			}
			if time.Since(started) > steady {
				wait = retryFirst
			}
			if !sleep(ctx, wait) {
				break
			}
			wait = min(wait*2, retryMost)
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		log.Info("nearby: setup time has passed; Bluetooth setup is off until the box starts again")
	}
}

// serveWhileNew has the radio serve until the box has an owner, ctx ends or
// the radio gives up. nil means the box stopped being new.
func serveWhileNew(ctx context.Context, box Box, radio Radio, desk *Desk) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		tick := time.NewTicker(watchEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !box.New() {
					stop()
					return
				}
			}
		}
	}()
	err := radio.Serve(ctx, desk)
	if ctx.Err() != nil {
		// Asked to stop: whatever the radio said on its way out is not a
		// failure.
		return nil
	}
	if err == nil {
		err = errors.New("the radio stopped serving")
	}
	return err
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
