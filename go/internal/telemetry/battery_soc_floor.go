package telemetry

import (
	"encoding/json"
	"time"
)

// A battery's own minimum charge levels are the settings its device holds and
// enforces: below the on-grid one the inverter does not discharge, and below
// the off-grid one it cuts the backup output. Drivers send them as
// min_soc_on_grid_fract and min_soc_off_grid_fract on the battery reading,
// 0..1, read from the device and re-read by the driver (srcfl/device-drivers
// docs/WRITING_A_DRIVER.md, "The battery's own minimum charge level").
//
// They are the device's own numbers and never defaults: a driver that cannot
// read them leaves them out, and Core then uses the config and says so.

// BatterySoCFloorHold is how long a minimum outlives readings that no longer
// carry it. A driver re-reads these slowly and may skip them on a poll; the
// device setting does not change in a few seconds. Past the hold the value is
// unknown, not stale-but-trusted, so Core falls back to its config instead of
// planning to a setting nobody has confirmed.
const BatterySoCFloorHold = 5 * time.Minute

// SoCFloorOnGridNow is the battery's own minimum with the grid present, 0..1,
// while the reading is current (BatterySoCMaxAge) and the minimum was
// reported within BatterySoCFloorHold.
func (r *DerReading) SoCFloorOnGridNow(now time.Time) (float64, bool) {
	if r == nil {
		return 0, false
	}
	return floorNow(r.SoCFloorOnGrid, r.SoCFloorOnGridAt, r.UpdatedAt, now)
}

// SoCFloorOffGridNow is the same for the minimum the device keeps while it
// feeds the house on its own.
func (r *DerReading) SoCFloorOffGridNow(now time.Time) (float64, bool) {
	if r == nil {
		return 0, false
	}
	return floorNow(r.SoCFloorOffGrid, r.SoCFloorOffGridAt, r.UpdatedAt, now)
}

func floorNow(v *float64, at, updated, now time.Time) (float64, bool) {
	if v == nil || now.Sub(updated) > BatterySoCMaxAge || now.Sub(at) > BatterySoCFloorHold {
		return 0, false
	}
	return *v, true
}

// parseSoCFloors reads the two minimums. Each is reported only when it is
// present, finite and in 0..1 (a floor of 1 would leave nothing to use).
func parseSoCFloors(data json.RawMessage) (onGrid, offGrid *float64) {
	if len(data) == 0 {
		return nil, nil
	}
	var d struct {
		OnGrid  *float64 `json:"min_soc_on_grid_fract"`
		OffGrid *float64 `json:"min_soc_off_grid_fract"`
	}
	if json.Unmarshal(data, &d) != nil {
		return nil, nil
	}
	return validFloor(d.OnGrid), validFloor(d.OffGrid)
}

func validFloor(v *float64) *float64 {
	if v == nil || !finite(*v) || *v < 0 || *v >= 1 {
		return nil
	}
	out := *v
	return &out
}

// socFloorsFor is the pair a new battery reading carries: the ones in its
// data, else the previous reading's while within BatterySoCFloorHold.
func socFloorsFor(data json.RawMessage, prev *DerReading, now time.Time) (on, off *float64, onAt, offAt time.Time) {
	on, off = parseSoCFloors(data)
	if on != nil {
		onAt = now
	} else if prev != nil && prev.SoCFloorOnGrid != nil && now.Sub(prev.SoCFloorOnGridAt) <= BatterySoCFloorHold {
		on, onAt = prev.SoCFloorOnGrid, prev.SoCFloorOnGridAt
	}
	if off != nil {
		offAt = now
	} else if prev != nil && prev.SoCFloorOffGrid != nil && now.Sub(prev.SoCFloorOffGridAt) <= BatterySoCFloorHold {
		off, offAt = prev.SoCFloorOffGrid, prev.SoCFloorOffGridAt
	}
	return on, off, onAt, offAt
}
