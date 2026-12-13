package appproto

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/protocol"
)

// SiteControls is how the command lane reaches the batteries, the solar, the
// site's limits and the controls a driver declares. Behind each call sits
// the code the box page's own route runs, so there is one way to the
// hardware from either door.
//
// What the box will not do comes back as a *ControlRefusal; any other error
// is the box failing at it.
type SiteControls interface {
	// Targets are the devices op may name, or every device with its ops when
	// op is empty.
	Targets(op string) []ControlTarget

	BatteryHold(now time.Time) (control.BatteryManualHold, bool)
	// HoldBattery sets the hold. An agent's never replaces someone else's,
	// and sells nothing while the owner has not allowed it.
	HoldBattery(h control.BatteryManualHold, now time.Time) error
	// ClearBatteryHold ends the hold; for an agent only its own.
	ClearBatteryHold(setBy string, now time.Time) error

	SolarHold(now time.Time) (control.PVManualHold, bool)
	HoldSolar(h control.PVManualHold, now time.Time) error
	ClearSolarHold(setBy string, now time.Time) error

	// The rest wait for an owner when an agent asks. Each checks what it is
	// asked now and returns what carries it out, so the box never asks an
	// owner to approve something that cannot run.
	PrepareLimits(l SiteLimits) (func(context.Context) error, error)
	PrepareDriverControl(driver, control string, value any, hold time.Duration) (func(context.Context) error, error)
	PrepareDriverRelease(driver string) (func(context.Context) error, error)
	PrepareSelfTest(battery string) (func(context.Context) error, error)
}

// ControlTarget is one device an op may name, by the driver's name.
type ControlTarget struct {
	Driver string
	Takes  []string
	// Controls are what driver.control can set on it.
	Controls []protocol.DriverControl
	// State and AgeMs are its freshness, as the source table grades it.
	State SourceState
	AgeMs int64
}

// SiteLimits are the limits site.limits.set changes; nil leaves one alone.
type SiteLimits struct {
	ImportCeilingW *float64
	PeakLimitW     *float64
	GridTargetW    *float64
}

// ControlRefusal is what the box will not do, and why.
type ControlRefusal struct {
	// Code is the protocol's error code.
	Code string
	// Reason is one word an agent may read; Arg the argument at fault.
	Reason string
	Arg    string
	// Max is the most the argument may be, when that is what was wrong.
	Max float64
	// Msg and Status are the box page's answer. Msg may name a device, so
	// it never goes on the wire.
	Msg    string
	Status int
}

func (r *ControlRefusal) Error() string { return r.Msg }

// Reasons a control op is refused for.
const (
	// ReasonHold and ReasonBoost are someone else's hold or battery boost,
	// which an agent never touches.
	ReasonHold  = "hold"
	ReasonBoost = "boost"
	// ReasonSiteSafety is a site meter with no fresh reading: the box steers
	// nothing then. A battery boost stops with the same word.
	ReasonSiteSafety = string(loadpoint.BatteryBoostStoppedSiteSafety)
)

// controlError is err from SiteControls as this wire carries it. The log
// keeps the words, which may name a device.
func (h *Handler) controlError(op string, err error) *ErrorBody {
	h.log.Warn("control refused", "op", op, "err", err)
	var r *ControlRefusal
	if !errors.As(err, &r) {
		return &ErrorBody{Code: ErrUnavailable, Retryable: ErrorRetryable[ErrUnavailable],
			Args: map[string]any{"op": op, "reason": "failed"}}
	}
	if r.Arg != "" {
		bad := badArg(op, r.Arg, nil)
		if r.Max > 0 {
			bad.Args["max"] = r.Max
		}
		return bad
	}
	return &ErrorBody{Code: r.Code, Retryable: ErrorRetryable[r.Code], Args: map[string]any{"op": op, "reason": r.Reason}}
}

func noSiteControls(op string) *ErrorBody {
	return &ErrorBody{Code: ErrUnavailable, Retryable: ErrorRetryable[ErrUnavailable],
		Args: map[string]any{"op": op, "subsystem": "controls"}}
}

// target finds the device op names as id, which is the driver's own name by
// now: an agent's opaque id is resolved before this (agentArg).
func (h *Handler) target(op string, args map[string]any) (ControlTarget, *ErrorBody) {
	id, _ := args["id"].(string)
	for _, t := range h.cfg.SiteControls.Targets(op) {
		if t.Driver == id {
			return t, nil
		}
	}
	return ControlTarget{}, badArg(op, "id", id)
}

// resolveSource finds the device behind an agent's opaque id, among those op
// may name.
func (h *Handler) resolveSource(op, agentID string) (string, bool) {
	if h.cfg.SiteControls == nil {
		return "", false
	}
	for _, t := range h.cfg.SiteControls.Targets(op) {
		if h.srcID(t.Driver) == agentID {
			return t.Driver, true
		}
	}
	return "", false
}

// holdEnd is how long a battery or solar hold lasts: hold_s, 1 to 1800.
func holdEnd(op string, args map[string]any) (time.Duration, *ErrorBody) {
	s, ok := argInt(args, "hold_s")
	if !ok || s < 1 || s > int64(protocol.HoldSMax) {
		return 0, badArg(op, "hold_s", args["hold_s"])
	}
	return time.Duration(s) * time.Second, nil
}

// watts is a required power of zero or more.
func watts(op string, args map[string]any, key string) (float64, *ErrorBody) {
	w, ok := argNum(args, key)
	if !ok || w < 0 {
		return 0, badArg(op, key, args[key])
	}
	return w, nil
}

// batteryHold charges, discharges or pauses every battery the box steers, or
// the one id names, for at most 30 minutes.
func (h *Handler) batteryHold(cmd Cmd, uptimeMs int64) error {
	sc := h.cfg.SiteControls
	if sc == nil {
		return h.rejectWith(cmd, noSiteControls(cmd.Op))
	}
	subject := h.cfg.Caller.Subject
	read := func() (float64, bool) {
		held, ok := sc.BatteryHold(h.cfg.Clock.Now())
		return held.PowerW, ok
	}
	if clear, _ := cmd.Args["clear"].(bool); clear {
		return h.endHold(cmd, uptimeMs, func() error { return sc.ClearBatteryHold(subject, h.cfg.Clock.Now()) }, read)
	}
	lasts, bad := holdEnd(cmd.Op, cmd.Args)
	if bad != nil {
		return h.rejectWith(cmd, bad)
	}
	direction, _ := cmd.Args["direction"].(string)
	var powerW float64
	switch direction {
	case "charge", "discharge":
		if powerW, bad = watts(cmd.Op, cmd.Args, "power_w"); bad != nil {
			return h.rejectWith(cmd, bad)
		}
		if direction == "discharge" {
			powerW = -powerW
		}
	case "idle":
	default:
		return h.rejectArg(cmd, "direction", cmd.Args["direction"])
	}
	hold := control.BatteryManualHold{PowerW: powerW, SetBy: subject}
	if bad := h.holdTarget(cmd, &hold.Driver); bad != nil {
		return h.rejectWith(cmd, bad)
	}
	return h.setHold(cmd, uptimeMs, func() error {
		now := h.cfg.Clock.Now()
		hold.ExpiresAt = now.Add(lasts)
		return sc.HoldBattery(hold, now)
	}, read, powerW)
}

// pvHold keeps the solar at or under a limit for at most 30 minutes.
func (h *Handler) pvHold(cmd Cmd, uptimeMs int64) error {
	sc := h.cfg.SiteControls
	if sc == nil {
		return h.rejectWith(cmd, noSiteControls(cmd.Op))
	}
	subject := h.cfg.Caller.Subject
	read := func() (float64, bool) {
		held, ok := sc.SolarHold(h.cfg.Clock.Now())
		return held.LimitW, ok
	}
	if clear, _ := cmd.Args["clear"].(bool); clear {
		return h.endHold(cmd, uptimeMs, func() error { return sc.ClearSolarHold(subject, h.cfg.Clock.Now()) }, read)
	}
	lasts, bad := holdEnd(cmd.Op, cmd.Args)
	if bad != nil {
		return h.rejectWith(cmd, bad)
	}
	limitW, bad := watts(cmd.Op, cmd.Args, "limit_w")
	if bad != nil {
		return h.rejectWith(cmd, bad)
	}
	hold := control.PVManualHold{LimitW: limitW, SetBy: subject, LowerOnly: true}
	if bad := h.holdTarget(cmd, &hold.Driver); bad != nil {
		return h.rejectWith(cmd, bad)
	}
	return h.setHold(cmd, uptimeMs, func() error {
		now := h.cfg.Clock.Now()
		hold.ExpiresAt = now.Add(lasts)
		return sc.HoldSolar(hold, now)
	}, read, limitW)
}

// holdTarget writes the driver cmd names to driver, or leaves it empty for
// all of them. A box with nothing the op can act on says so.
func (h *Handler) holdTarget(cmd Cmd, driver *string) *ErrorBody {
	if _, named := cmd.Args["id"]; named {
		t, bad := h.target(cmd.Op, cmd.Args)
		*driver = t.Driver
		return bad
	}
	if len(h.cfg.SiteControls.Targets(cmd.Op)) == 0 {
		return &ErrorBody{Code: ErrUnavailable, Retryable: ErrorRetryable[ErrUnavailable],
			Args: map[string]any{"op": cmd.Op, "reason": "no_device"}}
	}
	return nil
}

// setHold takes cmd, sets the hold and reports what the box then holds.
func (h *Handler) setHold(cmd Cmd, uptimeMs int64, set func() error, read func() (float64, bool), wantW float64) error {
	if took, err := h.acceptCmd(cmd, uptimeMs); !took || err != nil {
		return err
	}
	if err := set(); err != nil {
		return h.settleAndReport(cmd.CmdID, CmdResult{CmdID: cmd.CmdID, State: CmdRejected, Error: h.controlError(cmd.Op, err)})
	}
	res := CmdResult{CmdID: cmd.CmdID, State: CmdUnconfirmed}
	if w, held := read(); held {
		res.State = CmdApplied
		if w != wantW {
			res.State = CmdSuperseded
		}
		res.Observed = &Observed{Value: w, Src: ObservedSrcCore, UptimeMs: h.cfg.Clock.UptimeMs()}
	}
	return h.settleAndReport(cmd.CmdID, res)
}

// endHold takes cmd, ends the hold and reports whether one still stands.
func (h *Handler) endHold(cmd Cmd, uptimeMs int64, end func() error, read func() (float64, bool)) error {
	if took, err := h.acceptCmd(cmd, uptimeMs); !took || err != nil {
		return err
	}
	if err := end(); err != nil {
		return h.settleAndReport(cmd.CmdID, CmdResult{CmdID: cmd.CmdID, State: CmdRejected, Error: h.controlError(cmd.Op, err)})
	}
	res := CmdResult{CmdID: cmd.CmdID, State: CmdApplied}
	w, held := read()
	if held {
		res.State = CmdSuperseded
	}
	res.Observed = &Observed{Value: w, Src: ObservedSrcCore, UptimeMs: h.cfg.Clock.UptimeMs()}
	return h.settleAndReport(cmd.CmdID, res)
}

// prepareControl checks the args of an op that an owner approves and returns
// what carries it out.
func (h *Handler) prepareControl(op string, args map[string]any) (func(context.Context) error, *ErrorBody) {
	sc := h.cfg.SiteControls
	if sc == nil {
		return nil, noSiteControls(op)
	}
	var run func(context.Context) error
	var err error
	switch op {
	case OpSiteLimitsSet:
		var l SiteLimits
		for key, to := range map[string]**float64{
			"import_ceiling_w": &l.ImportCeilingW, "peak_limit_w": &l.PeakLimitW, "grid_target_w": &l.GridTargetW,
		} {
			if _, set := args[key]; !set {
				continue
			}
			w, ok := argNum(args, key)
			if !ok {
				return nil, badArg(op, key, args[key])
			}
			*to = &w
		}
		if l == (SiteLimits{}) {
			return nil, badArg(op, "import_ceiling_w", nil)
		}
		run, err = sc.PrepareLimits(l)
	case OpBatterySelfTestStart:
		t, bad := h.target(op, args)
		if bad != nil {
			return nil, bad
		}
		run, err = sc.PrepareSelfTest(t.Driver)
	case OpDriverControl:
		t, bad := h.target(op, args)
		if bad != nil {
			return nil, bad
		}
		if release, _ := args["release"].(bool); release {
			// The owner reads every arg, so none may stand that does nothing.
			for _, unused := range []string{"control", "value", "hold_s"} {
				if v, sent := args[unused]; sent {
					return nil, badArg(op, unused, v)
				}
			}
			run, err = sc.PrepareDriverRelease(t.Driver)
			break
		}
		id, _ := args["control"].(string)
		c, declared := declaredControl(t, id)
		if !declared {
			return nil, badArg(op, "control", id)
		}
		if !controlTakes(c, args["value"]) {
			return nil, badArg(op, "value", args["value"])
		}
		s, ok := argInt(args, "hold_s")
		if !ok || s < 60 || s > 24*60*60 {
			return nil, badArg(op, "hold_s", args["hold_s"])
		}
		run, err = sc.PrepareDriverControl(t.Driver, id, args["value"], time.Duration(s)*time.Second)
	default:
		return nil, badArg(op, "op", op)
	}
	if err != nil {
		return nil, h.controlError(op, err)
	}
	return run, nil
}

// runControl carries out an op an owner approves: an agent's, or their own.
func (h *Handler) runControl(cmd Cmd, uptimeMs int64) error {
	run, bad := h.prepareControl(cmd.Op, cmd.Args)
	if bad != nil {
		return h.rejectWith(cmd, bad)
	}
	if took, err := h.acceptCmd(cmd, uptimeMs); !took || err != nil {
		return err
	}
	res := CmdResult{CmdID: cmd.CmdID, State: CmdApplied}
	if err := run(h.ctx); err != nil {
		res.State = CmdRejected
		res.Error = h.controlError(cmd.Op, err)
	}
	return h.settleAndReport(cmd.CmdID, res)
}

func declaredControl(t ControlTarget, id string) (protocol.DriverControl, bool) {
	i := slices.IndexFunc(t.Controls, func(c protocol.DriverControl) bool { return c.ID == id })
	if i < 0 {
		return protocol.DriverControl{}, false
	}
	return t.Controls[i], true
}

// controlTakes reports whether a control takes value as it stands. The box
// page clips a number to the declared range; a command is refused instead,
// so what an owner approved is what the device gets.
func controlTakes(c protocol.DriverControl, value any) bool {
	switch c.Type {
	case "number":
		n, ok := argNum(map[string]any{"v": value}, "v")
		if !ok || (c.Min != nil && n < *c.Min) || (c.Max != nil && n > *c.Max) {
			return false
		}
		if c.Step != nil && *c.Step > 0 {
			from := 0.0
			if c.Min != nil {
				from = *c.Min
			}
			steps := (n - from) / *c.Step
			return math.Abs(steps-math.Round(steps)) < 1e-6
		}
		return true
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "string":
		s, ok := value.(string)
		return ok && (len(c.Options) == 0 || slices.Contains(c.Options, s))
	}
	return false
}

// controlArgNames names a device op's args for an owner: the device by its
// driver's name, the control by its label and the value with its unit.
func (h *Handler) controlArgNames(op string, args map[string]any) map[string]string {
	id, _ := args["id"].(string)
	if h.cfg.SiteControls == nil || id == "" {
		return nil
	}
	t, bad := h.target(op, args)
	if bad != nil {
		return nil
	}
	out := map[string]string{"id": t.Driver}
	name, _ := args["control"].(string)
	c, ok := declaredControl(t, name)
	if !ok {
		return out
	}
	if c.Label != "" {
		out["control"] = c.Label
	}
	if n, ok := argNum(args, "value"); ok && c.Unit != "" {
		out["value"] = strconv.FormatFloat(n, 'f', -1, 64) + " " + c.Unit
	}
	return out
}

// agentHold is a hold as the rules for agents see it: who set the one in
// place, the arg that ends it by itself, the arg that stops it, and what a
// refusal calls it. ok is false for an op that sets no hold.
type agentHold struct {
	target    string
	setBy     string
	held      bool
	end, stop string
	reason    string
}

func (h *Handler) agentHold(cmd Cmd) (agentHold, bool) {
	now := h.cfg.Clock.Now()
	id, _ := cmd.Args["id"].(string)
	out := agentHold{end: "hold_s", stop: "clear", reason: ReasonHold}
	switch cmd.Op {
	case OpLoadpointHold:
		out.target = id
		if h.cfg.Loadpoints != nil && id != "" {
			held, ok := h.cfg.Loadpoints.ObservedHold(id, now)
			out.setBy, out.held = held.SetBy, ok
		}
	case OpLoadpointBoost:
		out.target, out.end, out.stop, out.reason = id, "duration_s", "cancel", ReasonBoost
		if h.cfg.Loadpoints != nil && id != "" {
			b := h.cfg.Loadpoints.ObservedBoost(id, now)
			out.setBy, out.held = b.SetBy, b.Active
		}
	case OpBatteryHold:
		// One hold for the site, whichever battery it names.
		if h.cfg.SiteControls != nil {
			held, ok := h.cfg.SiteControls.BatteryHold(now)
			out.setBy, out.held = held.SetBy, ok
		}
	case OpPVHold:
		if h.cfg.SiteControls != nil {
			held, ok := h.cfg.SiteControls.SolarHold(now)
			out.setBy, out.held = held.SetBy, ok
		}
	default:
		return agentHold{}, false
	}
	return out, true
}

// stopsHold reports whether a command ends a hold rather than sets one.
func (h *Handler) stopsHold(op string, args map[string]any) bool {
	hold, ok := h.agentHold(Cmd{Op: op, Args: args})
	stop, _ := args[hold.stop].(bool)
	return ok && stop
}

// EndAgentHolds ends every hold and battery boost an agent set, by its
// subject, and names what it ended. Either port may be nil.
func EndAgentHolds(lp Loadpoints, sc SiteControls, subject string, now time.Time) []string {
	var ended []string
	if lp != nil {
		for _, r := range lp.Readings() {
			if lp.ClearHoldIfOwn(r.ID, subject, now) {
				ended = append(ended, OpLoadpointHold)
			}
			if lp.CancelBoostIfOwn(r.ID, subject, now) {
				ended = append(ended, OpLoadpointBoost)
			}
		}
	}
	if sc != nil {
		if held, ok := sc.BatteryHold(now); ok && held.SetBy == subject && sc.ClearBatteryHold(subject, now) == nil {
			ended = append(ended, OpBatteryHold)
		}
		if held, ok := sc.SolarHold(now); ok && held.SetBy == subject && sc.ClearSolarHold(subject, now) == nil {
			ended = append(ended, OpPVHold)
		}
	}
	return ended
}

// Narrowed reports whether a changed grant holds less than the one before
// for what an agent does at once: the box then ends the agent's holds, since
// one set under the old grant may be more than the new one allows.
func Narrowed(before, after protocol.AgentRow) bool {
	if slices.Contains(before.Scopes, protocol.ScopeDispatchHold) && !slices.Contains(after.Scopes, protocol.ScopeDispatchHold) {
		return true
	}
	for _, op := range before.Ops {
		if protocol.RegistryAgentOps[op] == protocol.ScopeDispatchHold && !slices.Contains(after.Ops, op) {
			return true
		}
	}
	return after.Caps.HoldS < before.Caps.HoldS || after.Caps.MaxW < before.Caps.MaxW
}

// boostHeld reports whether err is another caller's live battery boost.
func boostHeld(err error) bool { return errors.Is(err, loadpoint.ErrBatteryBoostHeld) }
