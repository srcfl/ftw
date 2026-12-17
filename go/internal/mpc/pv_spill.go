package mpc

import (
	"fmt"
	"math"
	"strings"
)

// PV beyond what the battery, the loads and the export limit can take is
// spill. On a site where Core cannot curtail PV, the inverter's own export
// limit or AC rating cuts it, and Core's live PV export guard reports any
// rest. A plan carries it in Action.PVSpillW and keeps GridW at the limit,
// so no plan schedules export past the limit, and a forecast peak larger
// than the battery no longer makes the whole plan infeasible.

// spillW is the export past the slot's export limit at grid flow gridW (W).
// Zero when the slot has no export limit.
func (l PowerLimits) spillW(gridW float64) float64 {
	if l.MaxExportW <= 0 {
		return 0
	}
	return max(0, -gridW-l.MaxExportW)
}

// setSpillGridW gives a the grid flow gridW, held at the slot's export limit,
// and counts the rest as spill. Core's reserve builder uses it; its battery
// already takes all it can whenever export would pass the limit.
func setSpillGridW(a *Action, l PowerLimits, gridW float64) {
	const reason = " · PV above export limit"
	a.PVSpillW, a.GridW = 0, gridW
	a.Reason = strings.TrimSuffix(a.Reason, reason)
	// A battery that takes exactly the export limit's ask leaves float
	// residue, not spill.
	if spillW := l.spillW(gridW); spillW > 1e-6 {
		a.PVSpillW, a.GridW = spillW, gridW+spillW
		a.Reason += reason
	}
}

// spillPenaltyOreKwh puts a kWh of spill above anything the horizon's
// prices, credits, bonuses and wear price can pay for one. The DP then keeps
// battery room for a PV peak whenever any plan can, even when a negative
// price would pay it to fill the battery early or the wear price would keep
// it from discharging first, and spills only the rest.
func spillPenaltyOreKwh(slots []Slot, p Params) float64 {
	price := 0.0
	for _, s := range slots {
		price = max(price, math.Abs(s.PriceOre), math.Abs(SlotExportPriceOre(s, p)))
	}
	// House import costs up to three times its price in the self-consumption
	// modes (strictSCBiasOre). A kWh of room moves at most 1/η² kWh elsewhere,
	// which the factor 2 covers for any efficiency above 0.71.
	credits := math.Abs(p.TerminalSoCPrice) + math.Abs(p.PVChargeBonusOreKwh) +
		math.Abs(p.MinArbitrageSpreadOreKwh) + math.Abs(p.BatteryWearOreKwh)
	return 2*(3*price+credits) + 1
}

// validateSpill accepts PV spill only at the export limit and only while
// every battery takes all it can: full charge power, or full at the end of
// the slot. A single battery is full at the slot's ceiling. A plan that spills while a battery could still charge would push
// export past the limit on a site whose inverter does not cut it.
func validateSpill(slot Slot, p Params, a Action, socEnd float64, storageEnergyWh map[string]float64) error {
	if a.PVSpillW < 0 || a.PVSpillW > -slot.PVW+2 {
		return fmt.Errorf("pv_spill_w %.3f exceeds forecast generation %.3f", a.PVSpillW, -slot.PVW)
	}
	if a.PVSpillW <= solverGridLimitToleranceW {
		return nil
	}
	if a.PVCurtailActive {
		return fmt.Errorf("pv_spill_w %.3f beside planned curtailment", a.PVSpillW)
	}
	if slot.Limits.MaxExportW <= 0 || math.Abs(a.GridW+slot.Limits.MaxExportW) > solverGridLimitToleranceW {
		return fmt.Errorf("pv_spill_w %.3f while grid_w %.3f is not at the export limit", a.PVSpillW, a.GridW)
	}
	if len(p.Storages) > 0 && len(a.StoragePowerW) > 0 {
		for _, s := range p.Storages {
			if a.StoragePowerW[s.ID] < s.MaxChargeW-2 && storageEnergyWh[s.ID] < s.MaxEnergyWh-max(1, s.CapacityWh*0.0002) {
				return fmt.Errorf("pv_spill_w %.3f while storage %s can still charge", a.PVSpillW, s.ID)
			}
		}
		return nil
	}
	if p.CapacityWh > 0 && a.BatteryW < p.MaxChargeW-2 && socEnd < slotUpperSoC(slot, p)-0.0002 {
		return fmt.Errorf("pv_spill_w %.3f while the battery can still charge", a.PVSpillW)
	}
	return nil
}
