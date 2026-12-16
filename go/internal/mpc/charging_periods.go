package mpc

import (
	"context"
	"math"

	"github.com/srcfl/ftw/go/internal/state"
)

// ChargingPeriods describes a preference, after deadline energy and physical
// reserves. It never delays Core safety, manual stop, or charge completion.
// StartCostOre is part of the optimizer preference, not the electricity bill.
type ChargingPeriods struct {
	MinChargeSeconds     float64 `json:"min_charge_seconds"`
	StartCostOre         float64 `json:"start_cost_ore"`
	InitialCharging      bool    `json:"initial_charging"`
	InitialChargeSeconds float64 `json:"initial_charge_seconds"`
}

// DefaultChargingPeriods favors runs of at least five minutes. A final
// top-up may be shorter. The service sets the cost of a start, from the
// plan's own prices and weather (priceChargeStarts).
func DefaultChargingPeriods(charging bool, seconds float64) ChargingPeriods {
	return ChargingPeriods{MinChargeSeconds: 300,
		InitialCharging: charging, InitialChargeSeconds: min(300, max(0, seconds))}
}

// The energy an extra charging start must save. A car spends some on every
// start, and more in the cold, where it heats its battery before it charges.
// Counted in kWh it means the same in every currency and at every price.
// The values come from three cars' charges over six years, -15 to 33 C.
const (
	chargeStartKWh        = 0.05
	chargeStartColdKWh    = 0.03 // more per degree below chargeStartColdBelowC
	chargeStartColdBelowC = 5.0
)

// chargeStartEnergyKWh is the energy an extra start must save at an outdoor
// temperature.
func chargeStartEnergyKWh(tempC float64) float64 {
	return chargeStartKWh + chargeStartColdKWh*max(0, chargeStartColdBelowC-tempC)
}

// priceChargeStarts sets each car's start cost: the energy a start must save
// at the plan's mean import price, in the minor unit the prices use. The
// temperature is the forecast's mean until the car leaves, or over the whole
// plan. Without a forecast the cost is that of a mild day.
func priceChargeStarts(loads []*LoadpointSpec, slots []Slot, forecasts []state.ForecastPoint) {
	price := max(0, horizonMeanPrice(slots))
	for _, lp := range loads {
		if lp == nil || lp.Charging.MinChargeSeconds <= 0 {
			continue
		}
		until := slots
		if last := lp.deadlineSlot(len(slots)); last >= 0 {
			until = slots[:last+1]
		}
		tempC, ok := meanForecastTempC(until, forecasts)
		if !ok {
			tempC = chargeStartColdBelowC
		}
		lp.Charging.StartCostOre = chargeStartEnergyKWh(tempC) * price
	}
}

// meanForecastTempC is the mean outdoor temperature the forecast gives the
// slots, or false when it covers none of them.
func meanForecastTempC(slots []Slot, forecasts []state.ForecastPoint) (float64, bool) {
	sum, hours := 0.0, 0.0
	for _, slot := range slots {
		if _, row := lookupCloudInput(forecasts, slot.StartMs); row != nil && row.TempC != nil && finite(*row.TempC) {
			sum += *row.TempC * slot.DurationHours()
			hours += slot.DurationHours()
		}
	}
	if hours <= 0 {
		return 0, false
	}
	return sum / hours, true
}

// departureMissWh is the least missing energy that counts as a missed
// departure. It follows Energyplan's need rounding (worker/src/fleet.rs,
// model_target): a need of at most 1 Wh, or of at most half of one minimum
// charging run, counts as met. One run stores the smallest allowed step for
// MinChargeSeconds at the charge efficiency Core sends. A car charging at
// plan start keeps the 1 Wh rule: the worker finishes its run exactly.
func (l *LoadpointSpec) departureMissWh() float64 {
	if l.Charging.InitialCharging || l.Charging.MinChargeSeconds <= 0 {
		return 1
	}
	efficiency := l.ChargeEfficiency
	if efficiency <= 0 {
		efficiency = 0.9
	}
	for _, step := range l.normalizedSteps() {
		if step > 0 {
			return max(1, step*l.Charging.MinChargeSeconds/3600*efficiency/2)
		}
	}
	return 1
}

func (o *EnergyplanOptimizer) prepareEnergyplanRequest(ctx context.Context, request *externalRequest, slots []Slot, p Params) error {
	// Negotiate against the running worker on every request. Restart or a
	// binary rollback must not inherit a feature learned from another process.
	probeCtx, cancel := context.WithTimeout(ctx, o.cfg.Timeout)
	defer cancel()
	info, err := o.Health(probeCtx)
	if err != nil {
		return err
	}
	if optimizerHasFeature(info, "published_prices") {
		for i := range request.Slots {
			request.Slots[i].Confidence = 0
		}
	}
	// A worker without demand_elapsed_hours gets the demand charges as
	// before: no hour that began before the first slot, each completed day
	// in already_kw. Its budget follows the charges it gets, so a charge with
	// only the hour in progress leaves with its fleet budget.
	if !optimizerHasFeature(info, "demand_elapsed_hours") && hasElapsedDemand(p.DemandCharges) {
		p.DemandCharges = legacyDemandCharges(p.DemandCharges)
		request.DemandCharges = externalDemandCharges(p.DemandCharges)
		if o.timeBudget != nil {
			request.Settings.TimeLimitS = math.Min(o.cfg.Timeout.Seconds()*0.8, o.timeBudget(slots, p).Seconds())
		}
	}
	// A worker without the hours plans past them; Core's check rejects
	// such a plan and uses its own. The worker plans the hours in its fleet
	// model, with the demand charges' budget.
	if optimizerHasFeature(info, "hourly_import_caps") && len(slots) > 0 {
		for _, h := range p.ImportHours {
			if importHourPlannedH(slots, h) > 0 {
				request.HourlyImportCaps = append(request.HourlyImportCaps, externalImportCap{
					StartMs: h.StartMs, EndMs: h.EndMs, MaxMeanW: p.ImportMeanW, ElapsedImportWh: h.ElapsedImportWh})
			}
		}
		if len(request.HourlyImportCaps) > 0 {
			request.Settings.TimeLimitS = math.Min(o.cfg.Timeout.Seconds()*0.8, energyplanBudget(slots, p, true).Seconds())
		}
	}
	// A worker without the feature plans each slot at the configured
	// limits, as before; Core's own planner still holds the learned ones.
	if optimizerHasFeature(info, "storage_slot_limits") {
		addStorageSlotLimits(request, slots, p)
	}
	// A worker without the feature plans to each storage's constant
	// minimum; Core's check rejects a plan under a slot's floor and uses
	// its own.
	if optimizerHasFeature(info, "storage_min_energy_schedule") {
		addStorageMinEnergySchedule(request, slots, p)
	}
	// A worker without the feature plans to each storage's constant
	// maximum; Core's check rejects a plan over a slot's ceiling.
	if optimizerHasFeature(info, "storage_max_energy_schedule") {
		addStorageMaxEnergySchedule(request, slots, p)
	}
	// A worker without the feature plans as if no slot had a target; Core
	// reports the shortfall its plan leaves.
	if optimizerHasFeature(info, "storage_energy_targets") {
		addStorageEnergyTargets(request, slots, p)
	}
	loads := p.activeLoadpoints()
	needed := false
	for _, lp := range loads {
		needed = needed || lp.Charging.MinChargeSeconds > 0 || lp.Charging.StartCostOre > 0
	}
	if !needed {
		return nil
	}
	if !optimizerHasFeature(info, "charging_periods") {
		return nil
	}
	byID := make(map[string]ChargingPeriods, len(loads))
	for _, lp := range loads {
		byID[lp.ID] = lp.Charging
	}
	for i := range request.FlexLoads {
		c := byID[request.FlexLoads[i].ID]
		request.FlexLoads[i].Charging = &c
	}
	return nil
}
