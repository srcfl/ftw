package api

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// ControlFeedback answers "Are we in control?" for one device function in
// every mode. Status and severity are Core's verdict; clients choose words and
// colours for them and never derive their own. Evidence names the strongest
// proof behind it: accepted (the driver took the call), measured (fresh device
// readings) or confirmed (a separate meter saw the change). Missing numbers
// are null, never invented zeros. Reasons describe only what Core or the
// device reported, not a guessed physical cause.
type ControlFeedback struct {
	VehicleRequestActive *bool              `json:"vehicle_request_active,omitempty"`
	Driver               string             `json:"driver"`
	Kind                 string             `json:"kind"`
	Mode                 string             `json:"mode"`
	Status               string             `json:"status"`
	Reason               string             `json:"reason"`
	Severity             string             `json:"severity"`
	Evidence             string             `json:"evidence"`
	ReadingsFresh        bool               `json:"readings_fresh"`
	ConfirmedAtMs        int64              `json:"confirmed_at_ms,omitempty"`
	SiteConfirmation     string             `json:"site_confirmation"`
	SiteMeter            string             `json:"site_meter,omitempty"`
	SiteEvidence         *ControlComparison `json:"site_evidence,omitempty"`
	ToleranceW           *float64           `json:"tolerance_w"`
	// Internal steps of the verdict; the API exposes their result above.
	State              string `json:"-"`
	pilotStale         bool
	ownBalancing       bool     // a start/stop charger that sets its own current
	VerificationTier   *int     `json:"-"`
	VerificationLost   bool     `json:"-"`
	Escalated          bool     `json:"-"` // not following long enough to be an alarm
	Response           string   `json:"-"`
	SiteBeforeW        *float64 `json:"-"`
	SiteAfterW         *float64 `json:"-"`
	SiteBeforeAtMs     int64    `json:"-"`
	SiteAfterAtMs      int64    `json:"-"`
	SiteDeltaW         *float64 `json:"-"`
	DeviceDeltaW       *float64 `json:"-"`
	VerifiedAtMs       int64    `json:"-"`
	RequestedW         *float64 `json:"requested_w"`
	SentW              *float64 `json:"sent_w"`
	ReadbackW          *float64 `json:"readback_w"`
	ActualW            *float64 `json:"actual_w"`
	BatterySoC         *float64 `json:"battery_soc,omitempty"`
	ChargeResumeSoC    *float64 `json:"charge_resume_soc,omitempty"`
	RequestedA         *float64 `json:"requested_a"`
	OfferedA           *float64 `json:"offered_a"`
	DeviceLimitA       *float64 `json:"device_limit_a"`
	PilotA             *float64 `json:"pilot_a"`
	PilotObservedAt    string   `json:"pilot_observed_at,omitempty"`
	PilotConfirmedAtMs int64    `json:"pilot_confirmed_at_ms,omitempty"`
	DynamicLimitA      *float64 `json:"dynamic_limit_a"`
	// LimitA is the current a charger lets the car take now, when its driver
	// reports it below the order; LimitedBy names the cause when the driver
	// shows it, and Make the charger for the sentence.
	LimitA       *float64 `json:"limit_a,omitempty"`
	LimitedBy    string   `json:"limited_by,omitempty"`
	Make         string   `json:"make,omitempty"`
	DeviceReason string   `json:"device_reason,omitempty"`
	// ChargingPhase names the one phase (L1-L3) a one-phase car charges on
	// under a three-phase order, and ChargingPhaseMaxW the most it takes.
	ChargingPhase     string   `json:"charging_phase,omitempty"`
	ChargingPhaseMaxW *float64 `json:"charging_phase_max_w,omitempty"`
	// OnPlan says whether a battery does what the plan meant for this quarter
	// (see PlanNow); absent when no plan steers it.
	OnPlan       *bool `json:"on_plan,omitempty"`
	SinceMs      int64 `json:"since_ms,omitempty"`
	CommandAtMs  int64 `json:"command_at_ms,omitempty"`
	ObservedAtMs int64 `json:"observed_at_ms,omitempty"`
	// VehicleDeclined is Core's debounced record that the car refused its
	// offer. The reason carries the result.
	VehicleDeclined bool `json:"-"`
	// A battery limit that explains a shortfall (api_control_capability.go):
	// the limit in W and, under a grid limit, the battery's room, both
	// positive in the order's direction; where it comes from ("device" or
	// "learned"), what holds it ("grid_import", "grid_export",
	// "battery_current", "battery_power", "battery_reported",
	// "inverter_import" or "inverter_export"), how many
	// runs showed it, since when, and the learned limit it replaced.
	LimitW        *float64 `json:"limit_w,omitempty"`
	LimitRoomW    *float64 `json:"limit_room_w,omitempty"`
	LimitSource   string   `json:"limit_source,omitempty"`
	LimitKind     string   `json:"limit_kind,omitempty"`
	LimitSeen     int      `json:"limit_seen,omitempty"`
	LimitSinceMs  int64    `json:"limit_since_ms,omitempty"`
	LimitEarlierW *float64 `json:"limit_earlier_w,omitempty"`
	// shortfall is the sample the battery limit learner may take.
	shortfall *battery.ShortfallSample
}

type feedbackReading struct {
	RequestActive      *bool    `json:"request_active"`
	SetpointW          *float64 `json:"setpoint_w"`
	MaxA               *float64 `json:"max_a"`
	PilotA             *float64 `json:"pilot_a"`
	PilotObservedAt    string   `json:"pilot_observed_at"`
	PilotConfirmedAtMs *int64   `json:"pilot_confirmed_at_ms"`
	DynamicLimitA      *float64 `json:"dynamic_limit_a"`
	DeviceLimitA       *float64 `json:"device_limit_a"`
	DeviceLimitAgeS    *float64 `json:"device_limit_age_s"`
	Reason             string   `json:"reason_no_current_label"`
	ReasonObservedAt   string   `json:"reason_observed_at"`
	StateObservedAt    string   `json:"state_observed_at"`
	LimitA             *float64 `json:"current_limit_a"`
	LimitedBy          string   `json:"current_limited_by"`
	Connected          *bool    `json:"connected"`
	Online             *bool    `json:"is_online"`
}

// Timestamped reasons describe the charger state in which they were reported.
func (d feedbackReading) currentChargerReason(now time.Time) string {
	if d.Reason == "" || d.ReasonObservedAt == "" {
		return d.Reason
	}
	reasonAt, err := time.Parse(time.RFC3339Nano, d.ReasonObservedAt)
	if err != nil || reasonAt.After(now) {
		return ""
	}
	stateAt, err := time.Parse(time.RFC3339Nano, d.StateObservedAt)
	if err == nil && reasonAt.Before(stateAt) {
		return ""
	}
	return d.Reason
}

func watts(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func (s *Server) controlFeedback(now time.Time) []ControlFeedback {
	out := []ControlFeedback{}
	if s.deps.Tel == nil {
		return out
	}
	mode, meter := "", ""
	clamped := map[string]bool{}
	full := map[string]float64{}
	targeted := map[string]bool{}
	var hold control.BatteryManualHold
	var held bool
	if s.deps.Ctrl != nil && s.deps.CtrlMu != nil {
		s.deps.CtrlMu.Lock()
		mode = string(s.deps.Ctrl.Mode)
		meter = s.deps.Ctrl.SiteMeterDriver
		for _, t := range s.deps.Ctrl.LastTargets {
			clamped[t.Driver] = t.Clamped
			if s.deps.Ctrl.BatteryChargePaused(t.Driver) {
				full[t.Driver] = s.deps.Ctrl.BatteryChargeResumeSoC(t.Driver)
			}
			targeted[t.Driver] = true
		}
		hold, held = s.deps.Ctrl.GetBatteryManualHold(now)
		s.deps.CtrlMu.Unlock()
	}
	observe, disabled := map[string]bool{}, map[string]bool{}
	configuredBattery := map[string]bool{}
	var site loadpoint.SiteFuse
	if s.deps.Cfg != nil && s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		site = loadpoint.SiteFuse{MaxAmps: s.deps.Cfg.Fuse.MaxAmps, Voltage: s.deps.Cfg.Fuse.Voltage, PhaseCnt: s.deps.Cfg.Fuse.Phases}
		observe = config.ObserveOnlyDriverSet(s.deps.Cfg)
		for _, d := range s.deps.Cfg.Drivers {
			disabled[d.Name] = d.Disabled
			configuredBattery[d.Name] = d.BatteryCapacityWh > 0 && !d.BatteryTelemetryOnly
		}
		s.deps.CfgMu.RUnlock()
	}
	lps := map[string]loadpoint.State{}
	if s.deps.Loadpoints != nil {
		states := s.deps.Loadpoints.States()
		s.decorateLoadpointsWithManual(states)
		for _, lp := range states {
			lps[lp.DriverName] = lp
		}
	}
	blocked := ""
	if s.deps.SiteDispatchBlocked != nil {
		blocked = s.deps.SiteDispatchBlocked()
	}
	for _, kind := range []telemetry.DerType{telemetry.DerBattery, telemetry.DerEV, telemetry.DerPV, telemetry.DerV2X} {
		for _, rd := range s.deps.Tel.ReadingsByType(kind) {
			cmd, commanded := s.deps.Tel.CommandEvidence(rd.Driver, kind.String())
			now := rowClock(now, rd.UpdatedAt, cmd.LastObservation)
			_, loadpointOwned := lps[rd.Driver]
			manualBattery := held && kind == telemetry.DerBattery && (hold.Driver == "" || hold.Driver == rd.Driver)
			// Measurements inform the site comparison, but only controlled
			// functions receive a command result. PV becomes one on curtailment.
			if !commanded && !(kind == telemetry.DerBattery && (targeted[rd.Driver] || configuredBattery[rd.Driver])) && !(kind == telemetry.DerEV && loadpointOwned) && !manualBattery {
				continue
			}
			if kind == telemetry.DerPV && !commanded {
				continue
			}
			f := ControlFeedback{Driver: rd.Driver, Kind: kind.String(), Mode: mode, State: "waiting", Reason: "no_command", Severity: "info", Response: "unconfirmed"}
			var d feedbackReading
			_ = json.Unmarshal(rd.Data, &d)
			f.ReadbackW, f.OfferedA = d.SetpointW, d.MaxA
			if kind != telemetry.DerEV {
				f.DeviceReason = d.Reason
			}
			f.DynamicLimitA = d.DynamicLimitA
			pilotAge, pilotValid := pilotReadingAge(d, now)
			pilotFresh := pilotValid && pilotAge <= pilotFreshFor
			f.pilotStale = pilotValid && !pilotFresh
			if pilotFresh {
				f.PilotA, f.PilotObservedAt, f.PilotConfirmedAtMs = d.PilotA, d.PilotObservedAt, *d.PilotConfirmedAtMs
			}
			// New pilot-aware drivers must provide usable evidence. Older
			// drivers keep their existing normalized-limit contract, and so
			// does a valid pilot that is only too old: easee_cloud re-reads it
			// once a minute, a late read can pass 90 s, and Core keeps the
			// last reading for a minute after the driver stops sending. The
			// driver checked its limit against the pilot when it was fresh,
			// so only the pilot becomes unknown.
			// A zero pilot agrees with load balancing that holds the start.
			if d.PilotConfirmedAtMs != nil && (!pilotValid || (pilotFresh && *d.PilotA == 0 && !loadpoint.LoadBalancerHoldsStart(d.LimitA, d.LimitedBy))) {
				d.LimitA, d.LimitedBy = nil, ""
			}
			if d.LimitA != nil {
				f.LimitA, f.LimitedBy = d.LimitA, d.LimitedBy
				if s.deps.Registry != nil {
					if env := s.deps.Registry.Env(rd.Driver); env != nil {
						f.Make, _ = env.Identity()
					}
				}
			}
			if d.DeviceLimitAgeS != nil && *d.DeviceLimitAgeS >= 0 && *d.DeviceLimitAgeS <= 120 {
				f.DeviceLimitA = d.DeviceLimitA
			}
			f.ObservedAtMs = rd.UpdatedAt.UnixMilli()
			fresh := now.Sub(rd.UpdatedAt) <= time.Minute && !rd.UpdatedAt.After(now)
			if h := s.deps.Tel.DriverHealth(rd.Driver); h != nil {
				fresh = fresh && h.TelemetryLive()
			}
			if d.Online != nil && !*d.Online {
				fresh = false
			}
			if kind == telemetry.DerEV && fresh && (d.Connected == nil || *d.Connected) {
				f.DeviceReason = d.currentChargerReason(now)
			}
			measurement, powerKnown := telemetry.ControlPowerObservation(rd.RawW, rd.Data, rd.UpdatedAt)
			if !measurement.At.IsZero() {
				f.ObservedAtMs = measurement.Seen().UnixMilli()
			}
			if fresh && powerKnown && now.Sub(measurement.Seen()) <= telemetry.ControlPowerMaxAge(rd.Data) {
				f.ActualW = watts(measurement.PowerW)
			}
			if fresh && kind == telemetry.DerBattery && rd.SoC != nil &&
				!rd.SoCUpdatedAt.After(now) && now.Sub(rd.SoCUpdatedAt) <= telemetry.BatterySoCMaxAge && *rd.SoC >= 0 && *rd.SoC <= 1 {
				f.BatterySoC = watts(*rd.SoC)
			}

			if commanded {
				f.SentW, f.RequestedW = cmd.PowerW, cmd.PowerW
				if cmd.PowerW != nil {
					f.ToleranceW = watts(telemetry.ControlToleranceW(*cmd.PowerW))
				}
				f.CommandAtMs, f.SinceMs = cmd.At.UnixMilli(), cmd.Since.UnixMilli()
				if cmd.Result == "accepted" {
					tier := 0
					f.VerificationTier = &tier
				}
			}
			coreReason := ""
			if clamped[rd.Driver] && kind == telemetry.DerBattery {
				coreReason = "core_limit"
			}
			if resume, paused := full[rd.Driver]; paused && kind == telemetry.DerBattery && f.BatterySoC != nil {
				coreReason = "battery_full"
				f.ChargeResumeSoC = watts(resume)
			}
			// The battery refused a charge order because it is full: a
			// normal limit, not a failed command (srcfl/ftw#1993).
			if coreReason == "" && kind == telemetry.DerBattery && commanded && cmd.Result == "failed" &&
				cmd.PowerW != nil && *cmd.PowerW > 0 && rd.AtFull(now) {
				coreReason = "battery_full_refused"
			}
			if held && kind == telemetry.DerBattery && (hold.Driver == "" || hold.Driver == rd.Driver) {
				f.Mode = "manual"
				f.RequestedW = watts(hold.PowerW)
			}
			if lp, ok := lps[rd.Driver]; ok && kind == telemetry.DerEV {
				f.Mode, f.ownBalancing = "plan", lp.OwnBalancing
				if lp.SurplusOnly {
					f.Mode = "solar"
				}
				if lp.ManualActive {
					f.Mode = "manual"
				}
				if lp.CommandedKnown {
					f.RequestedW = watts(lp.CommandedW)
					coreReason = lp.CommandedReason
				}
				if lp.ManualActive {
					f.RequestedW = watts(lp.ManualChargeW)
					// With no limit named, a lower order is all the car can
					// take. The charger and the car are judged by that.
					if lp.CommandedKnown && lp.CommandedReason == "manual_hold" && lp.CommandedW > 0 && lp.CommandedW < lp.ManualChargeW {
						f.RequestedW = watts(lp.CommandedW)
					}
				}
				if f.RequestedW != nil && lp.Phases > 0 && lp.VoltageV > 0 {
					f.RequestedA = watts(*f.RequestedW / float64(lp.Phases) / lp.VoltageV)
					// A start/stop charger's whole step asks for its own
					// current. The step's room for a higher voltage is not a
					// request for more than the charger has.
					if lp.FixedAmps > 0 && *f.RequestedW == lp.MaxChargeW {
						f.RequestedA = watts(lp.FixedAmps)
					}
				}
				// A car on one or two phases takes its share of a
				// three-phase order. Only the meter says which phase.
				if f.RequestedW != nil && lp.Phases == 3 {
					f.RequestedW = watts(lp.TakesW(*f.RequestedW))
				}
				if lp.CarPhases == 1 && lp.CarPhase > 0 {
					f.ChargingPhase = fmt.Sprintf("L%d", lp.CarPhase)
					maxW := loadpoint.OnePhaseCarMaxW(loadpoint.Config{MaxChargeW: lp.MaxChargeW}, site)
					if lp.CarMaxW > 0 {
						maxW = math.Min(maxW, lp.CarMaxW)
					}
					f.ChargingPhaseMaxW = watts(maxW)
				}
				if lp.PowerUnavailable {
					fresh = false
					f.ActualW = nil
				}
				f.VehicleDeclined = lp.VehicleDeclinesOffer(now)
			}
			// Evidence describes measured power, not target fulfilment. A device
			// delivering 4.4 kW against a 5 kW command can still be site-confirmed.
			if commanded && cmd.Result == "accepted" && fresh && f.ActualW != nil && f.SentW != nil && cmd.HasMeasuredPower(now) {
				f.Response = "device_reported"
				tier := 1
				f.VerificationTier = &tier
				f.VerifiedAtMs = cmd.LastObservation.UnixMilli()
			}
			f.SiteConfirmation = "device_response_unconfirmed"
			if f.VerificationTier != nil && *f.VerificationTier == 1 {
				from := now.Add(-telemetry.ControlWindowDuration)
				if cmd.Since.After(from) {
					from = cmd.Since
				}
				f.SiteMeter = meter
				after, at := s.deps.Tel.ControlWindows(from, now), now
				if cmd.StepAfter != nil {
					// A completed step keeps the verdict its own window supported.
					after, at = cmd.StepAfter, cmd.StepAfterAt
				}
				comparison := s.controlResponse(cmd, meter, after, at)
				f.SiteEvidence = &comparison
				f.SiteConfirmation, f.DeviceDeltaW, f.SiteDeltaW = comparison.Reason, comparison.DeviceDeltaW, comparison.SiteDeltaW
				if f.SiteDeltaW != nil {
					f.SiteBeforeW, f.SiteAfterW = watts(comparison.BeforeW), watts(comparison.AfterW)
					f.SiteBeforeAtMs, f.SiteAfterAtMs = comparison.BeforeAt.UnixMilli(), comparison.AfterAt.UnixMilli()
				}
				if h := s.deps.Tel.DriverHealth(meter); h == nil || !h.TelemetryLive() || h.DeviceFault || blocked != "" {
					f.SiteConfirmation = "waiting_for_meter"
					f.SiteDeltaW, f.SiteBeforeW, f.SiteAfterW = nil, nil, nil
					f.SiteEvidence = nil
				}
				if f.SiteConfirmation == "confirmed" {
					tier := 2
					f.VerificationTier = &tier
					f.Response = "site_confirmed"
					f.ConfirmedAtMs = comparison.AfterAt.UnixMilli()
				}
			}
			f.VehicleRequestActive = d.RequestActive
			classifyControlFeedback(&f, cmd, commanded, fresh, coreReason, d.Connected, now)
			if lp, ok := lps[rd.Driver]; ok && kind == telemetry.DerEV && f.Reason == "telemetry_stale" && evAwayIdle(lp, f.RequestedW) {
				f.State, f.Reason, f.Severity = "waiting", "not_connected", "info"
			}
			if h := s.deps.Tel.DriverHealth(rd.Driver); h != nil {
				switch {
				case h.DeviceFault:
					f.State, f.Reason, f.Severity = "blocked", "device_fault", "warning"
					f.DeviceReason = h.DeviceFaultReason
				case fresh && h.IsOnline() && h.Calibrating && kind == telemetry.DerBattery:
					f.State, f.Reason, f.Severity = "waiting", "battery_calibrating", "info"
				}
			}
			if s.deps.Registry != nil {
				if cs, ok := s.deps.Registry.ControlStatus(rd.Driver); ok && cs.Blocked {
					f.State, f.Reason, f.Severity = "blocked", "default_failed", "warning"
				}
			}
			if blocked != "" {
				f.State, f.Reason, f.Severity = "blocked", blocked, "warning"
			}
			if observe[rd.Driver] {
				f.State, f.Reason, f.Severity = "observing", "observe_only", "info"
			}
			if disabled[rd.Driver] {
				f.State, f.Reason, f.Severity = "blocked", "disabled", "info"
			}
			if observe[rd.Driver] || disabled[rd.Driver] {
				f.VerificationTier, f.SiteEvidence, f.Response = nil, nil, "unconfirmed"
				f.SiteConfirmation = "not_controlling"
				f.SiteDeltaW, f.DeviceDeltaW, f.SiteBeforeW, f.SiteAfterW = nil, nil, nil, nil
				f.SiteBeforeAtMs, f.SiteAfterAtMs = 0, 0
			}
			f.VerificationLost = controlVerificationLost(f, cmd, now)
			if f.VerificationLost {
				f.Reason = "readings_lost"
			}
			if kind == telemetry.DerBattery && commanded && cmd.Result == "accepted" && fresh {
				s.explainBatteryShortfall(&f, rd.Data, meter, blocked, now)
			}
			f.ReadingsFresh = fresh
			out = append(out, f)
		}
	}
	seen := map[string]bool{}
	for _, f := range out {
		seen[f.Driver] = true
	}
	for driver, lp := range lps {
		if seen[driver] {
			continue
		}
		mode := "plan"
		if lp.ManualActive {
			mode = "manual"
		}
		if lp.SurplusOnly {
			mode = "solar"
		}
		out = append(out, ControlFeedback{Driver: driver, Kind: "ev", Mode: mode, State: "unknown", Reason: "telemetry_stale", Severity: "warning"})
		seen[driver] = true
	}
	for driver, h := range s.deps.Tel.AllHealth() {
		if seen[driver] || !h.DeviceFault {
			continue
		}
		controlled := targeted[driver]
		for _, kind := range []string{"battery", "ev", "pv", "v2x_charger"} {
			if c, ok := s.deps.Tel.CommandEvidence(driver, kind); ok && c.Result != "released" {
				controlled = true
			}
		}
		if !controlled {
			continue
		}
		out = append(out, ControlFeedback{Driver: driver, Kind: "device", Mode: mode, State: "blocked", Reason: "device_fault", Severity: "warning", DeviceReason: h.DeviceFaultReason})
	}
	for i := range out {
		setControlStatus(&out[i])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Driver == out[j].Driver {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Driver < out[j].Driver
	})
	return out
}

// setControlStatus answers "Are we in control?" from the classified reason.
// Following needs measured readings; a driver's acknowledgement alone waits.
// Info needs no action, warning asks the owner to look and alarm means FTW
// cannot see or steer a device it is meant to control.
func setControlStatus(f *ControlFeedback) {
	status, severity := "waiting", "info"
	switch f.Reason {
	case "battery_limit", "learned_limit":
		status = "limited"
	case "device_standby":
		status, severity = "not_following", "warning"
	case "power_observed", "solar_below_ceiling", "idle", "plan", "manual_hold", "pv_surplus",
		"vehicle_complete", "vehicle_limit_completion", "vehicle_not_requesting", "own_load_balancing":
		status = "following"
	case "battery_full", "battery_nearly_full", "battery_nearly_empty", "core_limit",
		"fuse_limit", "fuse_cooldown", "charger_limit", "load_balancer_limit", "charger_pilot_limit", "one_phase":
		status = "limited"
	case "import_limit":
		status = "limited"
	case "device_limit", "offered_current_lower", "below_phase_minimum":
		status, severity = "limited", "warning"
	case "load_balancer_wait", "own_load_balancing_wait":
		status = "waiting"
	case "setpoint_changed", "power_below_target", "power_above_target", "power_wrong_direction",
		"no_power_response", "power_while_idle":
		status, severity = "not_following", "warning"
	case "device_fault":
		status, severity = "not_following", "alarm"
	case "telemetry_stale", "command_failed", "command_unconfirmed", "response_unknown":
		status, severity = "no_contact", "warning"
	case "readings_lost", "default_failed":
		status, severity = "no_contact", "alarm"
	case "observe_only", "disabled", "device_control", "battery_calibrating":
		status = "not_controlled"
	case "site_meter_stale", "site_phase_currents_stale":
		status, severity = "not_controlled", "warning"
	case "off_grid":
		// The inverter's own backup logic runs the house; the grid state
		// itself carries the warning (site:grid). FTW writes nothing but
		// the chargers' 0 W hold.
		status = "not_controlled"
	case "off_grid_forced":
		// The operator forced this charger to charge off the grid.
		status = "following"
	}
	if status == "following" && (f.VerificationTier == nil || *f.VerificationTier < 1) {
		status = "waiting"
	}
	if status == "not_following" && f.Escalated {
		severity = "alarm"
	}
	f.Status, f.Severity = status, severity
	f.Evidence = "none"
	if f.VerificationTier != nil {
		f.Evidence = []string{"accepted", "measured", "confirmed"}[min(max(*f.VerificationTier, 0), 2)]
	}
}

// An acknowledgement is not an alarm during the normal response wait. A
// function that previously supplied measured proof must recover that proof.
// This state comes from telemetry, not from whether a browser was open.
// evAwayIdle reports a charger with nothing to control: Core's own
// loadpoint state has no car on it, and FTW asks it for nothing. An idle
// charger may stop reporting once the car leaves (a tester's Easee, 10 Nov
// 2026), and its quiet then is not lost control. Core keeps the cable's
// state with its own unplug grace, so a charger that goes quiet with a car
// on it still says so.
func evAwayIdle(lp loadpoint.State, requestedW *float64) bool {
	return !lp.PluggedIn && !lp.ManualActive && (requestedW == nil || *requestedW <= 0)
}

// controlVerificationLost reports readings lost once neither measured power
// nor a new order has come for the grace a new order gets: 30 s, or 2 min
// for a charger, whose cloud may re-read once a minute. Stale readings get
// the same grace as missing power: one odd poll is not lost control.
func controlVerificationLost(f ControlFeedback, cmd telemetry.CommandEvidence, now time.Time) bool {
	// Failed or released calls have their own status. They do not by themselves
	// mean that a previously measured device stopped supplying power readings.
	if cmd.Result != "accepted" || cmd.LastMeasuredAt.IsZero() || f.VerificationTier != nil && *f.VerificationTier >= 1 {
		return false
	}
	switch f.Reason {
	case "observe_only", "disabled", "device_control", "battery_calibrating", "not_connected", "idle", "no_command":
		return false
	}
	grace := 30 * time.Second
	if f.Kind == "ev" {
		grace = 2 * time.Minute
	}
	return !cmd.Since.IsZero() && now.Sub(cmd.Since) >= grace && now.Sub(cmd.LastMeasuredAt) >= grace
}

// rowClock judges one device at the latest of the caller's clock and the
// store's own stamps on what it read. The journal samples at its ticker's
// time, and GET /api/status takes its clock before it waits for the
// controller's lock; a driver can store a poll in between. The store stamps
// with the box's clock, so such a reading is the newest there is, not one
// from the future. The result never runs ahead of the present.
func rowClock(now time.Time, stamps ...time.Time) time.Time {
	for _, t := range stamps {
		if t.After(now) {
			now = t
		}
	}
	return now
}

// evMismatchWait is how long a charger's fresh readings must disagree with
// the orders in force before it is not following. evOverdrawAlarm is how
// much longer one that draws more than ordered may go on before the warning
// becomes an alarm.
const (
	evMismatchWait  = 2 * time.Minute
	evOverdrawAlarm = 10 * time.Minute
)

func classifyControlFeedback(f *ControlFeedback, cmd telemetry.CommandEvidence, commanded, fresh bool, coreReason string, connected *bool, now time.Time) {
	set := func(state, reason, severity string) { f.State, f.Reason, f.Severity = state, reason, severity }
	if !fresh {
		f.VehicleRequestActive = nil
		f.ActualW, f.ReadbackW, f.OfferedA, f.DeviceLimitA, f.LimitA, f.LimitedBy, f.Make = nil, nil, nil, nil, nil, "", ""
		f.PilotA, f.DynamicLimitA = nil, nil
		f.PilotObservedAt, f.PilotConfirmedAtMs = "", 0
		set("unknown", "telemetry_stale", "warning")
		return
	}
	if commanded && cmd.Result == "default_failed" {
		set("blocked", "default_failed", "warning")
		return
	}
	if commanded && cmd.Result == "released" {
		set("idle", "device_control", "info")
		return
	}
	if commanded && cmd.Result == "failed" && coreReason == "battery_full_refused" {
		set("limited", "battery_full", "info")
		return
	}
	if commanded && cmd.Result == "failed" {
		set("blocked", "command_failed", "warning")
		return
	}
	if commanded && cmd.Result == "unconfirmed" {
		set("unknown", "command_unconfirmed", "warning")
		return
	}
	if f.Kind == "ev" && connected != nil && !*connected {
		set("waiting", "not_connected", "info")
		return
	}
	// The car declined Core's offer: the driver says so now, and Core has seen
	// it for SessionCompletionTimeout. That explains zero draw, not a full
	// battery or a met goal; vehicle_not_requesting is Core's own 0 W stop.
	// Failed commands, stale data and safety pauses keep their own verdicts.
	if f.Kind == "ev" && commanded && cmd.Result == "accepted" && f.VehicleDeclined &&
		connected != nil && *connected && f.VehicleRequestActive != nil && !*f.VehicleRequestActive &&
		(f.OfferedA == nil || f.RequestedA == nil || *f.OfferedA+0.5 >= *f.RequestedA) &&
		coreReason != "site_meter_stale" && coreReason != "site_phase_currents_stale" && coreReason != "off_grid" && coreReason != "fuse_cooldown" &&
		coreReason != "fuse_limit" && coreReason != "import_limit" &&
		f.SentW != nil && *f.SentW > 100 && f.ActualW != nil && math.Abs(*f.ActualW) < 100 {
		set("waiting", "vehicle_declined", "info")
		return
	}
	// The charger's own load balancing lets the car take too little to
	// start. Easee raises that current slowly after household use falls, so
	// Core waits LoadBalancerRaiseWait from the first zero reading under
	// positive orders (a pause ends that run) before it reports no power.
	// Safety pauses, a charger holding a lower order, a pilot the car could
	// start on, and a run without that clock older than the wait keep their
	// own verdicts.
	if f.Kind == "ev" && commanded && cmd.Result == "accepted" &&
		coreReason != "site_meter_stale" && coreReason != "site_phase_currents_stale" && coreReason != "off_grid" && coreReason != "fuse_cooldown" &&
		f.SentW != nil && *f.SentW > 100 && f.ActualW != nil && math.Abs(*f.ActualW) < 100 &&
		loadpoint.LoadBalancerHoldsStart(f.LimitA, f.LimitedBy) && (f.RequestedA == nil || *f.LimitA+0.5 < *f.RequestedA) &&
		(f.OfferedA == nil || f.RequestedA == nil || *f.OfferedA+0.5 >= *f.RequestedA) &&
		(f.PilotA == nil || *f.PilotA < loadpoint.MinStartCurrentA) &&
		(!cmd.NoPowerSince.IsZero() && cmd.NoPowerAt.Sub(cmd.NoPowerSince) < loadpoint.LoadBalancerRaiseWait ||
			cmd.NoPowerSince.IsZero() && now.Sub(cmd.Since) < loadpoint.LoadBalancerRaiseWait) {
		set("waiting", "load_balancer_wait", "info")
		return
	}
	// A start/stop charger that balances its own load gives nothing while the
	// house leaves it less than 6 A, and starts by itself when it can.
	if f.ownBalancing && commanded && cmd.Result == "accepted" &&
		f.SentW != nil && *f.SentW > 100 && f.ActualW != nil && math.Abs(*f.ActualW) < 100 &&
		(f.OfferedA == nil || *f.OfferedA >= loadpoint.MinStartCurrentA) &&
		!cmd.NoPowerSince.IsZero() && cmd.NoPowerAt.Sub(cmd.NoPowerSince) < loadpoint.LoadBalancerRaiseWait {
		set("waiting", "own_load_balancing_wait", "info")
		return
	}
	// A positive clamp explains the lower offer, not prolonged zero delivery.
	// Keep known safety pauses and unconfirmed/stale commands authoritative.
	evMismatchObserved := !cmd.PowerMismatchSince.IsZero() && cmd.LastObservation.Sub(cmd.PowerMismatchSince) >= evMismatchWait
	noPowerObserved := evMismatchObserved || !cmd.NoPowerSince.IsZero() && cmd.NoPowerAt.Sub(cmd.NoPowerSince) >= evMismatchWait
	if f.Kind == "ev" && commanded && cmd.Result == "accepted" &&
		coreReason != "site_meter_stale" && coreReason != "site_phase_currents_stale" && coreReason != "off_grid" && coreReason != "fuse_cooldown" &&
		f.SentW != nil && *f.SentW > 100 && f.ActualW != nil && math.Abs(*f.ActualW) < 100 &&
		f.OfferedA != nil && *f.OfferedA > 0 && noPowerObserved {
		set("warning", "no_power_response", "warning")
		return
	}
	// With a fresh pilot and the current the charger lets the car take, the
	// draw is judged against them below, so the charger's own limit cannot
	// hide a car taking less.
	if !(f.PilotA != nil && f.LimitA != nil) && f.RequestedA != nil && f.DeviceLimitA != nil && *f.RequestedA > *f.DeviceLimitA+0.5 {
		set("limited", "device_limit", "warning")
		return
	}
	// A limit explains a lower order, not a draw that differs from it. A
	// charger whose fresh readings have disagreed with the order past its
	// response time is judged below, as under any other order.
	limit := coreReason == "site_meter_stale" || coreReason == "site_phase_currents_stale" || coreReason == "off_grid" || coreReason == "fuse_cooldown" || coreReason == "fuse_limit" || coreReason == "import_limit" || coreReason == "charger_limit" || coreReason == "below_phase_minimum"
	if limit && !(f.Kind == "ev" && evMismatchObserved) {
		set("limited", coreReason, "warning")
		return
	}
	if !commanded {
		if coreReason != "" {
			set("waiting", coreReason, "info")
		}
		return
	}
	grace := 30 * time.Second
	if f.Kind == "ev" {
		grace = 2 * time.Minute
	}
	settled := !cmd.Since.IsZero() && now.Sub(cmd.Since) >= grace
	if !cmd.ReadbackMismatchSince.IsZero() && now.Sub(cmd.ReadbackMismatchSince) >= 30*time.Second && f.ReadbackW != nil {
		set("warning", "setpoint_changed", "warning")
		return
	}
	if f.Kind == "ev" && f.SentW != nil && f.RequestedA != nil && f.OfferedA != nil && *f.SentW > 100 && *f.OfferedA+0.5 < *f.RequestedA && settled &&
		(!f.ownBalancing || *f.OfferedA < loadpoint.MinStartCurrentA) {
		set("limited", "offered_current_lower", "warning")
		return
	}
	// The order to a charger that balances its own load means run: it sets
	// its own current, up to that order. Less is what it should do.
	if f.ownBalancing && cmd.Result == "accepted" && f.SentW != nil && *f.SentW > 100 && f.ActualW != nil &&
		*f.ActualW >= 100 && *f.ActualW < *f.SentW-telemetry.ControlToleranceW(*f.SentW) && f.ObservedAtMs >= cmd.Since.UnixMilli() {
		set("following", "own_load_balancing", "info")
		return
	}
	// The charger holds the order but its driver reports that it lets the car
	// take less, and names its load balancing when the charger's allocation
	// shows it (easee_cloud 1.4.1). That explains a car taking about that
	// much, never more: within 10 %, or as the car follows a step, within
	// 2 A but at most 15 % of the limit. A car taking far less, nothing, or
	// more keeps its verdict. A fresh pilot names the charger as the cause
	// only when it is below the order and is that current. A lower current
	// whose cause the driver does not show still asks for a look.
	//
	// While the driver reports no limit, a fresh pilot is that current: the
	// charger signals it to the car now. easee_cloud stops reporting its
	// limit for up to 30 s after its order reading moves, though its pilot
	// stays fresh (srcfl/ftw#2056). Only the driver can name the load
	// balancing, so the pilot alone names the charger.
	limitA := f.LimitA
	if limitA == nil {
		limitA = f.PilotA
	}
	if f.Kind == "ev" && commanded && cmd.Result == "accepted" && f.SentW != nil && f.RequestedW != nil && f.RequestedA != nil && limitA != nil && f.ActualW != nil &&
		*f.SentW > 100 && *f.RequestedA > 0 && *limitA > 0 && *limitA+0.5 < *f.RequestedA && settled {
		perA := *f.RequestedW / *f.RequestedA
		limitW := *limitA * perA
		tolerance := telemetry.ControlToleranceW(limitW)
		if *f.ActualW >= limitW-math.Max(tolerance, math.Min(2*perA, 0.15*limitW)) && *f.ActualW <= limitW+tolerance && *f.ActualW < *f.SentW {
			if f.LimitedBy == "load_balancer" {
				set("limited", "load_balancer_limit", "info")
			} else if f.PilotA != nil && *f.PilotA+0.5 < *f.RequestedA && math.Abs(*f.PilotA-*limitA) <= 0.5 {
				if f.DeviceLimitA != nil && math.Abs(*limitA-*f.DeviceLimitA) <= 0.5 {
					set("limited", "device_limit", "info")
				} else {
					set("limited", "charger_pilot_limit", "info")
				}
			} else {
				set("limited", "offered_current_lower", "warning")
			}
			return
		}
	}
	// This is a known Core stop, not a BMS diagnosis or new measurement proof.
	// Continued power, changed setpoints, stale readings and faults keep their
	// own verdicts. A full battery is still allowed to discharge.
	if coreReason == "battery_full" && cmd.Result == "accepted" && f.SentW != nil && math.Abs(*f.SentW) < 1 &&
		f.ActualW != nil && math.Abs(*f.ActualW) <= telemetry.ControlToleranceW(0) {
		set("limited", "battery_full", "info")
		return
	}
	if cmd.Result == "pending" || (!settled && f.Response == "unconfirmed") || f.ObservedAtMs < cmd.Since.UnixMilli() {
		set("waiting", "waiting_response", "info")
		return
	}
	// A one-phase car drawing a third of a three-phase order does what it
	// can: the order is its current per phase, on its one phase. A limit, a
	// changed setpoint or a response still due says more, and comes first.
	if f.ChargingPhase != "" && cmd.Result == "accepted" && f.SentW != nil && *f.SentW > 100 &&
		f.ActualW != nil && math.Abs(*f.ActualW-*f.SentW) <= telemetry.ControlToleranceW(*f.SentW) {
		set("limited", "one_phase", "info")
		return
	}
	if f.SentW == nil || f.ActualW == nil {
		set("unknown", "response_unknown", "info")
		return
	}
	// The gap is measured against every command that could still be in force,
	// so a target retuned each tick does not read as a missed response.
	gap := math.Abs(*f.SentW - *f.ActualW)
	if f.Kind == "pv" {
		gap = math.Max(0, math.Abs(*f.ActualW)-math.Abs(*f.SentW))
	}
	if cmd.LastGapW != nil {
		gap = *cmd.LastGapW
	}
	mismatchSettled := !cmd.PowerMismatchSince.IsZero() && now.Sub(cmd.PowerMismatchSince) >= grace
	if f.Kind == "ev" {
		mismatchSettled = evMismatchObserved
	}
	if mismatchSettled && gap > telemetry.ControlToleranceW(*f.SentW) {
		if reason := batteryChargeLevelLimit(f); reason != "" {
			set("limited", reason, "info")
			return
		}
		reason := "power_above_target"
		switch {
		case math.Abs(*f.SentW) < 100:
			reason = "power_while_idle"
		case math.Abs(*f.ActualW) < 100:
			reason = "no_power_response"
		case f.Kind != "pv" && (*f.SentW < 0) != (*f.ActualW < 0):
			reason = "power_wrong_direction"
		case math.Abs(*f.ActualW) < math.Abs(*f.SentW):
			reason = "power_below_target"
			if f.Kind == "ev" && cmd.Result == "accepted" && *f.SentW > 100 &&
				*f.ActualW >= 100 && f.LimitA == nil && f.pilotStale {
				set("waiting", "charger_pilot_stale", "info")
				return
			}
		}
		set("warning", reason, "warning")
		// FTW cannot stop a charger that draws more than it is told. A car
		// that takes less only charges slower.
		if f.Kind == "ev" && (reason == "power_while_idle" || reason == "power_above_target") {
			f.Escalated = !cmd.PowerOverSince.IsZero() && cmd.LastObservation.Sub(cmd.PowerOverSince) >= evMismatchWait+evOverdrawAlarm
		}
		return
	}
	if coreReason == "core_limit" {
		set("limited", "core_limit", "info")
		return
	}
	if math.Abs(*f.SentW) < 100 {
		if coreReason == "" || coreReason == "manual_hold" {
			coreReason = "idle"
		}
		set("idle", coreReason, "info")
		return
	}
	if gap > telemetry.ControlToleranceW(*f.SentW) {
		set("waiting", "waiting_response", "info")
		return
	}
	if f.Kind == "pv" && math.Abs(*f.ActualW) < math.Abs(*f.SentW)-telemetry.ControlToleranceW(*f.SentW) {
		set("unknown", "solar_below_ceiling", "info")
		return
	}
	if f.Response != "device_reported" && f.Response != "site_confirmed" || cmd.PowerMatchSince.IsZero() || cmd.LastObservation.Sub(cmd.PowerMatchSince) < 10*time.Second {
		set("waiting", "waiting_response", "info")
		return
	}
	if coreReason == "off_grid_forced" {
		set("following", coreReason, "info")
		return
	}
	set("following", "power_observed", "info")
}

// A battery accepts less charge as it fills and less discharge as it empties.
// Its own fresh SoC explains that shortfall; wrong direction still warns.
func batteryChargeLevelLimit(f *ControlFeedback) string {
	if f.Kind != "battery" || f.BatterySoC == nil || f.SentW == nil || f.ActualW == nil {
		return ""
	}
	soc, sent, actual := *f.BatterySoC, *f.SentW, *f.ActualW
	tolerance := telemetry.ControlToleranceW(sent)
	switch {
	case sent > tolerance && soc >= 0.9 && actual > -tolerance && actual < sent:
		return "battery_nearly_full"
	case sent < -tolerance && soc <= 0.1 && actual < tolerance && actual > sent:
		return "battery_nearly_empty"
	}
	return ""
}

// Keep status and the EV panel on the same explanation. This wrapper adds
// evidence to the existing endpoint without changing stored loadpoint state.
type loadpointFeedbackView struct {
	loadpoint.State
	FixedCharge  *config.FixedCharger `json:"fixed_charge,omitempty"`
	ChargerCheck *config.ChargerCheck `json:"charger_check,omitempty"`
	// Level is current_soc, left out for a visitor's car: nobody knows its
	// level, and the box does not guess one (docs/cars.md).
	Level           *float64         `json:"current_soc,omitempty"`
	ControlFeedback *ControlFeedback `json:"control_feedback,omitempty"`
	// DriverReadOnly says the charger's driver reads it but cannot control
	// it; DriverReadOnlyReason is the driver's own reason when it gives one.
	DriverReadOnly       bool   `json:"driver_read_only,omitempty"`
	DriverReadOnlyReason string `json:"driver_read_only_reason,omitempty"`
}

func (s *Server) loadpointsWithFeedback(states []loadpoint.State) []loadpointFeedbackView {
	readOnly := s.readOnlyDrivers()
	var fixed map[string]config.FixedCharger
	var saved []config.Loadpoint
	if s.deps.CfgMu != nil && s.deps.Cfg != nil {
		s.deps.CfgMu.RLock()
		fixed = s.deps.Cfg.FixedChargers()
		for _, lp := range s.deps.Cfg.Loadpoints {
			lp.AllowedStepsW = append([]float64(nil), lp.AllowedStepsW...)
			saved = append(saved, lp)
		}
		s.deps.CfgMu.RUnlock()
	}
	feedback := s.controlFeedback(time.Now())
	byDriver := map[string]*ControlFeedback{}
	for i := range feedback {
		if feedback[i].Kind == "ev" {
			byDriver[feedback[i].Driver] = &feedback[i]
		}
	}
	out := make([]loadpointFeedbackView, 0, len(states))
	for _, st := range states {
		view := loadpointFeedbackView{State: st, ControlFeedback: byDriver[st.DriverName]}
		if f, ok := fixed[st.DriverName]; ok {
			// The power Core starts it on now: none of its own while an
			// import limit is set or the saved step needs review.
			f.StartW = st.FuseStartW
			view.FixedCharge = &f
		}
		for _, lp := range saved {
			if lp.ID == st.ID && lp.DriverName == st.DriverName {
				view.ChargerCheck = config.CheckCharging(view.FixedCharge, &lp, st.CommandedReason, st.CommandedKnown && st.CommandedW == 0)
				break
			}
		}
		if e, ok := readOnly[st.DriverName]; ok {
			view.DriverReadOnly = true
			view.DriverReadOnlyReason = e.Reason
		}
		if !st.SoCUnknown {
			level := st.CurrentSoC
			view.Level = &level
		}
		out = append(out, view)
	}
	return out
}

// pilotFreshFor is how long a pilot's confirmation can explain a draw; it
// matches the 90 s for which easee_cloud vouches for a cloud read.
const pilotFreshFor = 90 * time.Second

// pilotReadingAge is how long ago a pilot-aware driver confirmed its pilot.
// ok is false when the pilot is not a current, or its confirmation is
// missing or lies after now, or its source time after the confirmation.
func pilotReadingAge(d feedbackReading, now time.Time) (age time.Duration, ok bool) {
	if d.PilotA == nil || d.PilotConfirmedAtMs == nil || *d.PilotConfirmedAtMs <= 0 || math.IsNaN(*d.PilotA) || math.IsInf(*d.PilotA, 0) || *d.PilotA < 0 {
		return 0, false
	}
	confirmed := time.UnixMilli(*d.PilotConfirmedAtMs)
	source, err := time.Parse(time.RFC3339Nano, d.PilotObservedAt)
	if err != nil || confirmed.After(now) || source.After(confirmed) {
		return 0, false
	}
	return now.Sub(confirmed), true
}
