package mpc

import (
	"cmp"
	"context"
	"math"
	"slices"
)

// Price the reserve's EV energy without changing its battery trajectory.
// Each slot offers a legal on-power for part of the interval. A slot that
// spills PV offers only whole-slot charges: with the car off, export would
// pass the limit. The car gets the reserve's energy, and more only where
// spill pays for it. This is a bounded improvement to a feasible reserve,
// not a global optimum.
func priceReserveCharging(ctx context.Context, slots []Slot, p Params, reserve Plan) (Plan, error) {
	loads := p.activeLoadpoints()
	// This pass prices energy only; retain the reserve when a demand tariff
	// couples costs across slots. The native planner owns those tariff costs.
	if len(loads) != 1 || len(p.DemandCharges) > 0 {
		return reserve, nil
	}
	lp := loads[0]
	eff := lp.ChargeEfficiency
	if eff <= 0 {
		eff = .9
	}
	energyWh := 0.0
	for i, a := range reserve.Actions {
		energyWh += a.LoadpointW * slots[i].DurationHours() * eff
	}
	if energyWh <= 1e-6 {
		return reserve, nil
	}
	// A whole offer charges for the full slot; a free one takes only PV the
	// slot would spill, so the grid flow stays at the export limit.
	type offer struct {
		index           int
		peakW, unitCost float64
		whole, free     bool
	}
	offers := make([]offer, 0, len(slots))
	steps := lp.normalizedSteps()
	_, importCaps := importHourCapsW(slots, p)
	for i, slot := range slots {
		if err := ctx.Err(); err != nil {
			return Plan{}, err
		}
		if i > lp.TargetSlotIdx {
			break
		}
		battery := reserve.Actions[i].BatteryW
		baseGrid := slot.LoadW + slot.PVW + battery
		hours := slot.DurationHours()
		if spillW := slot.Limits.spillW(baseGrid); spillW > solverGridLimitToleranceW {
			offCost := SlotGridCostOre(slot, (baseGrid+spillW)*hours/1000, p)
			for j := len(steps) - 1; j > 0; j-- {
				peak := steps[j]
				if importCaps != nil && evAverageRoomW(importCaps[i], baseGrid, peak) < peak-1e-6 {
					continue
				}
				probe := Action{BatteryW: battery, LoadpointW: peak,
					LoadpointPowerW:    map[string]float64{lp.ID: peak},
					LoadpointMaxPowerW: map[string]float64{lp.ID: peak}}
				setSpillGridW(&probe, slot.Limits, baseGrid+peak)
				// The car runs the whole slot, so the PV left after spill is
				// the PV the site makes beside it.
				if validateEVPulse(slot, p, probe, slot.PVW+probe.PVSpillW, true) != nil {
					continue
				}
				o := offer{index: i, peakW: peak, whole: true, free: baseGrid+peak <= -slot.Limits.MaxExportW}
				if !o.free {
					onCost := SlotGridCostOre(slot, probe.GridW*hours/1000, p)
					o.unitCost = (onCost - offCost) / (peak * hours * eff)
				}
				offers = append(offers, o)
			}
			continue
		}
		for j := len(steps) - 1; j > 0; j-- {
			peak := steps[j]
			// A half-slot probe checks both the idle and charging endpoints.
			probe := Action{
				BatteryW: battery, GridW: baseGrid + peak/2,
				LoadpointW:         peak / 2,
				LoadpointPowerW:    map[string]float64{lp.ID: peak / 2},
				LoadpointMaxPowerW: map[string]float64{lp.ID: peak},
			}
			if validateEVPulse(slot, p, probe, slot.PVW, true) != nil {
				continue
			}
			offCost := SlotGridCostOre(slot, baseGrid*hours/1000, p)
			onCost := SlotGridCostOre(slot, (baseGrid+peak)*hours/1000, p)
			offers = append(offers, offer{index: i, peakW: peak, unitCost: (onCost - offCost) / (peak * hours * eff)})
			break
		}
	}
	slices.SortStableFunc(offers, func(a, b offer) int { return cmp.Compare(a.unitCost, b.unitCost) })
	priced := reserve
	priced.Actions = append([]Action(nil), reserve.Actions...)
	for i := range priced.Actions {
		a := &priced.Actions[i]
		a.LoadpointW = 0
		a.LoadpointPowerW = map[string]float64{lp.ID: 0}
		a.LoadpointMaxPowerW = map[string]float64{lp.ID: 0}
		a.LoadpointSoCByID = map[string]float64{lp.ID: lp.InitialSoC}
	}
	ceiling := lp.SoCMax
	if ceiling <= lp.SoCMin {
		ceiling = 1
	}
	initialWh := lp.InitialSoC * lp.CapacityWh
	remaining, aboveWh := energyWh, max(0, ceiling*lp.CapacityWh-initialWh-energyWh)
	used := make([]bool, len(slots))
	take := func(o offer, average float64) {
		a := &priced.Actions[o.index]
		a.LoadpointW = average
		a.LoadpointPowerW[lp.ID] = average
		a.LoadpointMaxPowerW[lp.ID] = o.peakW
		remaining -= average * eff * slots[o.index].DurationHours()
		used[o.index] = true
	}
	// Free offers come before any paid one, and each that fit was taken.
	// Rather than pay for the rest, the car takes the smallest free charge
	// that covers it and ends above the reserve's energy, on PV the site
	// would cut, as Core DP charges a car past its goal from spill.
	topUp := func() bool {
		best, bestWh := -1, math.Inf(1)
		for k, o := range offers {
			wh := o.peakW * eff * slots[o.index].DurationHours()
			if o.free && !used[o.index] && wh >= remaining && wh <= remaining+aboveWh && wh < bestWh {
				best, bestWh = k, wh
			}
		}
		if best < 0 {
			return false
		}
		take(offers[best], offers[best].peakW)
		return true
	}
	for _, o := range offers {
		if err := ctx.Err(); err != nil {
			return Plan{}, err
		}
		if remaining <= 1e-6 {
			break
		}
		if used[o.index] {
			continue
		}
		if o.unitCost > 0 && topUp() {
			break
		}
		hours := slots[o.index].DurationHours()
		if o.whole {
			if o.peakW*eff*hours <= remaining+1e-6 {
				take(o, o.peakW)
			}
			continue
		}
		slot, battery := slots[o.index], reserve.Actions[o.index].BatteryW
		baseGrid := slot.LoadW + slot.PVW + battery
		average := min(o.peakW, remaining/(eff*hours))
		if importCaps != nil {
			average = min(average, evAverageRoomW(importCaps[o.index], baseGrid, o.peakW))
			if average <= 1e-6 {
				continue
			}
		}
		// validatePlan judges a car beside a battery that drives export on
		// the slot's mean flow; the half-slot probe saw only the pulse states.
		if battery < -solverZeroPowerToleranceW && baseGrid+average < -50 {
			continue
		}
		take(o, average)
	}
	if remaining > 1e-6 && !topUp() {
		return reserve, nil
	}
	evEnergy := initialWh
	priced.TotalCostOre = 0
	for i := range priced.Actions {
		a := &priced.Actions[i]
		evEnergy += a.LoadpointW * slots[i].DurationHours() * eff
		a.LoadpointSoC = evEnergy / lp.CapacityWh
		a.LoadpointSoCByID[lp.ID] = a.LoadpointSoC
		setSpillGridW(a, slots[i].Limits, slots[i].LoadW+slots[i].PVW+a.BatteryW+a.LoadpointW)
		a.CostOre = reserveSlotCost(slots[i], p, *a)
		priced.TotalCostOre += a.CostOre
	}
	// Price improvements never trade away the reserve's physical guarantees.
	// Keep its independently valid plan if allocation or replay cannot match it.
	if evEnergy-initialWh < energyWh-1e-6 ||
		priced.TotalCostOre >= reserve.TotalCostOre-1e-6 || ValidatePlan(slots, p, &priced) != nil {
		return reserve, nil
	}
	if reserve.Solver != nil {
		info := *reserve.Solver
		info.PolicyVersion = "core-reserve-prices-v1"
		priced.Solver = &info
	}
	return priced, nil
}
