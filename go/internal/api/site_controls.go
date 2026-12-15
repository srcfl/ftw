package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/drivercontrol"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/protocol"
)

// What the box page and a session both do with the batteries, the solar, the
// site's limits and a driver's controls (appproto.SiteControls). The page's
// routes answer from the same calls, so neither door has rules of its own.

var _ appproto.SiteControls = (*Server)(nil)

// notReady refuses what the box cannot do now; reason is a word an agent may
// read, msg the page's sentence.
func notReady(status int, reason, msg string) *appproto.ControlRefusal {
	return &appproto.ControlRefusal{Code: protocol.ErrUnavailable, Reason: reason, Msg: msg, Status: status}
}

// othersHold refuses an agent that met what someone else set.
func othersHold(reason string) *appproto.ControlRefusal {
	return &appproto.ControlRefusal{Code: protocol.ErrNeedsOwner, Reason: reason, Msg: "someone else set this " + reason, Status: http.StatusConflict}
}

var noControlState = notReady(http.StatusServiceUnavailable, "starting", "control state not available")

// writeControlRefusal answers a page's request the box would not carry out.
func writeControlRefusal(w http.ResponseWriter, err error) {
	var r *appproto.ControlRefusal
	if errors.As(err, &r) && r.Status != 0 {
		writeJSON(w, r.Status, map[string]string{"error": r.Msg})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

func (s *Server) controllableBattery(name string) bool {
	if s.deps.CapMu == nil || s.deps.Capacities == nil {
		return false
	}
	s.deps.CapMu.RLock()
	defer s.deps.CapMu.RUnlock()
	_, ok := s.deps.Capacities[name]
	return ok
}

func (s *Server) limitableSolar(name string) bool {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return false
	}
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	return s.deps.Ctrl.SupportsPVCurtail[name]
}

func (s *Server) selfTuneActive() bool {
	return s.deps.SelfTune != nil && s.deps.SelfTune.Status().Active
}

// Targets are the configured devices op may name, or with op empty every
// device that takes any.
func (s *Server) Targets(op string) []appproto.ControlTarget {
	if s.deps.Cfg == nil || s.deps.CfgMu == nil {
		return nil
	}
	s.deps.CfgMu.RLock()
	configured := append([]config.Driver(nil), s.deps.Cfg.Drivers...)
	observeOnly := config.ObserveOnlyDriverSet(s.deps.Cfg)
	stale := statusStaleAfter(s.deps.Cfg)
	s.deps.CfgMu.RUnlock()

	wants := func(ops ...string) bool {
		if op == "" {
			return true
		}
		for _, o := range ops {
			if o == op {
				return true
			}
		}
		return false
	}
	var out []appproto.ControlTarget
	now := time.Now()
	for _, d := range configured {
		if d.Disabled || observeOnly[d.Name] {
			continue
		}
		t := appproto.ControlTarget{Driver: d.Name, AgeMs: -1}
		if wants(appproto.OpBatteryHold, appproto.OpBatterySelfTestStart) && s.controllableBattery(d.Name) {
			t.Takes = append(t.Takes, appproto.OpBatteryHold, appproto.OpBatterySelfTestStart)
		}
		if wants(appproto.OpPVHold) && s.limitableSolar(d.Name) {
			t.Takes = append(t.Takes, appproto.OpPVHold)
		}
		// The declaration is read from the driver's file, so only for an op
		// that needs it.
		if wants(appproto.OpDriverControl) {
			for _, c := range s.driverControls(d.Name) {
				t.Controls = append(t.Controls, protocol.DriverControl{ID: c.ID, Label: c.Label, Type: c.Input.Type,
					Min: c.Input.Min, Max: c.Input.Max, Step: c.Input.Step, Unit: c.Input.Unit,
					Default: c.Input.Default, Options: c.Input.Options})
			}
			if len(t.Controls) > 0 {
				t.Takes = append(t.Takes, appproto.OpDriverControl)
			}
		}
		if len(t.Takes) == 0 {
			continue
		}
		if s.deps.Tel != nil {
			h := s.deps.Tel.DriverHealth(d.Name)
			t.State = appproto.DriverSourceState(h, stale, now)
			if h != nil && h.LastSuccess != nil {
				t.AgeMs = max(now.Sub(*h.LastSuccess).Milliseconds(), 0)
			}
		}
		out = append(out, t)
	}
	return out
}

// ---- battery hold ----

func (s *Server) BatteryHold(now time.Time) (control.BatteryManualHold, bool) {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return control.BatteryManualHold{}, false
	}
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	return s.deps.Ctrl.GetBatteryManualHold(now)
}

// HoldBattery installs a battery hold. A named battery is bound to its
// current hardware identity. The owner goes before an assistant: an agent's
// hold is refused while someone else's hold or battery boost is live, and
// sells nothing while the owner has not allowed the battery to sell.
func (s *Server) HoldBattery(h control.BatteryManualHold, now time.Time) error {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return noControlState
	}
	if h.Driver != "" {
		id, err := s.resolveBatteryManualHoldTarget(h.Driver)
		if err != nil {
			return err
		}
		h.DeviceID = id
	}
	agent := apiauth.AgentSubject(h.SetBy)
	if agent {
		// The control loop ends a hold while it may not steer, so a hold
		// taken now would be gone at the next tick.
		if s.deps.SiteDispatchBlocked != nil {
			if why := s.deps.SiteDispatchBlocked(); why == "off_grid" {
				return notReady(http.StatusConflict, why, "the home runs off the grid")
			} else if why != "" {
				return notReady(http.StatusConflict, appproto.ReasonSiteSafety, "FTW may not steer now: "+why)
			}
		}
		if s.selfTuneActive() {
			return notReady(http.StatusConflict, "self_test", "a battery self-test is running")
		}
		if s.othersBoost(h.SetBy, now) {
			return othersHold(appproto.ReasonBoost)
		}
	}
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	if !agent {
		s.deps.Ctrl.SetBatteryManualHold(h)
		return nil
	}
	// Read under the lock applyPlannerPrefsLocked takes after it stores the
	// preference, so a hold set beside that change still keeps to it.
	h.HouseOnly = !s.batteryMaySell()
	if !s.deps.Ctrl.SetBatteryManualHoldIfOwn(h, now) {
		return othersHold(appproto.ReasonHold)
	}
	return nil
}

func (s *Server) ClearBatteryHold(setBy string, now time.Time) error {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return noControlState
	}
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	if !apiauth.AgentSubject(setBy) {
		s.deps.Ctrl.ClearBatteryManualHold()
		return nil
	}
	if !s.deps.Ctrl.ClearBatteryManualHoldIfOwn(setBy, now) {
		return othersHold(appproto.ReasonHold)
	}
	return nil
}

// batteryMaySell is the owner's word that the battery may sell. Not asked or
// not known is no.
func (s *Server) batteryMaySell() bool {
	if s.deps.PlannerPrefs == nil {
		return false
	}
	_, export, _ := s.deps.PlannerPrefs.Get()
	return export == config.BatteryExportAllowed
}

// othersBoost reports whether someone other than setBy has the battery help
// a car now.
func (s *Server) othersBoost(setBy string, now time.Time) bool {
	if s.deps.Loadpoints == nil || s.deps.LoadpointCtrl == nil {
		return false
	}
	for _, lp := range s.deps.Loadpoints.States() {
		if lease, status := s.deps.LoadpointCtrl.BatteryBoost(lp.ID, now); status.Active && lease.SetBy != setBy {
			return true
		}
	}
	return false
}

// ---- solar hold ----

func (s *Server) SolarHold(now time.Time) (control.PVManualHold, bool) {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return control.PVManualHold{}, false
	}
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	return s.deps.Ctrl.GetPVManualHold(now)
}

func (s *Server) HoldSolar(h control.PVManualHold, now time.Time) error {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return noControlState
	}
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	if !apiauth.AgentSubject(h.SetBy) {
		s.deps.Ctrl.SetPVManualHold(h)
		return nil
	}
	if !s.deps.Ctrl.SetPVManualHoldIfOwn(h, now) {
		return othersHold(appproto.ReasonHold)
	}
	return nil
}

func (s *Server) ClearSolarHold(setBy string, now time.Time) error {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return noControlState
	}
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	if !apiauth.AgentSubject(setBy) {
		s.deps.Ctrl.ClearPVManualHold()
		return nil
	}
	if !s.deps.Ctrl.ClearPVManualHoldIfOwn(setBy, now) {
		return othersHold(appproto.ReasonHold)
	}
	return nil
}

// ---- limits ----

// PrepareLimits checks limits a session asks for against the fuse, and the
// grid target against the plan, which sets its own while it runs.
func (s *Server) PrepareLimits(l appproto.SiteLimits) (func(context.Context) error, error) {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return nil, noControlState
	}
	s.deps.CtrlMu.Lock()
	ceilingW, _ := s.deps.Ctrl.PeakLimitIsDead()
	planning := s.deps.Ctrl.Mode.IsPlannerMode()
	s.deps.CtrlMu.Unlock()
	over := func(arg string) error {
		return &appproto.ControlRefusal{Code: protocol.ErrUnknownOp, Arg: arg, Max: ceilingW,
			Msg: arg + " is outside what the main fuse allows", Status: http.StatusBadRequest}
	}
	for arg, w := range map[string]*float64{"import_ceiling_w": l.ImportCeilingW, "peak_limit_w": l.PeakLimitW} {
		if w != nil && (*w < 0 || (ceilingW > 0 && *w > ceilingW)) {
			return nil, over(arg)
		}
	}
	if l.GridTargetW != nil {
		if ceilingW > 0 && math.Abs(*l.GridTargetW) > ceilingW {
			return nil, over("grid_target_w")
		}
		if planning {
			return nil, &appproto.ControlRefusal{Code: protocol.ErrPrecondition, Reason: "planner_mode",
				Msg: "the plan sets the grid target while it runs", Status: http.StatusConflict}
		}
	}
	return func(context.Context) error { return s.applyLimits(l) }, nil
}

// applyLimits saves and then applies the limits that are set, so the box
// never runs one a restart would undo.
func (s *Server) applyLimits(l appproto.SiteLimits) error {
	if s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return noControlState
	}
	badLimit := func(msg string) error {
		return &appproto.ControlRefusal{Code: protocol.ErrUnknownOp, Msg: msg, Status: http.StatusBadRequest}
	}
	if l.ImportCeilingW != nil && *l.ImportCeilingW < 0 {
		return badLimit("peak_import_ceiling_w must be ≥ 0")
	}
	// One writer at a time, so what is saved is what runs.
	s.limitsMu.Lock()
	defer s.limitsMu.Unlock()
	s.deps.CtrlMu.Lock()
	prevW := s.deps.Ctrl.PeakImportCeilingW
	var err error
	if l.PeakLimitW != nil {
		err = s.deps.Ctrl.CheckPeakLimit(*l.PeakLimitW)
	}
	s.deps.CtrlMu.Unlock()
	if err != nil {
		return badLimit(err.Error())
	}

	format := func(w float64) string { return strconv.FormatFloat(w, 'f', 1, 64) }
	values := map[string]string{}
	if l.ImportCeilingW != nil {
		values["peak_import_ceiling_w"] = format(*l.ImportCeilingW)
		// Switching off keeps the ceiling that was on, so switching back on
		// restores the box's tariff, not a value a browser kept (#1674).
		lastW := *l.ImportCeilingW
		if lastW == 0 {
			lastW = prevW
		}
		if lastW > 0 {
			values[peakImportCeilingLastKey] = format(lastW)
		}
	}
	if l.PeakLimitW != nil {
		values["peak_limit_w"] = format(*l.PeakLimitW)
	}
	if l.GridTargetW != nil {
		values["grid_target_w"] = format(*l.GridTargetW)
	}
	if s.deps.State != nil {
		if err := s.deps.State.SaveConfigValues(values); err != nil {
			slog.Warn("failed to persist site limits", "err", err)
			return &appproto.ControlRefusal{Code: protocol.ErrUnavailable, Reason: "not_saved",
				Msg: "save failed: " + err.Error(), Status: http.StatusInternalServerError}
		}
	}
	s.deps.CtrlMu.Lock()
	if l.ImportCeilingW != nil {
		s.deps.Ctrl.PeakImportCeilingW = *l.ImportCeilingW
	}
	if l.PeakLimitW != nil {
		s.deps.Ctrl.PeakLimitW = *l.PeakLimitW
	}
	if l.GridTargetW != nil {
		s.deps.Ctrl.SetGridTarget(*l.GridTargetW)
	}
	s.deps.CtrlMu.Unlock()
	slog.Info("site limits changed", "values", values)
	// The plan spreads each hour's import under the ceiling; a new ceiling
	// changes what the plan may deliver.
	if s.deps.MPC != nil && l.ImportCeilingW != nil && *l.ImportCeilingW != prevW {
		s.deps.MPC.RequestReplan("import_ceiling_changed")
	}
	return nil
}

// ---- driver controls ----

// findControl is a control the configured driver declares, or why it cannot
// be commanded.
func (s *Server) findControl(name, id string) (drivers.CatalogControl, error) {
	if cfg, ok := s.configuredDriver(name); ok && cfg.ObserveOnly {
		return drivers.CatalogControl{}, notReady(http.StatusForbidden, "observe_only", "driver is observe_only and cannot be controlled")
	}
	declared := s.driverControls(name)
	if len(declared) == 0 {
		return drivers.CatalogControl{}, notReady(http.StatusNotFound, "no_controls", "driver declares no controls")
	}
	for _, c := range declared {
		if c.ID == id {
			return c, nil
		}
	}
	return drivers.CatalogControl{}, &appproto.ControlRefusal{Code: protocol.ErrUnknownOp, Arg: "control",
		Msg: "unknown control", Status: http.StatusBadRequest}
}

// controlSendRefusal says why a driver did not take a control.
func (s *Server) controlSendRefusal(name string, err error) error {
	switch {
	case errors.Is(err, drivers.ErrActuationHeld):
		return notReady(http.StatusConflict, "off_grid", err.Error())
	case errors.Is(err, drivers.ErrObserveOnly):
		return notReady(http.StatusForbidden, "observe_only", err.Error())
	case errors.Is(err, drivers.ErrControlBlocked):
		return notReady(http.StatusConflict, "control_blocked", err.Error())
	}
	if s.deps.Registry != nil {
		if _, running := s.deps.Registry.ControlStatus(name); !running {
			return notReady(http.StatusNotFound, "not_running", "driver not running")
		}
	}
	return err
}

// PrepareDriverControl checks a control and its value, which the caller has
// held to the declaration already, and returns the send.
func (s *Server) PrepareDriverControl(name, id string, value any, hold time.Duration) (func(context.Context) error, error) {
	c, err := s.findControl(name, id)
	if err != nil {
		return nil, err
	}
	if s.deps.Registry == nil {
		return nil, notReady(http.StatusServiceUnavailable, "starting", "driver registry not available")
	}
	switch n := value.(type) {
	case int64:
		value = float64(n)
	case uint64:
		value = float64(n)
	}
	body, err := controlPayload(c, value)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		var sent error
		cmd := drivercontrol.Command{Control: c.ID, Value: value, Body: body, Release: c.ReleasePayload()}
		s.controlHolds.Send(ctx, name, cmd, hold, func(_ drivercontrol.Hold, err error) {
			if err != nil {
				sent = s.controlSendRefusal(name, err)
			}
		})
		return sent
	}, nil
}

// PrepareDriverRelease hands a device back to its own control.
func (s *Server) PrepareDriverRelease(name string) (func(context.Context) error, error) {
	if s.deps.Registry == nil {
		return nil, notReady(http.StatusServiceUnavailable, "starting", "driver registry not available")
	}
	return func(context.Context) error {
		// Its own deadline, as the page's route: a caller that leaves must
		// not cut a release short.
		if err := s.SendDriverDefault(context.Background(), name); err != nil {
			return s.controlSendRefusal(name, err)
		}
		return nil
	}, nil
}

// ---- battery self-test ----

// PrepareSelfTest checks that one battery can be tested now.
func (s *Server) PrepareSelfTest(name string) (func(context.Context) error, error) {
	if err := s.checkSelfTune([]string{name}); err != nil {
		return nil, err
	}
	if s.selfTuneActive() {
		return nil, notReady(http.StatusConflict, "self_test", "self-tune already running")
	}
	if s.deps.Tel != nil {
		if h := s.deps.Tel.DriverHealth(name); h == nil || !h.CanControl() || s.deps.Tel.Get(name, telemetry.DerBattery) == nil {
			return nil, notReady(http.StatusConflict, "not_ready", "battery driver is not ready for a self-test")
		}
	}
	return func(context.Context) error { return s.startSelfTune([]string{name}) }, nil
}

// checkSelfTune refuses a battery that cannot be tested. Each run steps one
// battery for about 166 s while normal control is paused, so only the
// controllable pool may be named, once each.
func (s *Server) checkSelfTune(names []string) error {
	bad := func(msg string) error {
		return &appproto.ControlRefusal{Code: protocol.ErrUnknownOp, Arg: "id", Msg: msg, Status: http.StatusBadRequest}
	}
	s.deps.CfgMu.RLock()
	observeOnly := config.ObserveOnlyDriverSet(s.deps.Cfg)
	s.deps.CfgMu.RUnlock()
	for _, name := range names {
		if observeOnly[name] {
			return bad("battery " + name + " is observe_only and cannot be self-tuned")
		}
	}
	if s.deps.SelfTune == nil || s.deps.CapMu == nil || s.deps.Capacities == nil {
		return notReady(http.StatusServiceUnavailable, "starting", "battery control inventory not available")
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		switch {
		case !s.controllableBattery(name):
			return bad("battery " + name + " is not a controllable battery and cannot be self-tuned")
		case seen[name]:
			return bad("battery " + name + " is listed more than once")
		}
		seen[name] = true
	}
	return nil
}

func (s *Server) startSelfTune(names []string) error {
	s.deps.ModelsMu.Lock()
	err := s.deps.SelfTune.Start(names, s.deps.Models, s.deps.DtS)
	s.deps.ModelsMu.Unlock()
	if err != nil {
		return notReady(http.StatusConflict, "self_test", err.Error())
	}
	slog.Info("self-tune started", "batteries", names)
	return nil
}
