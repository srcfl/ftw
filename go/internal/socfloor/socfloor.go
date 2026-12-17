// Package socfloor decides which minimum charge level FTW works with for a
// battery, and says where the number came from.
//
// A battery's inverter holds minimum charge levels of its own and enforces
// them: below the on-grid one it does not discharge, below the off-grid one
// it cuts the backup output. When its driver reports them they are the
// source of truth and override the config, so FTW and the inverter cannot
// drift apart. The config is only a fallback for an inverter whose driver
// does not report them. With neither there is no number: the value is
// unknown, and each consumer keeps the behaviour it had before this
// existed. Nothing here invents a default.
package socfloor

// Source says where a floor came from.
type Source string

const (
	// SourceInverter: read from the inverter by its driver.
	SourceInverter Source = "inverter"
	// SourceConfig: the owner's config, because the driver reported nothing.
	SourceConfig Source = "config"
	// SourceUnknown: neither; there is no number.
	SourceUnknown Source = "unknown"
)

// CoreDischargeFloor is where Core stops a battery's discharge on its own,
// whatever lower level an inverter allows. Only the owner's own choice goes
// under it (CoreFloor).
const CoreDischargeFloor = 0.05

// CoreFloor is where Core stops a battery's discharge in every mode, given the
// planner's floor for it: CoreDischargeFloor, or the planner's when the owner
// chose a lower one, down to 0. Dispatch clamps to it
// (control.PowerLimits.hardSoCFloor) and the planner plans to the same level,
// so a plan never books energy dispatch will not deliver. It lives here, in a
// package both import, so the two cannot drift apart.
func CoreFloor(planner float64) float64 {
	return min(max(planner, 0), CoreDischargeFloor)
}

// MismatchTolerance is how far the config may differ from the inverter before
// FTW calls them different. Inverters hold whole percents, so any real
// difference is at least 0.01; half of that absorbs float noise.
const MismatchTolerance = 0.005

// Floor is one minimum charge level, 0..1, with its source.
type Floor struct {
	// Fract is the level FTW works with. Meaningful only when Source is not
	// SourceUnknown.
	Fract  float64
	Source Source
	// Config is what the config says, when it says anything, so a client can
	// show a config that the inverter overrides.
	Config *float64
	// Mismatch is true when the inverter reports a level and the config says
	// a different one. The inverter's level is the one in use.
	Mismatch bool
}

// Known reports whether there is a number.
func (f Floor) Known() bool { return f.Source == SourceInverter || f.Source == SourceConfig }

// Resolve picks the level: the inverter's when its driver reported one, else
// the config's, else unknown. A nil pointer means "not set".
func Resolve(device, config *float64) Floor {
	f := Floor{Source: SourceUnknown}
	if config != nil {
		c := *config
		f.Config = &c
	}
	switch {
	case device != nil:
		f.Fract, f.Source = *device, SourceInverter
		if config != nil {
			d := *device - *config
			f.Mismatch = d > MismatchTolerance || d < -MismatchTolerance
		}
	case config != nil:
		f.Fract, f.Source = *config, SourceConfig
	}
	return f
}

// Battery is one battery's part of the backup energy.
type Battery struct {
	CapacityWh float64
	// SoC is the battery's fresh state of charge, 0..1.
	SoC     float64
	OffGrid Floor
}

// Backup is the energy the batteries hold above their off-grid minimums:
// what the house can draw if the grid goes, down to the level where the
// inverter stops the backup output. It does not count solar and does not
// model the inverter's own losses; dividing by a load and a discharge
// efficiency gives the time.
type Backup struct {
	// UsableWh is summed over the batteries whose off-grid minimum is known.
	UsableWh float64
	// Complete is true when every battery's off-grid minimum is known. With
	// any unknown the energy is a partial figure and no time should be shown.
	Complete bool
}

// BackupEnergy sums the usable backup energy of the given batteries. A battery
// below its minimum counts as zero, not negative.
func BackupEnergy(batteries []Battery) Backup {
	b := Backup{Complete: len(batteries) > 0}
	for _, bat := range batteries {
		if !bat.OffGrid.Known() || bat.CapacityWh <= 0 {
			b.Complete = false
			continue
		}
		if room := bat.SoC - bat.OffGrid.Fract; room > 0 {
			b.UsableWh += room * bat.CapacityWh
		}
	}
	return b
}

// ConfigOnGrid is the on-grid level the config asks for, the fallback for a
// battery whose inverter reports none: the higher of the battery's own
// soc_min and the planner's soc_min (nil means unset, 0 is a level). nil when
// the config sets neither. /api/status and the battery-boost safety check
// both use it, so the app shows the level that is applied.
func ConfigOnGrid(battery, plannerMin *float64) *float64 {
	var on *float64
	if battery != nil {
		v := *battery
		on = &v
	}
	if plannerMin != nil && *plannerMin >= 0 && (on == nil || *plannerMin > *on) {
		v := *plannerMin
		on = &v
	}
	return on
}

// OnGrid resolves a battery's on-grid level from the inverter's value and the
// config chain above.
func OnGrid(device, batteryCfg, plannerMin *float64) Floor {
	return Resolve(device, ConfigOnGrid(batteryCfg, plannerMin))
}
