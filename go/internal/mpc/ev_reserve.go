package mpc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
)

// coreReservePlan retains an EV departure schedule when the worker is
// unavailable. It uses exact energy, legal on-power and idle/charge pulses;
// optional home-battery trading must not consume the car's available headroom.
// The service still validates the complete plan before publication.
func coreReservePlan(ctx context.Context, slots []Slot, p Params) (Plan, error) {
	if err := coreDPModelError(p); err != nil {
		return Plan{}, err
	}
	bands, err := reserveBatteryBands(slots, p)
	if err != nil {
		return Plan{}, err
	}
	loads := p.activeLoadpoints()
	var lp *LoadpointSpec
	if len(loads) == 1 {
		lp = loads[0]
	}
	plan := Plan{GeneratedAtMs: time.Now().UnixMilli(), Mode: p.Mode, HorizonSlots: len(slots), CapacityWh: p.CapacityWh, InitialSoC: p.InitialSoC}
	chargeEff, dischargeEff := p.ChargeEfficiency, p.DischargeEfficiency
	if chargeEff <= 0 {
		chargeEff = .95
	}
	if dischargeEff <= 0 {
		dischargeEff = .95
	}
	energy := p.InitialSoC * p.CapacityWh
	eff, evEnergy, target := .9, 0.0, 0.0
	var steps []float64
	if lp != nil {
		if lp.ChargeEfficiency > 0 {
			eff = lp.ChargeEfficiency
		}
		evEnergy = lp.InitialSoC * lp.CapacityWh
		ceiling := lp.SoCMax
		if ceiling <= lp.SoCMin {
			ceiling = 1
		}
		target = min(lp.TargetSoC, ceiling) * lp.CapacityWh
		steps = lp.normalizedSteps()
	}
	_, importCaps := importHourCapsW(slots, p)
	for i, slot := range slots {
		if err := ctx.Err(); err != nil {
			return Plan{}, err
		}
		hours := slot.DurationHours()
		// The slot's floor and ceiling (soc_floor.go) bound the battery as
		// SoCMin and SoCMax do: past one, it moves no further that way.
		minBatteryW := -min(p.MaxDischargeW, max(0, energy-slotLowerSoC(slot, p)*p.CapacityWh)*dischargeEff/hours)
		maxBatteryW := min(p.MaxChargeW, max(0, slotUpperSoC(slot, p)*p.CapacityWh-energy)/chargeEff/hours)
		// Retain energy for later import peaks and empty capacity for later
		// export peaks. EV charging uses the room left after this reserve.
		minBatteryW = max(minBatteryW, reservePowerForEnergy(bands[i+1].min-energy, hours, chargeEff, dischargeEff))
		roomW := reservePowerForEnergy(bands[i+1].max-energy, hours, chargeEff, dischargeEff)
		house := slot.LoadW + slot.PVW
		capW := math.Inf(1)
		if importCaps != nil {
			capW = importCaps[i]
		}
		// most bounds the battery from above, so it may cover the house.
		chooseBattery := func(peak, most float64) (float64, bool) {
			low, high, exportW := reserveBatteryPowerRange(slot, p, peak)
			low, high = max(low, minBatteryW), min(high, maxBatteryW)
			// Export past the limit is spill once the battery charges at
			// full power or fills (pv_spill.go).
			low = max(low, min(exportW, maxBatteryW))
			if peak > 0 && lp != nil && lp.blocksBatteryToEV() {
				low = max(low, -max(0, house))
				// A pulse the grid cannot carry beside the house with the
				// battery idle would charge on the battery's room.
				if slot.Limits.MaxImportW > 0 && house+peak > slot.Limits.MaxImportW+loadpoint.SitePowerEpsW {
					low = max(low, 0)
				}
			}
			if low > high+1e-7 {
				return 0, false
			}
			// Room kept for a later peak gives way to that charge, and to a
			// battery that cannot reach the room.
			high = max(min(high, roomW), low)
			b := min(max(0, low), high)
			if b > most {
				b = max(low, most)
			}
			if !modeAllows(p.Mode, house, house+b, b) || !modeAllows(p.Mode, house+peak, house+peak+b, b) {
				return 0, false
			}
			return b, true
		}
		peak, battery, average := 0.0, 0.0, 0.0
		battery, ok := chooseBattery(0, math.Inf(1))
		if !ok {
			return Plan{}, fmt.Errorf("slot %d: battery cannot keep the forecast within the site power limits", i)
		}
		need := max(0, target-evEnergy)
		if lp != nil && need > 1e-6 && i <= lp.TargetSlotIdx {
			for j := len(steps) - 1; j > 0; j-- {
				step := steps[j]
				if lp.SurplusOnly && surplusOnlyExceedsHousePV(step, slot.LoadW, slot.PVW) {
					continue
				}
				b, ok := chooseBattery(step, math.Inf(1))
				if !ok {
					continue
				}
				want := min(step, need/(eff*hours))
				if evAverageRoomW(capW, house+b, step) < want && !lp.blocksBatteryToEV() {
					// The hour's import holds the car back: a battery that
					// may cover the car covers the house to make room, never
					// into export.
					if covered, ok := chooseBattery(step, max(-max(0, house), capW-house-want)); ok {
						b = covered
					}
				}
				if b > max(roomW, battery)+1e-7 {
					// The car would take the room kept for a later peak.
					continue
				}
				avg := min(want, evAverageRoomW(capW, house+b, step))
				if !math.IsInf(capW, 1) && (avg <= 1e-6 || b < -solverZeroPowerToleranceW && house+b+avg < -50) {
					// The hour leaves this step no room, or only part of the
					// slot while the battery the step needs drives export.
					continue
				}
				if avg < step && slot.Limits.spillW(house+b) > solverGridLimitToleranceW {
					// Only a whole-slot charge may share a slot with spill:
					// with the car off, export would pass the limit.
					continue
				}
				peak, battery, average = step, b, avg
				break
			}
		}
		evEnergy += average * eff * hours
		energy += loadpoint.BatteryEnergyDeltaWh(battery, hours, chargeEff, dischargeEff)
		a := Action{ExecutionStartMs: slot.ExecutionStartMs, SlotStartMs: slot.StartMs, SlotLenMin: slot.LenMin, PriceOre: slot.PriceOre, SpotOre: slot.SpotOre, PVW: slot.PVW, LoadW: slot.LoadW, BatteryW: battery, SoC: energy / p.CapacityWh, Reason: "Site power reserve"}
		if lp != nil {
			a.LoadpointW, a.LoadpointSoC = average, evEnergy/lp.CapacityWh
			a.LoadpointPowerW = map[string]float64{lp.ID: average}
			a.LoadpointSoCByID = map[string]float64{lp.ID: evEnergy / lp.CapacityWh}
			a.LoadpointMaxPowerW = map[string]float64{lp.ID: peak}
			a.Reason = "EV deadline reserve"
		}
		setSpillGridW(&a, slot.Limits, house+battery+average)
		a.CostOre = reserveSlotCost(slot, p, a)
		plan.TotalCostOre += a.CostOre
		plan.Actions = append(plan.Actions, a)
	}
	if lp != nil && lp.TargetSoC > 0 && lp.TargetSlotIdx >= 0 && lp.TargetSlotIdx < len(slots) {
		plan.LoadpointShortfallWh = map[string]float64{lp.ID: max(0, target-evEnergy)}
	}
	plan.Solver = &SolverInfo{Engine: "core", Backend: "ev_reserve", Status: "feasible"}
	if lp == nil {
		plan.Solver.Backend = "site_reserve"
	}
	return priceReserveCharging(ctx, slots, p, plan)
}

// min is the energy later import peaks need. max is the room later export
// peaks want; a battery above it spills PV, so max is a goal, not a limit.
type reserveEnergyBand struct{ min, max float64 }

// Work backwards from the operating band. Each interval keeps the energy
// states from which the remaining house forecast can still be served.
func reserveBatteryBands(slots []Slot, p Params) ([]reserveEnergyBand, error) {
	if err := validateSlotChronology(slots); err != nil {
		return nil, err
	}
	chargeEff, dischargeEff := p.ChargeEfficiency, p.DischargeEfficiency
	if chargeEff <= 0 {
		chargeEff = .95
	}
	if dischargeEff <= 0 {
		dischargeEff = .95
	}
	initial := p.InitialSoC * p.CapacityWh
	floor, ceiling := min(initial, p.SoCMin*p.CapacityWh), max(initial, p.SoCMax*p.CapacityWh)
	bands := make([]reserveEnergyBand, len(slots)+1)
	bands[len(slots)] = reserveEnergyBand{floor, ceiling}
	for i := len(slots) - 1; i >= 0; i-- {
		low, high, exportW := reserveBatteryPowerRange(slots[i], p, 0)
		if low > high {
			return nil, fmt.Errorf("slot %d: forecast exceeds the site and battery power limits", i)
		}
		low = max(low, min(exportW, high))
		hours := slots[i].DurationHours()
		bands[i] = reserveEnergyBand{
			max(floor, bands[i+1].min-loadpoint.BatteryEnergyDeltaWh(high, hours, chargeEff, dischargeEff)),
			min(ceiling, bands[i+1].max-loadpoint.BatteryEnergyDeltaWh(low, hours, chargeEff, dischargeEff)),
		}
		if bands[i].min > ceiling+1e-6 {
			return nil, fmt.Errorf("slot %d: battery capacity cannot keep the forecast within the site power limits", i)
		}
		// Room for every export peak and energy for every import peak do
		// not fit: keep the energy and the most room beside it.
		bands[i].max = max(bands[i].max, bands[i].min)
	}
	if initial < bands[0].min-1e-6 {
		return nil, fmt.Errorf("battery charge level cannot cover the forecast within the site power limits")
	}
	return bands, nil
}

func reservePowerForEnergy(deltaWh, hours, chargeEff, dischargeEff float64) float64 {
	if deltaWh < 0 {
		return deltaWh * dischargeEff / hours
	}
	return deltaWh / (chargeEff * hours)
}

// reserveBatteryPowerRange bounds the battery by its power, the import limit
// and the mode. exportW is the charge the export limit asks for with the car
// off; −Inf without a limit. Past what the battery can take, it is spill.
func reserveBatteryPowerRange(slot Slot, p Params, peak float64) (low, high, exportW float64) {
	low, high, exportW = -p.MaxDischargeW, p.MaxChargeW, math.Inf(-1)
	house := slot.LoadW + slot.PVW
	if slot.Limits.MaxExportW > 0 {
		exportW = -slot.Limits.MaxExportW - house
	}
	if slot.Limits.MaxImportW > 0 {
		high = min(high, slot.Limits.MaxImportW-house-peak)
	}
	for _, baseline := range []float64{house, house + peak} {
		switch p.Mode {
		case ModeSelfConsumption:
			low, high = max(low, -max(0, baseline)), min(high, max(0, -baseline))
		case ModeCheapCharge, ModePassiveArbitrage:
			low = max(low, -max(0, baseline))
		}
	}
	return low, high, exportW
}

func setCoreReserveSolver(plan *Plan, p Params, elapsed float64) {
	if plan.Solver == nil {
		plan.Solver = coreSolverInfo(p, elapsed)
	} else {
		plan.Solver.SolveMs = elapsed
	}
}

// Import and export have different prices. Price the two real pulse states,
// not their average grid power when a partial charge crosses zero grid flow.
func reserveSlotCost(slot Slot, p Params, a Action) float64 {
	if len(a.LoadpointMaxPowerW) == 0 {
		return SlotGridCostOre(slot, a.GridW*slot.DurationHours()/1000, p)
	}
	cost := 0.0
	pulseGridW(a, func(share, gridW float64) {
		cost += share * SlotGridCostOre(slot, gridW*slot.DurationHours()/1000, p)
	})
	return cost
}

// pulseGridW calls f with each pulse state's share of the slot and its grid
// flow. Without a pulse the slot is one state at its mean flow.
func pulseGridW(a Action, f func(share, gridW float64)) {
	pulseStates(a, func(share, gridW, _ float64) { f(share, gridW) })
}

// pulseStates is pulseGridW with each state's midpoint in the slot, 0 to 1.
// A loadpoint with an on-power charges at it in the states whose midpoint is
// below its average over its on-power, and not in the rest; any other
// loadpoint charges at its average throughout (loadpointPulseW).
func pulseStates(a Action, f func(share, gridW, midpoint float64)) {
	if len(a.LoadpointMaxPowerW) == 0 {
		f(1, a.GridW, 0.5)
		return
	}
	cuts := []float64{0, 1}
	totalAverage := 0.0
	for id, peak := range a.LoadpointMaxPowerW {
		average := a.LoadpointPowerW[id]
		totalAverage += average
		if peak > 0 && average > 0 && average < peak {
			cuts = append(cuts, average/peak)
		}
	}
	slices.Sort(cuts)
	for i := 1; i < len(cuts); i++ {
		midpoint := (cuts[i-1] + cuts[i]) / 2
		grid := a.GridW - totalAverage
		for id, peak := range a.LoadpointMaxPowerW {
			if peak > 0 && a.LoadpointPowerW[id]/peak > midpoint {
				grid += peak
			}
		}
		f(cuts[i]-cuts[i-1], grid, midpoint)
	}
}

// loadpointPulseW is the power of a loadpoint whose average over the slot is
// averageW, in the pulse state at midpoint (pulseStates).
func loadpointPulseW(a Action, id string, averageW, midpoint float64) float64 {
	peak, pulsed := a.LoadpointMaxPowerW[id]
	switch {
	case !pulsed:
		return averageW
	case peak > 0 && averageW/peak > midpoint:
		return peak
	default:
		return 0
	}
}

// Check the minimum and maximum simultaneous EV draw. Full-interval charges
// never contribute an off state; partial charges may start or stop together.
// Both endpoints must respect the site limit and the battery/PV policies.
func validateEVPulse(slot Slot, p Params, a Action, pvW float64, vehicleRules bool) error {
	if len(a.LoadpointMaxPowerW) == 0 {
		return nil
	}
	loads := p.activeLoadpoints()
	if len(loads) != len(a.LoadpointMaxPowerW) {
		return fmt.Errorf("EV pulse must retain every loadpoint")
	}
	minEV, maxEV, solarPeak := 0.0, 0.0, 0.0
	var carRoom error
	for i, lp := range loads {
		peak, ok := a.LoadpointMaxPowerW[lp.ID]
		average, hasAverage := a.LoadpointPowerW[lp.ID]
		if !ok || !hasAverage || !finite(peak) || !finite(average) || average < 0 || peak < 0 {
			return fmt.Errorf("invalid EV pulse identity or power")
		}
		if average <= 1e-7 {
			average = 0
		}
		if peak <= 1e-7 {
			peak = 0
		}
		if peak < average || (average == 0 && peak != 0) {
			return fmt.Errorf("invalid EV pulse identity or power")
		}
		if i == 0 && math.Abs(a.LoadpointW-average) > 1e-6 {
			return fmt.Errorf("EV pulse average disagrees with loadpoint allocation")
		}
		maxEV += peak
		if average == peak {
			minEV += peak
		}
		if lp.SurplusOnly {
			solarPeak += peak
		}
		if vehicleRules && peak > 0 && lp.blocksBatteryToEV() {
			if loadpoint.BatteryDischargeFeedsEV(a.BatteryW, peak, slot.LoadW, pvW) {
				return fmt.Errorf("battery discharge feeds EV pulse")
			}
			if loadpoint.BatteryDischargeFeedsEVUnderImport(a.BatteryW, peak, slot.LoadW, pvW, slot.Limits.MaxImportW) {
				carRoom = errPulseCarRoom
			}
		}
	}
	if surplusOnlyExceedsHousePV(solarPeak, slot.LoadW, pvW) {
		return fmt.Errorf("EV pulses exceed PV surplus")
	}
	for _, power := range []float64{minEV, maxEV} {
		baseline := slot.LoadW + pvW + power
		grid := baseline + a.BatteryW
		if (slot.Limits.MaxImportW > 0 && grid > slot.Limits.MaxImportW+solverGridLimitToleranceW) || (slot.Limits.MaxExportW > 0 && grid < -slot.Limits.MaxExportW-solverGridLimitToleranceW) {
			return fmt.Errorf("EV pulse violates instantaneous grid limit")
		}
		if !modeAllows(p.Mode, baseline, grid, a.BatteryW) {
			return fmt.Errorf("EV pulse violates mode")
		}
		if vehicleRules && power > 0 && a.BatteryW < 0 && grid < -50 {
			return fmt.Errorf("EV pulse charges during battery export")
		}
	}
	return carRoom
}

// errPulseCarRoom is an EV pulse that keeps every rule but one: the battery
// covers only the house, yet the pulse fits the import limit only beside
// that discharge. validatePlan counts it as a planOverrun.
var errPulseCarRoom = errors.New("battery discharge makes the import room for an EV pulse")
