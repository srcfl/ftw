package mpc

import (
	"fmt"
	"slices"
	"time"
)

// batteryGoalMaxAhead is how far ahead a battery goal may be due (#2125).
const batteryGoalMaxAhead = 7 * 24 * time.Hour

// BatteryGoal is "at least SoC by By": an owner's, app's or agent's need for
// the batteries, such as a full battery before a planned power cut. It
// carries no reason. Only one is active; a new one replaces it, and it ends
// at By. The planner makes it the target of the slot it is due in, so the
// batteries charge for it at the cheapest time they can; a goal they cannot
// reach shows its shortfall, and the goal is never lowered silently.
type BatteryGoal struct {
	// SoC is the fleet SoC wanted, 0..1. Above the operating band's top it
	// is planned at the top: "full" is SoCMax.
	SoC float64 `json:"soc"`
	// ByMs is when, in Unix ms.
	ByMs int64 `json:"by_ms"`
}

// Validate reports whether the goal can be planned at now.
func (g BatteryGoal) Validate(now time.Time) error {
	if !finite(g.SoC) || g.SoC <= 0 || g.SoC > 1 {
		return fmt.Errorf("soc must be above 0 and at most 1")
	}
	by := time.UnixMilli(g.ByMs)
	if !by.After(now) {
		return fmt.Errorf("by must be in the future")
	}
	if by.Sub(now) > batteryGoalMaxAhead {
		return fmt.Errorf("by must be at most 7 days ahead")
	}
	return nil
}

// GoalPlan is what a plan does for the battery goal, for the API.
type GoalPlan struct {
	Goal BatteryGoal `json:"goal"`
	// PlannedSoC is the SoC the plan aims for: the goal's, or the operating
	// band's top when the goal asks for more.
	PlannedSoC float64 `json:"planned_soc"`
	// InHorizon is whether the goal is due inside the plan; a later goal is
	// planned once its time comes inside the horizon.
	InHorizon bool `json:"in_horizon"`
	// ShortWh is how far under the planned SoC the plan ends the goal's
	// slot: 0 when it reaches it.
	ShortWh float64 `json:"short_wh,omitempty"`
}

// A target applies to the end of a slot. Preserve the price and forecast
// on each side of the deadline. The solver uses whole minutes, so round
// down to avoid counting energy delivered after the requested instant.
func splitAtBatteryGoal(slots []Slot, by, now int64) []Slot {
	for i, slot := range slots {
		end, err := checkedSlotEndMs(slot.StartMs, slot.LenMin)
		if err != nil || by <= slot.StartMs {
			break
		}
		if by >= end {
			continue
		}
		minutes := int((by - slot.StartMs) / 60000)
		cut := slot.StartMs + int64(minutes)*60000
		if minutes == 0 || cut <= now {
			break
		}
		slots[i].LenMin = minutes
		slot.StartMs = cut
		slot.ExecutionStartMs = 0
		slot.LenMin -= minutes
		return slices.Insert(slots, i+1, slot)
	}
	return slots
}

// applyBatteryGoal makes the goal the target of the slot it is due in, in
// every slot set the replan plans with, and returns what it planned. The
// higher of a goal and a reserve's refill target holds.
func applyBatteryGoal(sets [][]Slot, timeline []Slot, p Params, g BatteryGoal) *GoalPlan {
	plan := &GoalPlan{Goal: g, PlannedSoC: min(g.SoC, p.SoCMax)}
	t := refillSlot(timeline, time.UnixMilli(g.ByMs).Truncate(time.Minute))
	if t < 0 {
		return plan
	}
	plan.InHorizon = true
	for _, set := range sets {
		if t < len(set) {
			set[t].SoCTarget = max(set[t].SoCTarget, plan.PlannedSoC)
		}
	}
	return plan
}

// goalShortWh is how far under the goal's planned SoC a plan ends the
// goal's slot, in Wh.
func goalShortWh(slots []Slot, plan Plan, g GoalPlan, p Params) float64 {
	if !g.InHorizon {
		return 0
	}
	t := refillSlot(slots, time.UnixMilli(g.Goal.ByMs).Truncate(time.Minute))
	if t < 0 || t >= len(plan.Actions) {
		return 0
	}
	// Under 1 Wh short is reached, as batteryTargetShortfallWh counts it.
	soc := plan.Actions[t].SoC
	// Less than a minute remaining: no full planning interval fits.
	if g.Goal.ByMs < slots[t].StartMs+int64(slots[t].LenMin)*60000 {
		soc = p.InitialSoC
		if t > 0 {
			soc = plan.Actions[t-1].SoC
		}
	}
	if short := (g.PlannedSoC - soc) * p.CapacityWh; short > 1 {
		return short
	}
	return 0
}
