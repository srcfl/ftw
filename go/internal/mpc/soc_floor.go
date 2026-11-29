package mpc

// A slot's SoC floor (Slot.SoCFloor) holds energy back for a need the owner
// stated, such as a backup reserve or a battery goal, apart from the
// operating band SoCMin..SoCMax. It is checked at the end of each slot: a
// battery may not end a slot under its floor and under where it began it. So
// a battery above the floor stops at it, and one under it may charge or hold
// but not discharge. A floor can therefore never make a plan infeasible, and
// a start under it needs no clamp: the planner plans from the real energy,
// so a battery that has not reached its floor is not taken to hold it.

// floorWorsens reports whether a slot that starts at SoC from and ends at to
// discharges under its floor.
func floorWorsens(from, to, floor, tolerance float64) bool {
	return to < floor-tolerance && to < from-tolerance
}

// slotLowerSoC is the lowest SoC a slot may end at from a start above it:
// the higher of the operating floor and the slot's own.
func slotLowerSoC(slot Slot, p Params) float64 {
	return max(p.SoCMin, slot.SoCFloor)
}

// addStorageMinEnergySchedule puts the slots' floors on the wire of a worker
// that announces storage_min_energy_schedule, as each storage's lowest
// energy per slot. The fleet's energy above its storages' own minimums is
// shared in proportion to each storage's room between its minimum and
// maximum, so the shares add up to the fleet floor and none passes its
// maximum. A request whose slots have no floor above the storages' minimums
// is left as it was.
func addStorageMinEnergySchedule(request *externalRequest, slots []Slot, p Params) {
	var minWh, maxWh float64
	for _, s := range request.Storages {
		minWh += s.MinEnergyWh
		maxWh += s.MaxEnergyWh
	}
	room := maxWh - minWh
	if room <= 0 || p.CapacityWh <= 0 || len(request.Slots) != len(slots) {
		return
	}
	shares := make([]float64, len(slots))
	raised := false
	for t, slot := range slots {
		shares[t] = min(1, max(0, (slot.SoCFloor*p.CapacityWh-minWh)/room))
		raised = raised || shares[t] > 0
	}
	if !raised {
		return
	}
	for i := range request.Storages {
		s := &request.Storages[i]
		s.MinEnergyWhBySlot = make([]float64, len(slots))
		for t, share := range shares {
			s.MinEnergyWhBySlot[t] = s.MinEnergyWh + share*(s.MaxEnergyWh-s.MinEnergyWh)
		}
	}
}
