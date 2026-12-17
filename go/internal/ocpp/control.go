package ocpp

// Control for OCPP chargers.
//
// Command has the same shape as drivers.Registry.Send, so the loadpoint
// controller dispatches to an OCPP charger without knowing it is not a Lua
// driver. The command vocabulary is the one every EV driver already implements
// — ev_set_current, ev_pause, ev_start, ev_resume — so nothing upstream of here
// needs a special case.
//
// Everything is expressed as a current limit rather than a remote start/stop.
// That is deliberate: RemoteStopTransaction is unreliable in the field on
// Charge Amps hardware, where units acknowledge the stop and return to charging
// on their own. A charging profile of 0 A is honoured consistently, so pausing
// is "allow zero amps" rather than "end the transaction", and resuming raises
// the limit again. It also leaves the transaction open, so the session meter
// keeps accumulating across a pause instead of being split in two.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/lorenzodonini/ocpp-go/ocpp1.6/smartcharging"
	"github.com/lorenzodonini/ocpp-go/ocpp1.6/types"
	smartcharging201 "github.com/lorenzodonini/ocpp-go/ocpp2.0.1/smartcharging"
	types201 "github.com/lorenzodonini/ocpp-go/ocpp2.0.1/types"
)

const (
	// IEC 61851 does not allow a duty cycle below 6 A. Charging is either off
	// or at least this much; anything between is refused by the vehicle or
	// leaves it drawing an unpredictable current.
	minChargeAmps = 6.0

	// Fallback electrical assumptions, used only when the command omits them.
	// A command from the loadpoint controller carries the real site values.
	defaultVoltage = 230.0
	defaultPhases  = 3

	// Ceiling applied when a command asks to resume without saying how fast
	// and we have never set a limit for this charger.
	defaultMaxAmps = 16.0

	// How long to wait for a charger to confirm a profile before giving up.
	// Control runs on a tick; a command that has not landed by now is better
	// reported as failed than left blocking the loop.
	commandTimeout = 10 * time.Second

	// Charge-point-wide default profile, for a loadpoint that names the
	// whole charger. Connector 0 means "every connector", which avoids
	// depending on per-connector ids — those are unreliable on dual-socket
	// units such as the Charge Amps Aura. It is a default for each connector
	// on its own, not a shared budget: 16 A there lets two cars draw 16 A
	// each. A loadpoint that names one outlet ("<id>:<n>") gets a profile
	// on that connector instead; see outletProfile.
	allConnectors = 0

	// The 2.0.1 equivalent: EVSE 0 addresses the whole charging station.
	allEVSEs = 0

	// Where a limit goes when the charger refuses a charge-point-wide one.
	// OCPP 1.6 permits a TxDefaultProfile on connector 0 — it is how a
	// profile is applied to every connector — but some chargers read the
	// connector-0 rule as ChargePointMaxProfile-only and reject it. On a
	// single-socket unit connector 1 means the same thing.
	firstConnector = 1

	// A single, stable profile id and stack level means each new limit
	// replaces the previous one instead of stacking on top of it.
	ftwProfileID = 1
	// 2.0.1 schedules carry their own id; one stable id keeps replacement
	// semantics identical to 1.6.
	ftwScheduleID  = 1
	ftwStackLevel  = 0
	scheduleStartS = 0

	// An outlet's own profile sits one stack level above the charger-wide
	// one, so it wins over a connector-0 profile still installed from
	// before the outlet was named — whichever way a charger reads the
	// connector-0 default against a connector's own.
	ftwOutletStackLevel = 1
)

// profileTarget names one installed FTW profile: where it goes, its id and its
// stack level. Same id and stack level replace; different ones stack.
type profileTarget struct {
	connector  int
	profileID  int
	scheduleID int
	stackLevel int
}

// chargerProfile is the charger-wide limit on connector 0, or its retry on
// connector 1. Both carry the same id, so either replaces the other.
func chargerProfile(connector int) profileTarget {
	return profileTarget{connector: connector, profileID: ftwProfileID, scheduleID: ftwScheduleID, stackLevel: ftwStackLevel}
}

// outletProfile is one named outlet's own limit. Each outlet gets its own id:
// on 1.6 a profile with an id already installed replaces it whatever its
// connector, so a shared id would let one outlet's limit erase the other's.
func outletProfile(connector int) profileTarget {
	return profileTarget{connector: connector, profileID: ftwProfileID + connector, scheduleID: ftwScheduleID + connector, stackLevel: ftwOutletStackLevel}
}

// The profile is Relative, not Absolute.
//
// FTW's schedule has one period at second 0 and no end: "hold this limit until
// I send another". Absolute expresses that only with a startSchedule
// timestamp, and the specification says an absolute schedule with none is
// relative to the start of charging anyway — so the two spellings mean the
// same thing here, and only one of them can be misread.
//
// It is misread in practice. A charger that parses the missing timestamp
// strictly finds no valid start, treats the profile as not yet active, and
// answers Accepted while charging on at full rate. That is the worst failure
// this layer has: FTW logs a limit it never imposed, and the planner counts
// energy the site is not saving. Relative needs no timestamp, so there is
// nothing to misparse — and it does not depend on the charger's clock
// agreeing with ours, which on EV chargers is not a safe assumption.
const (
	profileKind16  = types.ChargingProfileKindRelative
	profileKind201 = types201.ChargingProfileKindRelative
)

// command is the JSON payload the loadpoint controller sends to EV drivers.
// Only the fields that affect a current limit are read here.
type command struct {
	Action          string  `json:"action"`
	PowerW          float64 `json:"power_w"`
	Voltage         float64 `json:"voltage"`
	SitePhases      int     `json:"site_phases"`
	MaxAmpsPerPhase float64 `json:"max_amps_per_phase"`
	PhaseMode       string  `json:"phase_mode"`
}

// ErrNotConnected is returned when a command targets a charge point that is not
// currently connected. Callers use it to tell "wrong name" apart from "charger
// is offline right now".
var ErrNotConnected = errors.New("ocpp: charger not connected")

// Command applies an EV control command to a connected charge point, or to
// one of its outlets when name is "<charger id>:<connector>". The signature
// matches drivers.Registry.Send so it can back a loadpoint SenderFunc
// directly.
func (s *Server) Command(ctx context.Context, name string, payload []byte) (resultErr error) {
	if s != nil && s.handler != nil && s.handler.tel != nil {
		record := s.handler.tel.BeginCommand(name, payload, time.Now())
		defer func() {
			result := "accepted"
			if resultErr != nil {
				result = "failed"
			}
			if errors.Is(resultErr, context.Canceled) || errors.Is(resultErr, context.DeadlineExceeded) {
				result = "unconfirmed"
			}
			s.handler.tel.CompleteCommand(record, result)
		}()
	}
	if s == nil || s.cs == nil {
		return errors.New("ocpp: server not running")
	}
	if !s.handler.IsOnline(name) {
		return fmt.Errorf("%w: %s", ErrNotConnected, name)
	}
	id, connector := s.handler.resolve(name)

	var c command
	if err := json.Unmarshal(payload, &c); err != nil {
		return fmt.Errorf("ocpp: bad command payload for %s: %w", name, err)
	}

	switch c.Action {
	case "ev_set_current", "ev_pause", "ev_start", "ev_resume":
		s.handler.cancelBootLimit(id)
	}

	switch c.Action {
	case "init", "deinit":
		// Lifecycle hooks that only mean something to a Lua VM.
		return nil

	case "ev_set_current":
		return s.setLimitOn(ctx, id, connector, c.amps(), c.numberPhases())

	case "ev_pause":
		// Phase count is meaningless at zero amps.
		return s.setLimitOn(ctx, id, connector, 0, nil)

	case "ev_start", "ev_resume":
		// A resume without a rate means "as fast as previously allowed", on
		// the phases that rate was given for. A profile that names no phases
		// means three to the charger, so a one-phase rate resumed without
		// them would switch the car to three phases at that current.
		amps, phases := c.amps(), c.numberPhases()
		if amps <= 0 {
			var lastPhases *int
			amps, lastPhases = s.handler.lastLimit(name, c.ceiling())
			if phases == nil {
				phases = lastPhases
			}
		}
		return s.setLimitOn(ctx, id, connector, amps, phases)

	default:
		return fmt.Errorf("ocpp: unknown action %q for %s", c.Action, name)
	}
}

// ceiling is the highest per-phase current this command permits.
func (c command) ceiling() float64 {
	if c.MaxAmpsPerPhase > 0 {
		return c.MaxAmpsPerPhase
	}
	return defaultMaxAmps
}

// amps converts the requested site power into a per-phase current limit.
//
// Below the IEC minimum the result is zero rather than the minimum: when the
// allocator has less than 6 A of headroom to give, rounding up would draw
// current the site fuse was not asked to carry. Refusing to charge is the safe
// direction of error.
func (c command) amps() float64 {
	if c.PowerW <= 0 {
		return 0
	}

	voltage := c.Voltage
	if voltage <= 0 {
		voltage = defaultVoltage
	}
	phases := c.SitePhases
	if phases <= 0 {
		phases = defaultPhases
	}
	if c.PhaseMode == "1p" {
		phases = 1
	}

	amps := c.PowerW / (voltage * float64(phases))
	if ceiling := c.ceiling(); amps > ceiling {
		amps = ceiling
	}
	if amps < minChargeAmps {
		return 0
	}
	return amps
}

// numberPhases is what to declare in the schedule period, or nil to let the
// charger decide. Only a pinned single-phase command is worth stating.
func (c command) numberPhases() *int {
	if c.PhaseMode == "1p" {
		n := 1
		return &n
	}
	return nil
}

// setLimitOn installs a default profile capping the per-phase current, and
// blocks until the charger confirms it, the context ends, or the command
// times out. Connector 0 is the whole charger; any other is one outlet a
// loadpoint names on its own.
func (s *Server) setLimitOn(ctx context.Context, id string, connector int, amps float64, numberPhases *int) error {
	if amps < 0 {
		amps = 0
	}
	// OCPP allows one decimal in a limit. Round down, never above what the
	// site allocated.
	amps = math.Floor(amps*10) / 10

	alias, err := s.sockets.currentID(id)
	if err != nil {
		return err
	}
	target := chargerProfile(allConnectors)
	if connector > 0 {
		target = outletProfile(connector)
	}
	r, err := s.attemptLimit(ctx, id, alias, amps, numberPhases, target)
	if err != nil {
		return err
	}
	// A charger that answers Rejected to a charge-point-wide profile usually
	// reads OCPP 1.6 as allowing connector 0 for ChargePointMaxProfile alone.
	// The specification does permit a TxDefaultProfile there — it is how a
	// profile is applied to every connector — but a charger that disagrees
	// otherwise accepts no limit at all, which is a charger FTW meters and
	// cannot steer. Retrying on the first connector costs one message and
	// covers the single-socket units this matters for. An outlet's own
	// profile already names its connector, so it has nothing to retry on.
	if connector == 0 && r.answered && !r.accepted {
		level, held := s.limitLogs.level("refused:"+id, string(r.status), time.Now())
		slog.Log(ctx, level, "ocpp: charger refused a charge-point-wide profile, retrying on connector 1",
			"charger", id, "status", r.status, "repeats", held)
		retry, retryErr := s.attemptLimit(ctx, id, alias, amps, numberPhases, chargerProfile(firstConnector))
		if retryErr != nil {
			return retryErr
		}
		r = retry
	}

	if r.err != nil {
		return fmt.Errorf("ocpp: %s rejected charging profile: %w", id, r.err)
	}
	if !r.answered {
		return fmt.Errorf("ocpp: %s returned no charging profile confirmation", id)
	}
	if !r.accepted {
		return fmt.Errorf("ocpp: %s answered %s to charging profile", id, r.status)
	}
	// Only a real charging rate is worth remembering. Recording the zero
	// from a pause would erase the rate a later resume is supposed to
	// restore, and the charger would come back at the fallback ceiling
	// instead of where it left off.
	_, err = boundCall(s.sockets, alias, func(id string) (bool, error) {
		if amps > 0 {
			s.handler.setLastAmps(id, connector, amps, numberPhases)
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	// A new limit every tick is normal while a car follows solar. A pause or
	// a resume is logged when it happens; the amps at least every
	// repeatLogEvery.
	level, held := s.limitLogs.level(fmt.Sprintf("applied:%s:%d", id, connector), fmt.Sprint(amps > 0), time.Now())
	slog.Log(ctx, level, "ocpp: charging limit applied", "charger", id, "connector", connector, "amps", amps, "repeats", held)
	return nil
}

// attemptLimit sends one charging profile and waits for the charger's answer.
//
// The returned profileResult carries the charger's verdict, including a
// refusal; the error is reserved for the cases where no verdict exists —
// transport failure, cancellation, silence.
func (s *Server) attemptLimit(ctx context.Context, id, alias string, amps float64, numberPhases *int, target profileTarget) (profileResult, error) {
	timeout := time.NewTimer(commandTimeout)
	defer timeout.Stop()

	// One profile per charger at a time, from submission until the library
	// answers it. The library keeps every queued request and sends them in
	// order, so without this a stalled request pump collects one obsolete
	// limit per control tick and replays them all once it clears, each a
	// round trip ahead of the current one: a fuse cut would wait behind them.
	// A command that cannot get the slot before its deadline is unconfirmed,
	// as one whose answer did not arrive in time.
	slot := s.profileSlot(id)
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return profileResult{}, fmt.Errorf("ocpp: earlier charging profile for %s still unanswered: %w", id, ctx.Err())
	case <-timeout.C:
		return profileResult{}, fmt.Errorf("ocpp: earlier charging profile for %s still unanswered after %s", id, commandTimeout)
	}
	var once sync.Once
	release := func() { once.Do(func() { <-slot }) }
	if err := ctx.Err(); err != nil {
		release()
		return profileResult{}, fmt.Errorf("ocpp: charging profile for %s cancelled: %w", id, err)
	}

	// Buffered: the library's callback must never block if we have already
	// stopped waiting. The library calls back once for every request it
	// queued, on the answer, its own timeout or a disconnect.
	done := make(chan profileResult, 1)
	answer := func(r profileResult) {
		release()
		done <- r
	}

	// The two versions describe the same intent with different types, so the
	// request is built per dialect and the outcome normalised back. The
	// library's send blocks while its request pump is stalled, so it runs on
	// its own goroutine and the wait below still ends on ctx. The slot keeps
	// this to one goroutine per charger.
	version, _ := s.handler.Version(id)
	sent := make(chan error, 1)
	go func() {
		var err error
		if version == Version201 {
			err = s.sendProfileV201(alias, amps, numberPhases, target, answer)
		} else {
			err = s.sendProfileV16(alias, amps, numberPhases, target, answer)
		}
		if err != nil {
			// Not queued, so no answer will come.
			release()
		}
		sent <- err
	}()

	for {
		select {
		case err := <-sent:
			if err != nil {
				return profileResult{}, fmt.Errorf("ocpp: send charging profile to %s: %w", id, err)
			}
			sent = nil
		case r := <-done:
			return r, nil
		case <-ctx.Done():
			return profileResult{}, fmt.Errorf("ocpp: charging profile for %s cancelled: %w", id, ctx.Err())
		case <-timeout.C:
			return profileResult{}, fmt.Errorf("ocpp: %s did not confirm charging profile within %s", id, commandTimeout)
		}
	}
}

// profileSlot returns the one-place channel that admits a single charging
// profile to charger id at a time.
func (s *Server) profileSlot(id string) chan struct{} {
	s.profileMu.Lock()
	defer s.profileMu.Unlock()
	if s.profileSlots == nil {
		s.profileSlots = map[string]chan struct{}{}
	}
	slot, ok := s.profileSlots[id]
	if !ok {
		slot = make(chan struct{}, 1)
		s.profileSlots[id] = slot
	}
	return slot
}

// profileResult is a version-neutral answer to a charging profile request, so
// the waiting code above does not need to know which dialect produced it.
type profileResult struct {
	answered bool
	accepted bool
	status   string
	err      error
}

// sendProfileV16 issues the limit as an OCPP 1.6 TxDefaultProfile.
func (s *Server) sendProfileV16(id string, amps float64, numberPhases *int, target profileTarget, answer func(profileResult)) error {
	period := types.NewChargingSchedulePeriod(scheduleStartS, amps)
	// Declared only when the loadpoint pinned single-phase charging. Left
	// unset otherwise so a charger that can switch phases keeps deciding.
	period.NumberPhases = numberPhases
	schedule := types.NewChargingSchedule(types.ChargingRateUnitAmperes, period)
	profile := types.NewChargingProfile(
		target.profileID,
		target.stackLevel,
		types.ChargingProfilePurposeTxDefaultProfile,
		profileKind16,
		schedule,
	)

	return s.cs.SetChargingProfile(id, func(conf *smartcharging.SetChargingProfileConfirmation, err error) {
		r := profileResult{err: err}
		if conf != nil {
			r.answered = true
			r.status = string(conf.Status)
			r.accepted = conf.Status == smartcharging.ChargingProfileStatusAccepted
		}
		answer(r)
	}, target.connector, profile)
}

// sendProfileV201 issues the same limit as an OCPP 2.0.1 TxDefaultProfile.
//
// 2.0.1 carries a list of schedules rather than one, and each schedule needs
// its own id; a single-entry list with a stable id keeps the meaning identical
// to the 1.6 request.
func (s *Server) sendProfileV201(id string, amps float64, numberPhases *int, target profileTarget, answer func(profileResult)) error {
	if s.csms == nil {
		return fmt.Errorf("ocpp: %s speaks %s but no %s listener is configured", id, Version201, Version201)
	}

	period := types201.NewChargingSchedulePeriod(scheduleStartS, amps)
	period.NumberPhases = numberPhases
	schedule := types201.NewChargingSchedule(target.scheduleID, types201.ChargingRateUnitAmperes, period)
	profile := types201.NewChargingProfile(
		target.profileID,
		target.stackLevel,
		types201.ChargingProfilePurposeTxDefaultProfile,
		profileKind201,
		[]types201.ChargingSchedule{*schedule},
	)

	return s.csms.SetChargingProfile(id, func(conf *smartcharging201.SetChargingProfileResponse, err error) {
		r := profileResult{err: err}
		if conf != nil {
			r.answered = true
			r.status = string(conf.Status)
			r.accepted = conf.Status == smartcharging201.ChargingProfileStatusAccepted
		}
		answer(r)
	}, target.connector, profile)
}

// IsOnline reports whether a charge point currently holds a WebSocket session.
//
// This is deliberately not the same as having a vehicle plugged in. A default
// charging profile is exactly the thing you set on an idle charger, so control
// gates on the session being live, not on the connector being occupied. An
// outlet address is online when its charger is.
func (h *Handler) IsOnline(name string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	id, _ := h.resolveLocked(name)
	s, ok := h.chargers[id]
	return ok && s.online
}

// resolve maps a loadpoint name to its charger and connector; see
// resolveLocked.
func (h *Handler) resolve(name string) (string, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.resolveLocked(name)
}

// LastAmps returns the last limit granted to a charger or one of its outlets,
// or fallback if none has been set yet.
func (h *Handler) LastAmps(name string, fallback float64) float64 {
	amps, _ := h.lastLimit(name, fallback)
	return amps
}

// lastLimit is the last accepted rate and the phases it named (nil for
// none). The fallback names no phases.
func (h *Handler) lastLimit(name string, fallback float64) (float64, *int) {
	if h == nil {
		return fallback, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	id, n := h.resolveLocked(name)
	s, ok := h.chargers[id]
	if !ok {
		return fallback, nil
	}
	amps, phases := s.lastAmps, s.lastPhases
	if n > 0 {
		amps, phases = 0, 0
		if o := s.outlets[n]; o != nil {
			amps, phases = o.lastAmps, o.lastPhases
		}
	}
	if amps <= 0 {
		return fallback, nil
	}
	if phases <= 0 {
		return amps, nil
	}
	return amps, &phases
}

// setLastAmps records an accepted limit, and the phases it named, so a
// later resume can restore it.
// Connector 0 is the charger-wide limit.
func (h *Handler) setLastAmps(id string, connector int, amps float64, numberPhases *int) {
	if h == nil {
		return
	}
	phases := 0
	if numberPhases != nil {
		phases = *numberPhases
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.chargers[id]
	if !ok {
		return
	}
	if connector > 0 {
		o := s.outletLocked(connector)
		o.lastAmps, o.lastPhases = amps, phases
		return
	}
	s.lastAmps, s.lastPhases = amps, phases
}
