package sitelogic

import "github.com/srcfl/ftw/go/internal/socfloor"

// MaxCommandW is the default per-command power cap (±5 kW), applied when
// a driver has no per-battery override. A deliberate floor-to-conservative
// pick for v0.2x: safer than guessing a driver's headroom wrong. Override
// on a per-driver basis via `config.Driver.max_charge_w` /
// `max_discharge_w` (see PowerLimits + State.DriverLimits, issue #145).
const MaxCommandW = 5000

// PowerLimits holds the per-driver charge/discharge ceiling. The Set fields
// preserve the difference between an omitted limit and an explicit zero: an
// omitted limit uses MaxCommandW, while an explicit zero closes that direction.
// A positive value remains effective without its Set field so existing callers
// that construct PowerLimits directly keep their old behavior.
//
// A per-driver cap higher than the site fuse doesn't buy extra throughput:
// the fuse-guard still scales at the site boundary (#145 safety invariant).
type PowerLimits struct {
	MaxChargeW       float64
	MaxDischargeW    float64
	MaxChargeWSet    bool
	MaxDischargeWSet bool
	// SoCMax is the battery's charge ceiling, 0..1. An unset limit uses 100%.
	SoCMax    float64
	SoCMaxSet bool
	// SoCMin is the owner's discharge floor, 0..1: the higher of the
	// battery's and the planner's soc_min. Core stops at 5 %, unless
	// SoCMinSet says the owner chose a lower planner floor.
	SoCMin    float64
	SoCMinSet bool
}

// SoCFloor is the lowest SoC that planner modes, fuse relief and the hourly
// import limit may discharge to.
func (l PowerLimits) SoCFloor() float64 {
	if (l.SoCMinSet && l.SoCMin >= 0 || l.SoCMin > socfloor.CoreDischargeFloor) && l.SoCMin <= 1 {
		return l.SoCMin
	}
	return socfloor.CoreDischargeFloor
}

// HardSoCFloor is where Core stops a discharge in every mode.
func (l PowerLimits) HardSoCFloor() float64 {
	return socfloor.CoreFloor(l.SoCFloor())
}

// SoCCeiling is the highest SoC dispatch charges to.
func (l PowerLimits) SoCCeiling() float64 {
	if (l.SoCMaxSet || l.SoCMax > 0) && l.SoCMax >= 0 && l.SoCMax <= 1 {
		return l.SoCMax
	}
	return 1
}

// EffectivePowerLimit resolves one direction's limit: an explicit
// non-negative value, else a positive value, else MaxCommandW.
func EffectivePowerLimit(value float64, set bool) float64 {
	if set && value >= 0 {
		return value
	}
	if value > 0 {
		return value
	}
	return MaxCommandW
}

// ChargeCap is the largest charge command, in W.
func (l PowerLimits) ChargeCap() float64 {
	return EffectivePowerLimit(l.MaxChargeW, l.MaxChargeWSet)
}

// DischargeCap is the largest discharge command, in W.
func (l PowerLimits) DischargeCap() float64 {
	return EffectivePowerLimit(l.MaxDischargeW, l.MaxDischargeWSet)
}

// LimitWarning is a battery override BatteryPowerLimits ignored. The
// caller logs it.
type LimitWarning struct {
	// BothZero: both overrides were 0 W, which would close the battery in
	// both directions; both were ignored.
	BothZero bool
	// Field is "max_charge_w" or "max_discharge_w" for a negative
	// override, with its Value and the RetainedW limit kept instead.
	Field     string
	Value     float64
	RetainedW float64
}

// BatteryPowerLimits combines a driver's own power limits (0 = unknown)
// with the owner's battery overrides (nil = not set). Unknown limits fall
// back to MaxCommandW. An override of 0 W closes that direction, unless
// both are 0, which would make the battery useless and is ignored. A
// negative override is ignored.
func BatteryPowerLimits(driverChargeW, driverDischargeW float64, overrideChargeW, overrideDischargeW *float64) (PowerLimits, []LimitWarning) {
	limits := PowerLimits{
		MaxChargeW: MaxCommandW, MaxDischargeW: MaxCommandW,
		MaxChargeWSet: true, MaxDischargeWSet: true,
	}
	if driverChargeW > 0 {
		limits.MaxChargeW = driverChargeW
	}
	if driverDischargeW > 0 {
		limits.MaxDischargeW = driverDischargeW
	}
	if overrideChargeW != nil && *overrideChargeW == 0 && overrideDischargeW != nil && *overrideDischargeW == 0 {
		return limits, []LimitWarning{{BothZero: true}}
	}
	var warnings []LimitWarning
	apply := func(override *float64, limit *float64, field string) {
		if override == nil {
			return
		}
		if *override >= 0 {
			*limit = *override
		} else {
			warnings = append(warnings, LimitWarning{Field: field, Value: *override, RetainedW: *limit})
		}
	}
	apply(overrideChargeW, &limits.MaxChargeW, "max_charge_w")
	apply(overrideDischargeW, &limits.MaxDischargeW, "max_discharge_w")
	return limits, warnings
}
