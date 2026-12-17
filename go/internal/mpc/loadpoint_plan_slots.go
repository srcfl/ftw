package mpc

import (
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/gridcost"
)

// LoadpointSlot is one slot in which the plan charges a loadpoint.
type LoadpointSlot struct {
	// Start is the slot's execution start and End its end. The slot running
	// now keeps its bounds, as in LoadpointPlanWindows.
	Start time.Time
	End   time.Time
	// PowerW is the planned power, averaged over the slot. A Core reserve
	// plan may run the car at its on-power for part of the slot instead.
	PowerW float64
	// GridW is the part of PowerW the site buys from the grid: the import the
	// charge adds while the rest of the plan stays as planned. The rest is
	// the site's own power, which it would otherwise export, spill at its
	// export limit or curtail.
	GridW float64
	// CostOre is what the charge adds to the slot's cost in the plan's own
	// accounting (SlotGridCostOre): import at the slot's import price, and
	// export the site gives up at its export price. Power the site would
	// otherwise spill or curtail costs nothing. NaN when a price is not a
	// number.
	CostOre float64
}

// LoadpointPlanSlots returns the slots ending after now in which the plan
// charges loadpoint id: the slots LoadpointPlanWindows joins into windows and
// counts in its total. Nothing when there is no fresh plan.
func (snapshot PlanSnapshot) LoadpointPlanSlots(id string, now time.Time) []LoadpointSlot {
	var limits map[int64]float64
	var ep gridcost.ExportPricing
	var out []LoadpointSlot
	snapshot.loadpointActions(id, now, func(a Action, powerW float64) {
		if limits == nil {
			limits, ep = exportLimitsByStart(snapshot.slots), exportPricingFromParams(snapshot.params)
		}
		gridW, costOre := loadpointSlotCost(a, id, powerW, limits[a.SlotStartMs], ep)
		out = append(out, LoadpointSlot{
			Start:  time.UnixMilli(a.ExecutionStart()),
			End:    time.UnixMilli(a.SlotStartMs + int64(a.SlotLenMin)*60*1000),
			PowerW: powerW, GridW: gridW, CostOre: costOre,
		})
	})
	return out
}

// loadpointActions calls f with each action ending after now in which the
// plan charges loadpoint id, and the power it plans there. Nothing when there
// is no fresh plan: the same MaxPlanAge cutoff as SlotDirectiveAt, because a
// stale plan must not promise start times.
func (snapshot PlanSnapshot) loadpointActions(id string, now time.Time, f func(a Action, powerW float64)) {
	if snapshot.Outdated || id == "" {
		return
	}
	p := snapshot.Plan
	if p == nil || time.Since(time.UnixMilli(p.GeneratedAtMs)) > MaxPlanAge {
		return
	}
	nowMs := now.UnixMilli()
	for _, a := range p.Actions {
		if a.SlotStartMs+int64(a.SlotLenMin)*60*1000 <= nowMs {
			continue
		}
		powerW := 0.0
		if len(a.LoadpointPowerW) > 0 {
			powerW = a.LoadpointPowerW[id]
		} else if id == snapshot.loadpointID {
			powerW = a.LoadpointW
		}
		if powerW > 0 {
			f(a, powerW)
		}
	}
}

// exportLimitsByStart is each slot's export limit by its start. A slot
// without one is left out.
func exportLimitsByStart(slots []Slot) map[int64]float64 {
	out := make(map[int64]float64, len(slots))
	for _, s := range slots {
		if s.Limits.MaxExportW > 0 {
			out[s.StartMs] = s.Limits.MaxExportW
		}
	}
	return out
}

// loadpointSlotCost is the import a loadpoint's charge adds to slot a, and
// what the charge adds to the slot's cost, with the rest of the plan as
// planned. Each pulse state counts on its own, as reserveSlotCost prices
// them, because import and export have different prices. Without the car the
// site would export the power the car takes from the site's own, up to
// maxExportW (0 is no limit), and not at all while the plan curtails PV.
func loadpointSlotCost(a Action, id string, powerW, maxExportW float64, ep gridcost.ExportPricing) (gridW, costOre float64) {
	hours := a.DurationHours()
	pulseStates(a, func(share, g, midpoint float64) {
		carW := loadpointPulseW(a, id, powerW, midpoint)
		floor := math.Inf(-1)
		if maxExportW > 0 {
			floor = -maxExportW
		}
		if a.PVCurtailActive {
			// The plan caps PV at what the site uses, so without the car
			// it caps more instead of exporting more.
			floor = max(floor, min(g, 0))
		}
		without := max(g-carW, min(floor, g))
		gridW += share * (max(0, g) - max(0, without))
		costOre += share * (gridcost.GridCostOre(a.PriceOre, a.SpotOre, g*hours/1000, ep) -
			gridcost.GridCostOre(a.PriceOre, a.SpotOre, without*hours/1000, ep))
	})
	return gridW, costOre
}
