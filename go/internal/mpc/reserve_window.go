package mpc

import (
	"fmt"
	"regexp"
	"slices"
	"time"
)

// A reserve window is a minimum state of charge the owner, an app or an
// agent asks the batteries to hold over a stretch of time, or to have
// reached by one moment. It carries no reason. It is a planning and
// dispatch floor: Core never writes an inverter's minimum-charge or backup
// register for it.
//
// Three shapes, one list:
//
//   - A point (UntilMs unset): at least SoC by FromMs. That is today's
//     battery goal. The planner charges at the cheapest slots that still
//     arrive on time, and does not hold the level afterwards.
//   - A hold (FromMs and UntilMs): reach SoC by FromMs the same way, then
//     do not discharge below it until UntilMs. "Tomorrow 13:00–18:00, at
//     least 95 %" and "next week, at least 40 %" are both holds.
//
// The effective floor of a slot is the highest of the operating minimum,
// the backup reserve and every hold that covers the slot. A level above
// the operating top is planned at the top and reported as such; the
// request is not lowered. A window the batteries cannot reach keeps its
// target and reports the shortfall. A window past the price horizon is
// stored and applied once its time comes inside the plan. While the site
// is off the grid the floor is not enforced: FTW sends nothing, and the
// inverter uses the battery.

const (
	// reserveWindowMaxAhead is how far ahead a window may reach. The
	// planner's own horizon is shorter; a window beyond it waits.
	reserveWindowMaxAhead = 14 * 24 * time.Hour
	// ReserveWindowMaxCount bounds the list an owner can store.
	ReserveWindowMaxCount = 16
)

// reserveWindowID is the shape of an id a client may choose. The server
// mints the same shape when the client sends none.
var reserveWindowID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// ValidReserveWindowID reports whether id can name a window.
func ValidReserveWindowID(id string) bool {
	return reserveWindowID.MatchString(id)
}

// ReserveWindow is one entry in the list.
type ReserveWindow struct {
	ID string `json:"id"`
	// SoC is the fleet fraction wanted, above 0 and at most 1.
	SoC float64 `json:"soc"`
	// FromMs is when a hold starts, or when a point goal is due, in Unix
	// milliseconds. The API fills "now" when a hold omits it.
	FromMs int64 `json:"from_ms"`
	// UntilMs is when a hold ends. Zero is a point goal at FromMs.
	UntilMs int64 `json:"until_ms,omitempty"`
}

// Point reports whether the window is a single deadline, like a battery goal.
func (w ReserveWindow) Point() bool { return w.UntilMs == 0 }

// Live reports whether the window has not ended.
func (w ReserveWindow) Live(now time.Time) bool {
	ms := now.UnixMilli()
	if w.Point() {
		return w.FromMs > ms
	}
	return w.UntilMs > ms
}

// Holds reports whether a hold covers now. A point goal never holds a floor
// after, or before, its deadline.
func (w ReserveWindow) Holds(now time.Time) bool {
	if w.Point() {
		return false
	}
	ms := now.UnixMilli()
	return ms >= w.FromMs && ms < w.UntilMs
}

// Validate reports whether the window can be stored at now. An empty id is
// allowed here; the API mints one before it stores the window.
func (w ReserveWindow) Validate(now time.Time) error {
	if w.ID != "" && !ValidReserveWindowID(w.ID) {
		return fmt.Errorf("id must be 1–32 letters, digits, _ or -")
	}
	if !finite(w.SoC) || w.SoC <= 0 || w.SoC > 1 {
		return fmt.Errorf("soc must be above 0 and at most 1")
	}
	if w.FromMs <= 0 {
		return fmt.Errorf("from must be set")
	}
	from := time.UnixMilli(w.FromMs)
	if from.Sub(now) > reserveWindowMaxAhead {
		return fmt.Errorf("from must be at most 14 days ahead")
	}
	if w.Point() {
		if !from.After(now) {
			return fmt.Errorf("from must be in the future")
		}
		return nil
	}
	until := time.UnixMilli(w.UntilMs)
	if !until.After(from) {
		return fmt.Errorf("from must be before until")
	}
	if !until.After(now) {
		return fmt.Errorf("until must be in the future")
	}
	if until.Sub(now) > reserveWindowMaxAhead {
		return fmt.Errorf("until must be at most 14 days ahead")
	}
	return nil
}

// plannedWindowSoC is the fleet SoC a window is planned at: the request, or
// the operating top when the request asks for more. "Full" is SoCMax.
func plannedWindowSoC(soc, socMax float64) float64 {
	if !finite(soc) || soc <= 0 {
		return 0
	}
	if !finite(socMax) || socMax <= 0 || socMax > 1 {
		socMax = 1
	}
	return min(soc, socMax)
}

// WindowPlan is what a plan does for one window, for the API.
type WindowPlan struct {
	Window ReserveWindow `json:"window"`
	// PlannedSoC is the SoC the plan aims for: the window's, or the
	// operating band's top when the window asks for more.
	PlannedSoC float64 `json:"planned_soc"`
	// InHorizon is whether any slot of this plan carries the window. A
	// later window is planned once its time comes inside the horizon.
	InHorizon bool `json:"in_horizon"`
	// Released is set while the site is off the grid. The window is kept
	// and the plan does not hold its floor: the inverter has the battery.
	Released bool `json:"released,omitempty"`
	// ShortWh is how far under PlannedSoC the plan falls. Zero when it
	// reaches the window. The target is not lowered to hide it.
	ShortWh float64 `json:"short_wh,omitempty"`
}

// splitForBatteryNeeds cuts the timeline at a battery goal and at each
// window boundary, so a target lands on a slot end and a floor starts and
// ends on a slot edge. No goal and no window leaves the slots untouched.
func splitForBatteryNeeds(slots []Slot, goal *BatteryGoal, windows []ReserveWindow, nowMs int64) []Slot {
	var cuts []int64
	if goal != nil && goal.ByMs > nowMs {
		cuts = append(cuts, goal.ByMs)
	}
	for _, w := range windows {
		if w.FromMs > nowMs {
			cuts = append(cuts, w.FromMs)
		}
		if !w.Point() && w.UntilMs > nowMs {
			cuts = append(cuts, w.UntilMs)
		}
	}
	if len(cuts) == 0 {
		return slots
	}
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	for _, cut := range cuts {
		slots = splitAtBatteryGoal(slots, cut, nowMs)
	}
	return slots
}

// applyReserveWindows puts every window on the slot sets a replan plans
// with, and returns what it planned. A point window is the target of the
// slot it is due in. A hold is that target at its start, and a floor for
// the whole hold, so the batteries are not discharged below it. The higher
// of a window, a battery goal and a reserve's own target holds.
func applyReserveWindows(sets [][]Slot, timeline []Slot, p Params, windows []ReserveWindow) []WindowPlan {
	plans := make([]WindowPlan, 0, len(windows))
	for _, w := range windows {
		plans = append(plans, applyOneReserveWindow(sets, timeline, p, w))
	}
	return plans
}

func applyOneReserveWindow(sets [][]Slot, timeline []Slot, p Params, w ReserveWindow) WindowPlan {
	plan := WindowPlan{Window: w, PlannedSoC: plannedWindowSoC(w.SoC, p.SoCMax)}
	if plan.PlannedSoC <= 0 {
		return plan
	}
	target, floors := windowSlots(timeline, w)
	if target < 0 && len(floors) == 0 {
		return plan
	}
	plan.InHorizon = true
	for _, set := range sets {
		if target >= 0 && target < len(set) {
			set[target].SoCTarget = max(set[target].SoCTarget, plan.PlannedSoC)
		}
		for _, i := range floors {
			if i < 0 || i >= len(set) {
				continue
			}
			set[i].SoCFloor = max(set[i].SoCFloor, plan.PlannedSoC)
			// A miss at the start keeps charging through the hold. The
			// penalty is what makes the plan charge; the floor only stops
			// a discharge.
			set[i].SoCTarget = max(set[i].SoCTarget, plan.PlannedSoC)
		}
	}
	return plan
}

// windowSlots is the arrival slot (the one that ends at FromMs) and the
// slots a hold covers. The arrival slot is -1 when FromMs is past the
// horizon. A point goal has no floor slots.
func windowSlots(timeline []Slot, w ReserveWindow) (int, []int) {
	target := refillSlot(timeline, time.UnixMilli(w.FromMs).Truncate(time.Minute))
	if w.Point() {
		return target, nil
	}
	var floors []int
	for i, slot := range timeline {
		end, err := checkedSlotEndMs(slot.StartMs, slot.LenMin)
		if err != nil || end <= w.FromMs || slot.StartMs >= w.UntilMs {
			continue
		}
		floors = append(floors, i)
	}
	return target, floors
}

// stampPlannedWindow puts one window back onto slots that had their floors
// cleared, using the SoC the plan already chose. A released window stamps
// nothing.
func stampPlannedWindow(slots []Slot, plan WindowPlan) {
	if plan.Released || plan.PlannedSoC <= 0 {
		return
	}
	w := plan.Window
	target := refillSlot(slots, time.UnixMilli(w.FromMs).Truncate(time.Minute))
	if target >= 0 && target < len(slots) {
		slots[target].SoCTarget = max(slots[target].SoCTarget, plan.PlannedSoC)
	}
	if w.Point() {
		return
	}
	for i, slot := range slots {
		end, err := checkedSlotEndMs(slot.StartMs, slot.LenMin)
		if err != nil || end <= w.FromMs || slot.StartMs >= w.UntilMs {
			continue
		}
		slots[i].SoCFloor = max(slots[i].SoCFloor, plan.PlannedSoC)
		slots[i].SoCTarget = max(slots[i].SoCTarget, plan.PlannedSoC)
	}
}

// releasedWindowPlans keeps the windows and applies none of them. Off the
// grid the inverter has the battery; the floor would hold energy back from
// the house.
func releasedWindowPlans(list []ReserveWindow, p Params) []WindowPlan {
	out := make([]WindowPlan, len(list))
	for i, w := range list {
		out[i] = WindowPlan{Window: w, PlannedSoC: plannedWindowSoC(w.SoC, p.SoCMax), Released: true}
	}
	return out
}

// windowShortWh is how far under the window's planned SoC a plan falls, in
// Wh. A point window is judged at its deadline, the same way a battery goal
// is. A hold is judged at the start and at every slot of the hold. Under
// 1 Wh counts as reached.
func windowShortWh(slots []Slot, plan Plan, w WindowPlan, p Params) float64 {
	if w.Released || !w.InHorizon || p.CapacityWh <= 0 {
		return 0
	}
	worst := 0.0
	consider := func(t int, atDeadline bool) {
		if t < 0 || t >= len(slots) || t >= len(plan.Actions) {
			return
		}
		soc := plan.Actions[t].SoC
		end := slots[t].StartMs + int64(slots[t].LenMin)*60000
		if atDeadline && w.Window.FromMs < end {
			soc = p.InitialSoC
			if t > 0 {
				soc = plan.Actions[t-1].SoC
			}
		}
		if short := (w.PlannedSoC - soc) * p.CapacityWh; short > max(1, worst) {
			worst = short
		}
	}
	target, floors := windowSlots(slots, w.Window)
	consider(target, true)
	for _, i := range floors {
		consider(i, false)
	}
	return worst
}
