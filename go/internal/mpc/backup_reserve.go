package mpc

import (
	"fmt"
	"math"
	"time"
)

// BackupReserveKind is how the owner states a backup reserve (#2125).
type BackupReserveKind string

const (
	BackupReserveOff BackupReserveKind = "off"
	// BackupReservePercent holds back a share of the fleet's capacity.
	BackupReservePercent BackupReserveKind = "percent"
	// BackupReserveHours holds back what the house draws over the next
	// hours, by the cautious forecast.
	BackupReserveHours BackupReserveKind = "hours"
)

// backupReserveMaxHours bounds an hours reserve to the planning horizon's
// usual reach; more cannot be planned for.
const backupReserveMaxHours = 48

// backupRefillWindow is how long a battery under its reserve has to refill
// it (owner decision on #2125): at the cheapest price, but by this long after
// the shortfall began.
const backupRefillWindow = 12 * time.Hour

// backupShortTolerance is how far under its reserve the fleet may be before
// the refill clock starts. The planners stop a discharge within a grid step
// above the floor and a reading moves a little, so a battery resting at its
// reserve does not start and stop the clock.
const backupShortTolerance = 0.005

// BackupReserve is the owner's stated backup need: energy the batteries
// keep for a power cut, apart from the operating band and from forecast
// caution. It is a durable setting; Off holds nothing back.
type BackupReserve struct {
	Kind BackupReserveKind `json:"kind"`
	// Value is a percent of capacity (0..100) for BackupReservePercent and
	// hours (0..48) for BackupReserveHours.
	Value float64 `json:"value"`
}

// Validate reports whether the reserve can be planned.
func (r BackupReserve) Validate() error {
	switch r.Kind {
	case BackupReserveOff, "":
		return nil
	case BackupReservePercent:
		if !finite(r.Value) || r.Value <= 0 || r.Value > 100 {
			return fmt.Errorf("a percent reserve needs a value above 0 and at most 100")
		}
	case BackupReserveHours:
		if !finite(r.Value) || r.Value <= 0 || r.Value > backupReserveMaxHours {
			return fmt.Errorf("an hours reserve needs a value above 0 and at most %d", backupReserveMaxHours)
		}
	default:
		return fmt.Errorf("kind must be off, percent or hours")
	}
	return nil
}

// Active reports whether the reserve holds anything back.
func (r BackupReserve) Active() bool {
	return (r.Kind == BackupReservePercent || r.Kind == BackupReserveHours) && r.Value > 0
}

// backupReserveFloors is the fleet SoC the reserve holds at the end of each
// slot, or nil when it holds nothing. A percent reserve is the same in every
// slot. An hours reserve holds, above the operating floor, what the house
// draws net of PV over the hours after the slot ends: from `caution`, the
// cautious forecast (load upside, PV downside), counting a surplus slot as
// 0, and through the battery's discharge efficiency. Past the horizon it
// counts the base load with no PV, which errs safe. A slot whose caution
// values are not finite counts the higher of its load and the base load,
// with no PV: an invalid optional input must not reach the point plan
// through its floors. Every floor is finite and within the operating band.
func backupReserveFloors(caution []Slot, p Params, r BackupReserve, baseLoadW float64) []float64 {
	if !r.Active() || p.CapacityWh <= 0 || len(caution) == 0 {
		return nil
	}
	floors := make([]float64, len(caution))
	if r.Kind == BackupReservePercent {
		for t := range floors {
			floors[t] = min(p.SoCMax, max(p.SoCMin, r.Value/100))
		}
		return floors
	}
	eta := p.DischargeEfficiency
	if eta <= 0 || eta > 1 {
		eta = 0.95
	}
	baseLoadW = max(0, baseLoadW)
	if !finite(baseLoadW) {
		baseLoadW = 0
	}
	for t := range caution {
		needWh, left := 0.0, r.Value
		for k := t + 1; left > 1e-9; k++ {
			if k >= len(caution) {
				needWh += baseLoadW * left
				break
			}
			hours := min(left, caution[k].DurationHours())
			if !finite(hours) || hours <= 0 {
				hours = left
			}
			net := caution[k].LoadW + caution[k].PVW
			if !finite(net) {
				net = baseLoadW
				if finite(caution[k].LoadW) {
					net = max(net, caution[k].LoadW)
				}
			}
			needWh += math.Max(0, net) * hours
			left -= hours
		}
		floors[t] = min(p.SoCMax, p.SoCMin+needWh/eta/p.CapacityWh)
		if !finite(floors[t]) {
			floors[t] = p.SoCMax
		}
	}
	return floors
}

// refillSlot is the slot a refill that must be done by `by` targets: the
// first slot that ends at or after it, slot 0 when it has passed, and -1
// when it lies past the horizon.
func refillSlot(slots []Slot, by time.Time) int {
	byMs := by.UnixMilli()
	for i, slot := range slots {
		end, err := checkedSlotEndMs(slot.StartMs, slot.LenMin)
		if err != nil {
			return -1
		}
		if end >= byMs {
			return i
		}
	}
	return -1
}

// ReservePlan is what a plan does for the backup reserve, for the API.
type ReservePlan struct {
	Reserve BackupReserve `json:"reserve"`
	// FloorSoC is the fleet SoC the reserve holds now, at the end of the
	// first slot.
	FloorSoC float64 `json:"floor_soc"`
	// ShortSinceMs is when the fleet fell under its reserve; RefillByMs is
	// when the plan must have refilled it. Zero when the fleet holds it.
	ShortSinceMs int64 `json:"short_since_ms,omitempty"`
	RefillByMs   int64 `json:"refill_by_ms,omitempty"`
	// RefillShortWh is how far under the reserve the plan still ends the
	// refill slot: 0 when it refills in time. In self-consumption the
	// reserve refills from PV only and has no refill target.
	RefillShortWh float64 `json:"refill_short_wh,omitempty"`
	// CostOre is what holding the reserve costs over the plan's horizon,
	// and CostPerDayOre that per 24 hours (reserve_cost.go). Absent until
	// priced, and where Core DP cannot plan the site.
	CostOre       *float64 `json:"cost_ore,omitempty"`
	CostPerDayOre *float64 `json:"cost_per_day_ore,omitempty"`
}

// applyBackupReserve puts the reserve on every slot set the replan plans
// with, and returns what it planned. In a mode that may charge from the
// grid, a fleet under its reserve also gets a refill target at the slot its
// refill is due. Self-consumption keeps the simpler rule (owner decision,
// #2125): the reserve is a floor and PV refills it.
func applyBackupReserve(sets [][]Slot, caution []Slot, p Params, r BackupReserve, baseLoadW float64, shortSince time.Time) *ReservePlan {
	floors := backupReserveFloors(caution, p, r, baseLoadW)
	if floors == nil {
		return nil
	}
	for _, set := range sets {
		for i := range set {
			if i < len(floors) {
				set[i].SoCFloor = floors[i]
			}
		}
	}
	plan := &ReservePlan{Reserve: r, FloorSoC: floors[0]}
	if shortSince.IsZero() {
		return plan
	}
	plan.ShortSinceMs = shortSince.UnixMilli()
	by := shortSince.Add(backupRefillWindow)
	plan.RefillByMs = by.UnixMilli()
	if p.Mode == ModeSelfConsumption {
		return plan
	}
	if t := refillSlot(caution, by); t >= 0 {
		for _, set := range sets {
			if t < len(set) {
				set[t].SoCTarget = max(set[t].SoCTarget, floors[t])
			}
		}
	}
	return plan
}

// reserveRefillShortWh reports how far under the backup reserve's own floor the
// plan ends its refill slot, independent of any separate battery goal target.
func reserveRefillShortWh(slots []Slot, plan Plan, r ReservePlan, mode Mode, capacityWh float64) float64 {
	if r.RefillByMs == 0 || mode == ModeSelfConsumption {
		return 0
	}
	t := refillSlot(slots, time.UnixMilli(r.RefillByMs))
	if t < 0 || t >= len(slots) || t >= len(plan.Actions) {
		return 0
	}
	if short := (slots[t].SoCFloor - plan.Actions[t].SoC) * capacityWh; short > 1 {
		return short
	}
	return 0
}
