package mpc

import (
	"time"

	"github.com/srcfl/ftw/go/internal/socfloor"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// withDeviceSoCFloors plans each battery down to the on-grid minimum charge
// level its own inverter reports (telemetry.DerReading.SoCFloorOnGridNow), in
// place of the planner's configured floor. The inverter enforces that level:
// a plan that discharges below it books energy the battery will not give, and
// a plan that holds back more leaves energy unused for no reason. The
// inverter's level is the source of truth, so it can be higher or lower than
// the config's.
//
// A level below Core's own discharge floor (socfloor.CoreFloor) is planned at
// that floor instead: dispatch stops there, so planning lower would book
// energy it will not deliver.
//
// A battery whose driver reports nothing keeps the planner's floor, exactly
// as before. A level that leaves no band under the battery's ceiling is not
// used. Only MinEnergyWh changes; the fleet's SoCMin becomes the
// capacity-weighted minimum, so the Go DP and Energyplan plan to the same
// limit and the storage totals still match.
func withDeviceSoCFloors(p Params, tele *telemetry.Store) Params {
	if tele == nil || len(p.Storages) == 0 || p.CapacityWh <= 0 {
		return p
	}
	now := time.Now()
	storages := append([]StorageAssetSpec(nil), p.Storages...)
	changed := false
	var minWh float64
	for i := range storages {
		s := &storages[i]
		floor, ok := tele.Get(s.ID, telemetry.DerBattery).SoCFloorOnGridNow(now)
		floor = plannedDeviceFloor(floor, p.SoCMin)
		if wh := s.CapacityWh * floor; ok && s.CapacityWh > 0 && wh < s.MaxEnergyWh && wh != s.MinEnergyWh {
			s.MinEnergyWh = wh
			changed = true
		}
		minWh += s.MinEnergyWh
	}
	if !changed {
		return p
	}
	p.Storages = storages
	p.SoCMin = minWh / p.CapacityWh
	return p
}

// plannedDeviceFloor is the level the planner uses for an inverter-reported
// on-grid minimum: that level, but never below Core's own discharge floor
// beside the planner's configured one.
func plannedDeviceFloor(device, planner float64) float64 {
	return max(device, socfloor.CoreFloor(planner))
}
