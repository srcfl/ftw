package main

import (
	"log/slog"
	"math"
	"strconv"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/state"
)

func newControlStateFromConfig(cfg *config.Config) *control.State {
	ctrl := control.NewState(cfg.Site.GridTargetW, cfg.Site.GridToleranceW, cfg.SiteMeterDriver())
	if cfg.Site.Gain != 0 {
		ctrl.PI.Kp = cfg.Site.Gain
	}
	ctrl.SlewRateW = cfg.Site.SlewRateW
	// applyDefaults() ensures SlewEnabled is non-nil at this point.
	if cfg.Site.SlewEnabled != nil {
		ctrl.SlewEnabled = *cfg.Site.SlewEnabled
	}
	ctrl.MinDispatchIntervalS = cfg.Site.MinDispatchIntervalS
	ctrl.ControlIntervalS = cfg.Site.ControlIntervalS
	ctrl.InverterGroups = inverterGroupsFrom(cfg.Drivers)
	ctrl.SupportsPVCurtail = supportsPVCurtailFrom(cfg.Drivers)
	ctrl.SolarFeedDrivers = solarFeedDriversFrom(cfg.Drivers)
	ctrl.DriverLimits = driverLimitsFrom(cfg.ModbusControlDrivers(), cfg.Batteries, cfg.Planner)
	// Per-phase fuse params for the per-phase clamp inside applyFuseGuard
	// + forceFuseDischarge. Reads l1_a/l2_a/l3_a from the meter driver
	// when SiteFuseAmps > 0; otherwise the per-phase clamp is disabled.
	ctrl.SiteFuseAmps = cfg.Fuse.MaxAmps
	ctrl.SiteFuseVoltage = cfg.Fuse.Voltage
	ctrl.SiteFusePhases = cfg.Fuse.Phases
	// EffectiveSafetyMarginA resolves nil to the default (0: work to the
	// fuse rating) and keeps any explicit value, 0 included.
	ctrl.SiteFuseSafetyA = cfg.Fuse.EffectiveSafetyMarginA()
	// PV surplus absorber underlay (opt-in). cap == 0 keeps it off.
	ctrl.PVSurplusAbsorbSoCCap = cfg.Site.PVSurplusAbsorbSoCCap
	ctrl.PVSurplusAbsorbThresholdW = cfg.Site.PVSurplusAbsorbThresholdW
	// DC-link protective curtail — opt-in, default off. SoC threshold
	// and margin fall back to dispatch defaults (0.80 / 1000 W) when
	// unset, applied inside ComputePVCurtail.
	ctrl.DCLinkProtectionEnabled = cfg.Site.DCLinkProtectionEnabled
	ctrl.DCLinkProtectionSoCThreshold = cfg.Site.DCLinkProtectionSoCThreshold
	ctrl.DCLinkProtectionMarginW = cfg.Site.DCLinkProtectionMarginW
	// Site export ceiling — opt-in, default off. The fuse guard scales
	// battery discharge back so predicted export stays under max_export_w,
	// protecting inverters that trip below the breaker rating.
	ctrl.MaxExportW = cfg.Site.MaxExportW
	return ctrl
}

// restoredGridTargetW parses the grid target saved in state.db. The Home
// Assistant bridge once stored "NaN" from an MQTT command; restoring that
// would poison the PI setpoint on every boot, so a non-finite value is
// ignored and the configured target stays.
func restoredGridTargetW(v string) (float64, bool) {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// restorePeakLimit puts back the peak-shaving limit saved in state.db. One
// the main fuse no longer allows is left out, so the default stays.
func restorePeakLimit(ctrl *control.State, v string) {
	w, ok := restoredGridTargetW(v)
	if !ok {
		return
	}
	if err := ctrl.SetPeakLimit(w); err != nil {
		slog.Warn("the saved peak limit is not used", "err", err)
	}
}

// energyDispatchEnabled reports whether planner modes run the
// energy-allocation dispatch. planner.legacy_dispatch: true is the only way
// back to the PI-on-grid-target path, and a config without a planner section
// takes the default. Boot and hot reload both read it here so a reload cannot
// leave a site on a path a fresh boot would not choose.
func energyDispatchEnabled(cfg *config.Config) bool {
	return cfg.Planner == nil || !cfg.Planner.LegacyDispatch
}

// replacedModes maps stored control modes FTW no longer resumes to the mode
// it boots into instead. Priority held every battery at its measured power,
// because nothing ever set its battery order, and weighted split equally
// because nothing set its weights. planner_self and planner_cheap are
// removed planner modes; passive arbitrage took over from both and, like
// them, never sells from the battery. With the planner off they become
// self-consumption, since no plan would drive them. A restored old backup
// comes through here too.
var replacedModes = map[string]control.Mode{
	"priority":      control.ModeSelfConsumption,
	"weighted":      control.ModeSelfConsumption,
	"planner_self":  control.ModePlannerPassiveArbitrage,
	"planner_cheap": control.ModePlannerPassiveArbitrage,
}

// restoreStoredMode keeps durable modes, but never resumes forced Charge.
// Charge returns to the planner, or Idle if planning is disabled. Removed
// modes become their replacement; unknown values keep the default mode.
func restoreStoredMode(ctrl *control.State, st *state.Store, cfg *config.Config) {
	v, ok := st.LoadConfig("mode")
	if !ok {
		return
	}
	if control.Mode(v) == control.ModeCharge {
		next := control.ModeIdle
		values := map[string]string{}
		if cfg != nil && cfg.Planner != nil && cfg.Planner.Enabled {
			export := config.BatteryExportUnknown
			if e, valid := config.ParseBatteryExport(cfg.Planner.BatteryExport); valid {
				export = e
			}
			storedExport, _ := st.LoadConfig(config.StateKeyBatteryExport)
			if e, valid := config.ParseBatteryExport(storedExport); valid {
				export = e
			}
			next = control.Mode(export.PlannerModeKey())
			// Keep unknown as unknown. Otherwise the later preference
			// migration would infer a refusal from the new passive mode.
			values[config.StateKeyBatteryExport] = string(export)
		}
		ctrl.Mode = next
		values["mode"] = string(next)
		if err := st.SaveConfigValues(values); err != nil {
			slog.Warn("could not save the mode after ending manual Charge at restart", "mode", next, "err", err)
		}
		slog.Info("manual Charge ended at restart", "previous_mode", v, "mode", next)
		return
	}
	next, replaced := replacedModes[v]
	if !replaced {
		if m := control.Mode(v); control.IsValidMode(m) {
			ctrl.Mode = m
		}
		return
	}
	values := map[string]string{}
	if next.IsPlannerMode() {
		if cfg == nil || cfg.Planner == nil || !cfg.Planner.Enabled {
			next = control.ModeSelfConsumption
		}
		// Neither removed mode sold from the battery. Keep that answer, or
		// the replacement would derive "unknown" and ask the household to
		// allow selling again. A stored or configured answer still wins.
		storedExport, _ := st.LoadConfig(config.StateKeyBatteryExport)
		_, stored := config.ParseBatteryExport(storedExport)
		if !stored && (cfg == nil || cfg.Planner == nil || cfg.Planner.BatteryExport == "") {
			values[config.StateKeyBatteryExport] = string(config.BatteryExportNotAllowed)
		}
	}
	values["mode"] = string(next)
	ctrl.Mode = next
	if err := st.SaveConfigValues(values); err != nil {
		slog.Warn("the stored control mode is no longer used; running its replacement, but it could not be saved",
			"stored", v, "mode", next, "err", err)
		return
	}
	slog.Warn("the stored control mode is no longer used; running and saving its replacement", "stored", v, "mode", next)
}
