package main

import (
	"log/slog"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/sitelogic"
)

// batteryPowerLimits resolves limits for both planning and dispatch, at boot
// and on config reload. Missing ratings use dispatch's existing 5 kW default:
// battery energy capacity alone does not establish a safe power rating.
func batteryPowerLimits(d config.Driver, b config.Battery) control.PowerLimits {
	limits, warnings := sitelogic.BatteryPowerLimits(d.MaxChargeW, d.MaxDischargeW, b.MaxChargeW, b.MaxDischargeW)
	logBatteryLimitWarnings(d.Name, limits, warnings)
	return limits
}

// logBatteryLimitWarnings logs the battery overrides sitelogic ignored.
func logBatteryLimitWarnings(driver string, limits control.PowerLimits, warnings []sitelogic.LimitWarning) {
	for _, w := range warnings {
		if w.BothZero {
			slog.Warn("battery: ignoring both-zero overrides; retaining driver limits or the dispatch default",
				"driver", driver, "max_charge_w", limits.MaxChargeW, "max_discharge_w", limits.MaxDischargeW)
			continue
		}
		slog.Warn("battery: ignoring negative power limit; retaining driver limit or the dispatch default",
			"driver", driver, "field", w.Field, "value", w.Value, "retained_w", w.RetainedW)
	}
}
