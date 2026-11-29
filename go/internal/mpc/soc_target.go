package mpc

import "math"

// A slot's SoC target (Slot.SoCTarget) is energy the owner needs by a time:
// a battery goal ("80 % by 18:00") or a reserve to refill by its deadline.
// A floor only stops discharge, so it can never make a plan infeasible and
// never makes the planner charge. A target does make it charge: each kWh a
// slot ends under its target costs batteryTargetPenaltyOre in the planner's
// objective, not in the bill. That is more than the horizon pays for any
// kWh, so a plan falls short only where the battery cannot get there in
// time, and the shortfall is what it reports (batteryTargetShortfallWh).
// Being a cost rather than a limit, a target can never make a plan
// infeasible either.
//
// With several batteries, each holds its share of the fleet's target, by
// the same split as the floor (fleetShare).

// batteryTargetPenaltyOre is what a plan pays, in öre per kWh, for each kWh
// a slot ends under its target: ten times the dearest price the horizon
// offers for a kWh either way, and at least 1000 öre. A kWh in the battery
// is worth at most the dearest export or the import it saves, so no
// arbitrage or saving can outweigh the shortfall.
func batteryTargetPenaltyOre(slots []Slot, p Params) float64 {
	dearest := 0.0
	for _, slot := range slots {
		dearest = max(dearest, math.Abs(slot.PriceOre), math.Abs(SlotExportPriceOre(slot, p)))
	}
	if !finite(dearest) {
		return 1000
	}
	return max(1000, 10*dearest)
}

// hasBatteryTarget reports whether any slot carries a target.
func hasBatteryTarget(slots []Slot) bool {
	for _, slot := range slots {
		if slot.SoCTarget > 0 {
			return true
		}
	}
	return false
}

// batteryTargetCostOre is the objective's cost of ending a slot at soc
// against its target.
func batteryTargetCostOre(slot Slot, soc, capacityWh, penaltyOre float64) float64 {
	short := slot.SoCTarget - soc
	if short <= 0 {
		return 0
	}
	return short * capacityWh / 1000 * penaltyOre
}

// batteryTargetShortfallWh is the most a plan's fleet ends any slot under
// its target, in Wh, and the first slot where it does; -1 when every slot
// with a target reaches it.
func batteryTargetShortfallWh(slots []Slot, plan Plan, capacityWh float64) (float64, int) {
	worst, at := 0.0, -1
	for i, slot := range slots {
		if slot.SoCTarget <= 0 || i >= len(plan.Actions) {
			continue
		}
		// The DP's SoC grid lands within a fraction of a percent; less
		// than 1 Wh short is reached.
		if short := (slot.SoCTarget - plan.Actions[i].SoC) * capacityWh; short > max(1, worst) {
			worst, at = short, i
		}
	}
	return worst, at
}

// addStorageEnergyTargets puts the slots' targets on the wire of a worker
// that announces storage_energy_targets, as each storage's energy target
// per slot (0 where a slot has none) and the shortfall penalty. A request
// whose slots have no target above the storages' minimums is left as it
// was.
func addStorageEnergyTargets(request *externalRequest, slots []Slot, p Params) {
	if len(request.Slots) != len(slots) {
		return
	}
	var minWh, maxWh float64
	for _, s := range request.Storages {
		minWh += s.MinEnergyWh
		maxWh += s.MaxEnergyWh
	}
	shares := make([]float64, len(slots))
	set := false
	for t, slot := range slots {
		shares[t] = fleetShare(slot.SoCTarget, p.CapacityWh, minWh, maxWh)
		set = set || shares[t] > 0
	}
	if !set {
		return
	}
	for i := range request.Storages {
		s := &request.Storages[i]
		s.TargetEnergyWhBySlot = make([]float64, len(slots))
		for t, share := range shares {
			if share > 0 {
				s.TargetEnergyWhBySlot[t] = storageFloorWh(share, s.MinEnergyWh, s.MaxEnergyWh)
			}
		}
	}
	penalty := batteryTargetPenaltyOre(slots, p)
	request.Settings.StorageTargetShortfallOreKwh = &penalty
}
