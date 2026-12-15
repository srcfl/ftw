// Package drivercontrol owns what is held on a driver: bounded values, sent
// and released under one per-driver lock, and handed back to the device's own
// default when they end.
//
// A driver's default covers the whole device. Controls whose driver can let
// go of each one alone are held side by side: one ending leaves the others,
// and the last one ending sends the default. Any other control is held by
// itself.
//
// It moved here from the API package unchanged so that more than one caller
// can share it. An operator's hold and, later, a planned value must go
// through the same lock and the same expiry, or each would expire into a
// default that undoes the other (docs/adr/0012).
//
// Holds are process-lifetime only, deliberately: a restart should leave no
// device held by a setting nobody remembers making.
package drivercontrol

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

// DefaultTimeout bounds a default sent without a caller deadline, and a
// command sent while the per-driver lock is held.
const DefaultTimeout = 10 * time.Second

// Registry is the part of drivers.Registry holds need.
type Registry interface {
	SendWithGeneration(ctx context.Context, name string, payload []byte) (uint64, error)
	ControlStatus(name string) (drivers.DriverControlStatus, bool)
	SendDefault(ctx context.Context, name string) error
}

// Hold is one active setting. The timer is what releases it; the fields are
// what the UI shows meanwhile.
type Hold struct {
	Control    string `json:"control"`
	Value      any    `json:"value,omitempty"`
	ExpiresAt  int64  `json:"expires_at_ms"`
	Generation uint64 `json:"-"`

	// release is the command that hands back this control alone. Nil when
	// only the driver's default does.
	release []byte
	armedAt time.Time
	timer   *time.Timer
}

// Command is one declared control's value on its way to a driver.
type Command struct {
	Control string
	Value   any
	// Body is what the driver's command hook gets.
	Body []byte
	// Release is the command that hands back this control alone, for a
	// control whose driver declares release_alone. Nil for every other.
	Release []byte
}

// State serializes command dispatch, default dispatch and hold transitions
// for one driver. It is opaque outside this package: callers go through
// Holds' methods, which take and release its lock themselves.
type State struct {
	mu sync.Mutex
	// holds is at most one per control, the latest last. More than one only
	// when every one of them has a release of its own.
	holds []*Hold
}

// Holds is every driver's State.
type Holds struct {
	registry func() Registry

	mu     sync.Mutex
	states map[string]*State

	// Test seams, nil in production and set only through Seams. Guarded by
	// mu.
	beforeStateLock        func()
	beforeDefaultStateLock func()
}

// New returns empty holds. registry is read at each use, so a caller whose
// registry is absent gets the same answers it did before this package
// existed.
func New(registry func() Registry) *Holds {
	return &Holds{registry: registry, states: make(map[string]*State)}
}

func (h *Holds) reg() Registry {
	if h.registry == nil {
		return nil
	}
	return h.registry()
}

// Send dispatches the command to the driver and holds its control for d.
// The send and the hold transition happen under one per-driver lock, and the
// device call has a deadline because hold expiry waits on that lock. On error
// every hold on the driver is cleared and nothing is armed: a failed command
// puts the device back on its default. When the registry refused the command
// before that, and other controls were held, the default is sent here, so no
// value outlives the hold that would have ended it.
//
// done runs with the outcome while the lock is still held, so a caller that
// reads registry status to explain an error sees it before any lifecycle
// change waiting on this driver can proceed.
func (h *Holds) Send(ctx context.Context, name string, cmd Command, d time.Duration, done func(Hold, error)) {
	reg := h.reg()
	if reg == nil {
		done(Hold{}, errors.New("driver registry not available"))
		return
	}
	// Keep command dispatch and hold transitions under one per-driver lock.
	// Registry.SendWithGeneration selects the concrete running instance and
	// returns its generation, so expiry can never pair a new command with an
	// old status snapshot. The state lookup and lock are also one lifecycle
	// transaction: clearState takes the same locks in the same order, so it
	// cannot remove the map entry between these operations.
	state := h.lock(name)
	defer state.mu.Unlock()
	sendCtx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	generation, err := reg.SendWithGeneration(sendCtx, name, cmd.Body)
	if err != nil {
		others := slices.ContainsFunc(state.holds, func(o *Hold) bool { return o.Control != cmd.Control })
		h.clearLocked(state)
		done(Hold{}, err)
		if others {
			if err := h.restoreLocked(context.Background(), name); err != nil {
				slog.Error("default after a failed control command failed", "driver", name, "err", err)
			}
		}
		return
	}
	hold := h.armLocked(name, state, cmd, generation, d)
	out := *hold
	out.timer = nil
	done(out, nil)
}

func (h *Holds) stateLocked(name string) *State {
	if h.states == nil {
		h.states = make(map[string]*State)
	}
	state := h.states[name]
	if state == nil {
		state = &State{}
		h.states[name] = state
	}
	return state
}

// lock serializes a state map lookup with acquisition of that driver's
// mutex. Lifecycle invalidation uses h.mu -> state.mu as well, so a request
// can either own the state before removal starts or see a removed state
// after removal finishes; it cannot keep a pointer that was deleted in
// between.
func (h *Holds) lock(name string) *State {
	h.mu.Lock()
	state := h.stateLocked(name)
	if h.beforeStateLock != nil {
		h.beforeStateLock()
	}
	state.mu.Lock()
	h.mu.Unlock()
	return state
}

// tryLockExisting locks a state that already exists without creating one
// for a driver that may have been removed concurrently, and without waiting:
// locked is false when another request holds the state. Lifecycle
// invalidation uses the same h.mu -> state.mu order.
func (h *Holds) tryLockExisting(name string) (state *State, locked bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state = h.states[name]
	if state == nil {
		return nil, false
	}
	return state, state.mu.TryLock()
}

// armLocked replaces the control's own hold and every hold it cannot sit
// beside; the caller holds state's lock. Without a release of their own, two
// overlapping holds would each expire into a default that undoes the other.
func (h *Holds) armLocked(name string, state *State, cmd Command, generation uint64, d time.Duration) *Hold {
	h.dropLocked(state, func(o *Hold) bool {
		return o.Control == cmd.Control || o.Generation != generation || !together(o.release, cmd.Release)
	})
	now := time.Now()
	hold := &Hold{
		Control:    cmd.Control,
		Value:      cmd.Value,
		release:    cmd.Release,
		ExpiresAt:  now.Add(d).UnixMilli(),
		Generation: generation,
		armedAt:    now,
	}
	hold.timer = time.AfterFunc(d, func() {
		if err := h.expire(name, state, hold); err != nil {
			slog.Error("control hold expiry default failed; registry recovery gate remains active", "driver", name, "err", err)
		}
	})
	state.holds = append(state.holds, hold)
	return hold
}

// together is whether two controls with these releases can be held at once.
func together(a, b []byte) bool { return a != nil && b != nil }

func (h *Holds) clearLocked(state *State) {
	h.dropLocked(state, func(*Hold) bool { return true })
}

// dropLocked forgets the holds drop picks and stops their timers. It sends
// nothing.
func (h *Holds) dropLocked(state *State, drop func(*Hold) bool) {
	state.holds = slices.DeleteFunc(state.holds, func(o *Hold) bool {
		if !drop(o) {
			return false
		}
		if o.timer != nil {
			o.timer.Stop()
		}
		return true
	})
}

// endLocked hands one held control back. While others are held it lets go of
// that control alone; the last one sends the driver's own default, which also
// covers a value an earlier hold left behind. A driver that fails to let go
// of one control gets the default for all of them: nothing else is known to
// end it.
func (h *Holds) endLocked(ctx context.Context, name string, state *State, hold *Hold) error {
	h.dropLocked(state, func(o *Hold) bool { return o == hold })
	if len(state.holds) == 0 || hold.release == nil {
		h.clearLocked(state)
		return h.sendDefaultLocked(ctx, name)
	}
	reg := h.reg()
	if reg == nil {
		h.clearLocked(state)
		return errors.New("driver registry not available")
	}
	sendCtx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	generation, err := reg.SendWithGeneration(sendCtx, name, hold.release)
	if err == nil && generation == hold.Generation {
		return nil
	}
	h.clearLocked(state)
	if err == nil {
		// A new instance started on its own default and holds nothing.
		return nil
	}
	slog.Warn("a control was not released alone; sending the driver's default", "driver", name, "control", hold.Control, "err", err)
	// The caller's deadline may be what failed the release.
	return h.restoreLocked(context.WithoutCancel(ctx), name)
}

// restoreLocked sends the default after a failed command, unless the registry
// has put the device there already or is retrying it.
func (h *Holds) restoreLocked(ctx context.Context, name string) error {
	if reg := h.reg(); reg != nil {
		if status, ok := reg.ControlStatus(name); !ok || status.DefaultConfirmed || status.RecoveryPending {
			return nil
		}
	}
	return h.sendDefaultLocked(ctx, name)
}

// expire hands the device back to itself. It checks identity first: a hold
// that was replaced or released already had its timer stopped, but a timer
// that had begun firing cannot be stopped, and defaulting a driver that an
// operator has just set again is the one wrong answer here.
func (h *Holds) expire(name string, state *State, fired *Hold) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !slices.Contains(state.holds, fired) {
		return nil
	}
	reg := h.reg()
	if reg == nil {
		h.clearLocked(state)
		return errors.New("driver registry not available")
	}
	status, ok := reg.ControlStatus(name)
	if !ok || status.Generation != fired.Generation {
		// A stopped generation must never default a replacement instance.
		h.clearLocked(state)
		return nil
	}
	return h.endLocked(context.Background(), name, state, fired)
}

// Release ends one control's hold now and leaves the others. A control that
// is not held sends nothing: what else is held on the driver stays. It waits
// for a command in flight, up to DefaultTimeout, so the control tick must not
// call it.
func (h *Holds) Release(ctx context.Context, name, control string) error {
	reg := h.reg()
	if reg == nil {
		return errors.New("driver registry not available")
	}
	if _, ok := reg.ControlStatus(name); !ok {
		return fmt.Errorf("driver %q not found", name)
	}
	state := h.peek(name)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	h.currentLocked(name, state)
	for _, hold := range state.holds {
		if hold.Control == control {
			return h.endLocked(ctx, name, state, hold)
		}
	}
	return nil
}

// SendDefault is the shared safety path for watchdogs and release. It clears
// every hold while holding the same per-driver lock used by command dispatch,
// then sends the driver's own default with a bounded context. A caller
// without a deadline gets the 10-second safety deadline.
//
// The control tick calls this, so it never waits for a command in flight.
// When one holds the lock, the default goes first: SendDefault cancels that
// command and refuses new ones until the default is confirmed. The holds are
// cleared once the lock is free, but only those armed before the default
// returned. A later one belongs to a command sent after the default and
// keeps its own expiry.
func (h *Holds) SendDefault(ctx context.Context, name string) error {
	reg := h.reg()
	if reg == nil {
		return errors.New("driver registry not available")
	}
	if _, ok := reg.ControlStatus(name); !ok {
		return fmt.Errorf("driver %q not found", name)
	}
	h.mu.Lock()
	before := h.beforeDefaultStateLock
	h.mu.Unlock()
	if before != nil {
		before()
	}
	state, locked := h.tryLockExisting(name)
	if locked {
		defer state.mu.Unlock()
		h.clearLocked(state)
		return h.sendDefaultLocked(ctx, name)
	}
	err := h.sendDefaultLocked(ctx, name)
	if state != nil {
		defaulted := time.Now()
		go func() {
			state.mu.Lock()
			defer state.mu.Unlock()
			h.dropLocked(state, func(o *Hold) bool { return !o.armedAt.After(defaulted) })
		}()
	}
	return err
}

func (h *Holds) sendDefaultLocked(ctx context.Context, name string) error {
	reg := h.reg()
	if reg == nil {
		return errors.New("driver registry not available")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	return reg.SendDefault(ctx, name)
}

// All returns a copy of every hold on the driver, the latest first. Holds
// bound to a generation that is no longer running are cleared, not returned.
// It waits as Active does.
func (h *Holds) All(name string) []Hold {
	state := h.peek(name)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	h.currentLocked(name, state)
	out := make([]Hold, 0, len(state.holds))
	for _, hold := range slices.Backward(state.holds) {
		c := *hold
		c.timer = nil
		out = append(out, c)
	}
	return out
}

// Together is whether a command could be held beside this hold: both can be
// released alone.
func (hold Hold) Together(cmd Command) bool { return together(hold.release, cmd.Release) }

// Active returns a copy of the driver's latest hold, or nil. A hold bound to
// a generation that is no longer running is cleared, not returned.
//
// It takes the per-driver lock, so it waits for a command in flight, up to
// DefaultTimeout. That suits a request. The control tick must use TryActive.
func (h *Holds) Active(name string) *Hold {
	state := h.peek(name)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return h.activeLocked(name, state)
}

// TryActive is Active for a caller that must not wait, as the control tick
// must not. known is false when a command or a default holds the driver's
// lock: the hold is then changing, and the caller should treat the driver as
// held and look again on its next tick rather than send anything.
func (h *Holds) TryActive(name string) (hold *Hold, known bool) {
	state, locked := h.tryLockExisting(name)
	if state == nil {
		return nil, true
	}
	if !locked {
		return nil, false
	}
	defer state.mu.Unlock()
	return h.activeLocked(name, state), true
}

// currentLocked clears holds whose driver instance is gone.
func (h *Holds) currentLocked(name string, state *State) {
	if len(state.holds) == 0 {
		return
	}
	reg := h.reg()
	if reg == nil {
		h.clearLocked(state)
		return
	}
	status, ok := reg.ControlStatus(name)
	h.dropLocked(state, func(o *Hold) bool { return !ok || o.Generation != status.Generation })
}

func (h *Holds) activeLocked(name string, state *State) *Hold {
	h.currentLocked(name, state)
	if len(state.holds) == 0 {
		return nil
	}
	hold := *state.holds[len(state.holds)-1]
	hold.timer = nil
	return &hold
}

// peek returns the driver's state without creating one.
func (h *Holds) peek(name string) *State {
	h.mu.Lock()
	state := h.states[name]
	h.mu.Unlock()
	return state
}

// Clear is called by the registry before a driver generation is removed. It
// stops the old timer and drops the map entry so a re-added driver cannot
// inherit a hold from the previous instance.
func (h *Holds) Clear(name string) {
	h.clearState(name, nil)
}

func (h *Holds) clearState(name string, expected *State) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.states[name]
	if expected != nil && state != expected {
		return
	}
	if state == nil {
		return
	}
	state.mu.Lock()
	h.clearLocked(state)
	delete(h.states, name)
	state.mu.Unlock()
}
