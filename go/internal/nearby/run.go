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
//
// busy, when not nil, is told when a phone starts setting up a new box and
// when that is over (SetupQuiet, SetupMost): the computer the box runs on
// may hold back a restart of its own meanwhile.
func Run(ctx context.Context, box Box, radio Radio, log *slog.Logger, awake time.Duration, busy func(bool)) {
	desk := NewDesk(box, log)
	desk.StayAwake(awake)
	if busy != nil {
		// The watch outlives the service going off the air: a setup that
		// began goes on over FTW Cloud, and ends when the phone has been
		// away for SetupQuiet.
		go watchSetup(ctx, box, desk, busy, setupLook)
	}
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

// SetupQuiet is how long after a phone was last at a new box its setup still
// counts as under way: the phone leaves Bluetooth once the box is online and
// goes on through FTW Cloud, to its passkey and the devices on the network.
const SetupQuiet = 3 * time.Minute

// SetupMost is the longest one setup holds the computer back. A phone that
// never lets go, or a stranger's that keeps asking a box nobody owns, does
// not keep the box from ever being restarted.
const SetupMost = 30 * time.Minute

// setupLook is how often the watch looks.
const setupLook = 5 * time.Second

// setup follows one stretch of a phone setting up a new box.
type setup struct {
	// began is when the stretch began; the zero time between stretches.
	began time.Time
}

// underWay reports whether a first setup is under way at now. A stretch
// begins when a phone is at a box with no owner, goes on while the phone
// has been there within SetupQuiet, whether or not the box has its owner by
// then, and holds for SetupMost at the longest. The next begins only after
// the phone has been away for SetupQuiet.
func (s *setup) underWay(now time.Time, isNew bool, met time.Time) bool {
	recent := !met.IsZero() && now.Sub(met) < SetupQuiet
	if !recent {
		s.began = time.Time{}
		return false
	}
	if s.began.IsZero() {
		if !isNew {
			return false
		}
		s.began = now
	}
	return now.Sub(s.began) < SetupMost
}

// watchSetup tells busy when a first setup begins and ends, until ctx ends.
func watchSetup(ctx context.Context, box Box, desk *Desk, busy func(bool), every time.Duration) {
	var s setup
	held := false
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if held {
				busy(false)
			}
			return
		case <-tick.C:
			if now := s.underWay(desk.now(), box.New(), desk.Met()); now != held {
				held = now
				busy(held)
			}
		}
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
