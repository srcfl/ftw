package control

import (
	"log/slog"
	"maps"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A battery's inverter holds a minimum charge level for the grid-connected
// case and enforces it: below it, it does not discharge. When its driver
// reports it (telemetry.DerReading.SoCFloorOnGridNow) that level is the
// source of truth for the battery's discharge floor and replaces the one
// derived from the config, so FTW never plans or orders below what the
// inverter will do and never holds back more than the inverter would. A
// battery whose driver reports nothing keeps the config's floor exactly as
// before. Off the grid FTW observes only, so the off-grid minimum is shown
// and never used here.
//
// Core still stops its own discharge at hardSoCFloor when the inverter's level
// is lower: that margin is Core's, and only the owner's planner floor lowers it.

// deviceSoCMin is the on-grid minimum a control tick saw for one battery.
type deviceSoCMin struct {
	value       float64 // 0 when none applies
	hasValue    bool    // a value applies (it can be 0)
	unusable    float64 // last level logged as at or above the charge ceiling
	hasUnusable bool
}

// limits is DriverLimits with each battery's reported on-grid minimum applied
// as its SoC floor. It is the map every dispatch read goes through.
func (s *State) limits() map[string]PowerLimits {
	if s.effLimits != nil {
		return s.effLimits
	}
	return s.DriverLimits
}

// configuredLimits is a battery's DriverLimits, with the charge ceiling at
// 100 % while it takes part in a planned full charge (State.FullCharge).
func (s *State) configuredLimits(driver string) PowerLimits {
	lim := s.DriverLimits[driver]
	if _, ok := s.FullCharge[driver]; ok {
		lim.SoCMax, lim.SoCMaxSet = 1, true
	}
	return lim
}

// updateBatteryDeviceSoCMin takes each battery's own on-grid minimum from its
// reading and rebuilds effLimits from the current DriverLimits. A level at or
// above the battery's charge ceiling leaves no band to work in, so it is
// logged once and not used.
func (s *State) updateBatteryDeviceSoCMin(store *telemetry.Store, capacities map[string]float64) {
	// Both maps are replaced, never edited, so a status read that copied the
	// State keeps a consistent view while a tick builds the next one.
	prev := s.batteryDeviceSoCMin
	next := make(map[string]deviceSoCMin, len(capacities))
	now := s.now()
	var eff map[string]PowerLimits
	set := func(name string, lim PowerLimits) {
		if eff == nil {
			eff = maps.Clone(s.DriverLimits)
			if eff == nil {
				eff = map[string]PowerLimits{}
			}
		}
		eff[name] = lim
	}
	for name := range capacities {
		seen := prev[name]
		seen.value, seen.hasValue = 0, false
		if _, ok := s.FullCharge[name]; ok {
			set(name, s.configuredLimits(name))
		}
		if floor, ok := store.Get(name, telemetry.DerBattery).SoCFloorOnGridNow(now); ok {
			lim := s.configuredLimits(name)
			switch {
			case floor < lim.socCeiling():
				seen.value, seen.hasValue = floor, true
				seen.hasUnusable = false
				lim.SoCMin, lim.SoCMinSet = max(floor, lim.hardSoCFloor()), true
				set(name, lim)
			case !seen.hasUnusable || seen.unusable != floor:
				slog.Warn("control: ignoring a battery's own minimum charge level at or above its charge ceiling",
					"driver", name, "min_soc_on_grid_fract", floor, "soc_ceiling", lim.socCeiling())
				seen.unusable, seen.hasUnusable = floor, true
			}
		}
		next[name] = seen
	}
	s.batteryDeviceSoCMin = next
	s.effLimits = eff
}

// SoCFloorInUse is the discharge floor dispatch works with for a battery as of
// the last control tick: the inverter's own on-grid minimum when its driver
// reports one, else the config's, never below Core's own margin. fromDevice
// says which. Status uses it to show the number in force.
func (s *State) SoCFloorInUse(driver string) (floor float64, fromDevice bool) {
	return s.limits()[driver].socFloor(), s.batteryDeviceSoCMin[driver].hasValue
}
