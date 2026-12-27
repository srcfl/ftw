package mpc

// A slot's SoC floor (Slot.SoCFloor) holds energy back for a need the owner
// stated, such as a backup reserve or a battery goal, apart from the
// operating band SoCMin..SoCMax. It is checked at the end of each slot: a
// battery may not end a slot under its floor and under where it began it. So
// a battery above the floor stops at it, and one under it may charge or hold
// but not discharge. A floor can therefore never make a plan infeasible, and
// a start under it needs no clamp: the planner plans from the real energy,
// so a battery that has not reached its floor is not taken to hold it.
//
// With several batteries, each holds its share of the fleet's floor and
// ceiling (fleetShare), and a plan with a trajectory per battery is judged
// per battery. A fleet rule would not match: a battery above its share
// could then not discharge while another is under its own, and one under
// its ceiling could not charge while another is over its own.

// floorWorsens reports whether a slot that starts at from and ends at to
// discharges under its floor, in SoC or in Wh.
func floorWorsens(from, to, floor, tolerance float64) bool {
	return to < floor-tolerance && to < from-tolerance
}

// ceilingWorsens reports whether a slot that starts at from and ends at to
// charges over its ceiling. A ceiling of 0 is none. One already over it may
// discharge or hold, never charge, so a ceiling cannot make a plan infeasible:
// idle is always allowed. Surplus the battery will not take is exported when
// the mode allows it, and past the export limit it is the existing PV spill.
func ceilingWorsens(from, to, ceiling, tolerance float64) bool {
	if ceiling <= 0 {
		return false
	}
	return to > ceiling+tolerance && to > from+tolerance
}

// slotLowerSoC is the lowest SoC a slot may end at from a start above it:
// the higher of the operating floor and the slot's own.
func slotLowerSoC(slot Slot, p Params) float64 {
	return max(p.SoCMin, slot.SoCFloor)
}

// slotUpperSoC is the highest SoC a slot may charge to: the operating top,
// or the slot's ceiling when that is lower. A ceiling of 0 adds nothing.
func slotUpperSoC(slot Slot, p Params) float64 {
	if slot.SoCCeiling > 0 && slot.SoCCeiling < p.SoCMax {
		return slot.SoCCeiling
	}
	return p.SoCMax
}

// fleetShare is the part, 0..1, of the storages' room between their
// minimums and maximums that a fleet SoC (a slot's floor or target) takes.
// A storage's share of it is its minimum plus that part of its own room, so
// the shares add up to the fleet's and none passes its storage's maximum.
// Zero means the SoC is not above the minimums.
func fleetShare(soc, capacityWh, minWh, maxWh float64) float64 {
	room := maxWh - minWh
	if room <= 0 || capacityWh <= 0 {
		return 0
	}
	return min(1, max(0, (soc*capacityWh-minWh)/room))
}

// storageFloorWh is one storage's floor (or target) in a slot, for a share
// from fleetShare.
func storageFloorWh(share, minWh, maxWh float64) float64 {
	return minWh + share*(maxWh-minWh)
}

// addStorageMinEnergySchedule puts the slots' floors on the wire of a worker
// that announces storage_min_energy_schedule, as each storage's lowest
// energy per slot. A request whose slots have no floor above the storages'
// minimums is left as it was.
func addStorageMinEnergySchedule(request *externalRequest, slots []Slot, p Params) {
	if len(request.Slots) != len(slots) {
		return
	}
	var minWh, maxWh float64
	for _, s := range request.Storages {
		minWh += s.MinEnergyWh
		maxWh += s.MaxEnergyWh
	}
	shares := make([]float64, len(slots))
	raised := false
	for t, slot := range slots {
		shares[t] = fleetShare(slot.SoCFloor, p.CapacityWh, minWh, maxWh)
		raised = raised || shares[t] > 0 || slot.FullCharge
	}
	if !raised {
		return
	}
	for i := range request.Storages {
		s := &request.Storages[i]
		s.MinEnergyWhBySlot = make([]float64, len(slots))
		for t, share := range shares {
			s.MinEnergyWhBySlot[t] = storageFloorWh(share, s.MinEnergyWh, s.MaxEnergyWh)
			if i < len(p.Storages) && p.Storages[i].fullIn(slots[t]) {
				s.MinEnergyWhBySlot[t] = s.MaxEnergyWh
			}
		}
	}
}

// addStorageMaxEnergySchedule puts the slots' ceilings on the wire of a
// worker that announces storage_max_energy_schedule, as each storage's
// highest energy per slot, shared as the floors are. A ceiling under a
// floor sent before it is raised to that floor, since the worker refuses
// a ceiling under a floor. A request whose slots have no ceiling under the
// storages' maximums is left as it was.
func addStorageMaxEnergySchedule(request *externalRequest, slots []Slot, p Params) {
	if len(request.Slots) != len(slots) {
		return
	}
	var minWh, maxWh float64
	for _, s := range request.Storages {
		minWh += s.MinEnergyWh
		maxWh += s.MaxEnergyWh
	}
	shares := make([]float64, len(slots))
	lowered := false
	for t, slot := range slots {
		shares[t] = 1
		if slot.SoCCeiling > 0 {
			shares[t] = fleetShare(slot.SoCCeiling, p.CapacityWh, minWh, maxWh)
		}
		lowered = lowered || shares[t] < 1
	}
	if !lowered {
		return
	}
	for i := range request.Storages {
		s := &request.Storages[i]
		s.MaxEnergyWhBySlot = make([]float64, len(slots))
		for t, share := range shares {
			ceiling := storageFloorWh(share, s.MinEnergyWh, s.MaxEnergyWh)
			if t < len(s.MinEnergyWhBySlot) {
				ceiling = max(ceiling, s.MinEnergyWhBySlot[t])
			}
			s.MaxEnergyWhBySlot[t] = ceiling
		}
	}
}
