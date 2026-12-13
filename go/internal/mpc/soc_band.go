package mpc

import (
	"fmt"
	"regexp"
	"slices"
	"time"
)

// An SoC band is the charge the owner, an app or an agent asks the batteries
// to stay inside over a stretch of time, or to be inside at one moment.
// It is one idea:
//
//   - A minimum alone is a floor. Between that and the top, the planner is
//     free.
//   - A maximum alone is a ceiling. Between the operating minimum and that,
//     the planner is free.
//   - Both is a band. min 50 % and max 60 % means the planner works inside
//     50–60 %. A target is that band pinched shut: min and max are equal,
//     so the batteries sit on that level.
//
// A point (no UntilMs) is met at FromMs and then released. A minimum point
// is today's battery goal: at least that full at FromMs, and maybe fuller,
// with nothing holding it afterwards. A maximum point is at most that full
// at FromMs, then free. A band point, including a target, is inside the
// band at FromMs, then free.
//
// A hold (UntilMs set) is reached by FromMs — charged up to the minimum in
// the cheapest earlier slots, discharged down to the maximum when the
// battery is over it — and kept for the whole hold. During the hold the
// minimum is a floor and the maximum is a ceiling.
//
// The floor of a slot is the highest of the operating minimum, the backup
// reserve and every hold's minimum that covers it. The ceiling of a slot is
// the lowest of the operating top and every hold's maximum that covers it.
// A level above the top is planned at the top. The request is not lowered.
// A band the batteries cannot reach keeps its levels and reports the
// shortfall.
//
// Surplus the ceiling will not store is exported when the mode allows it.
// Past the export limit it is the existing PV spill, which dispatch curtails
// where the inverter can. The band reports that spill. The ceiling is not
// relaxed to absorb it, and the fuse and the export limit are not raised.
// If the inverter cannot curtail, the spill is still reported and the plan
// does not charge through the ceiling to hide it.
//
// While the site is off the grid the band is released entirely, minimum and
// maximum. FTW applies neither. The band stays stored and applies again on
// the next on-grid plan. This is a planning and dispatch bound. Core does
// not write an inverter register for it.

const (
	// socBandMaxAhead is how far ahead a band may reach. The planner's own
	// horizon is shorter; a band beyond it waits.
	socBandMaxAhead = 14 * 24 * time.Hour
	// SocBandMaxCount bounds the list an owner can store.
	SocBandMaxCount = 16
	// SocBandGoalID is the battery goal, kept as a minimum-only point so
	// /api/battery/goal and the band list are one store.
	SocBandGoalID = "goal"
)

var socBandID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// ValidSocBandID reports whether id can name a band.
func ValidSocBandID(id string) bool {
	return socBandID.MatchString(id)
}

// SocBand is one entry in the list.
type SocBand struct {
	ID string `json:"id"`
	// MinSoC is the floor, above 0 and at most 1. Zero means no minimum.
	MinSoC float64 `json:"min_soc,omitempty"`
	// MaxSoC is the ceiling, above 0 and at most 1. Zero means no maximum.
	// Equal to MinSoC, it is a target: sit on that level.
	MaxSoC float64 `json:"max_soc,omitempty"`
	// FromMs is when a hold starts, or when a point is due, in Unix ms.
	FromMs int64 `json:"from_ms"`
	// UntilMs is when a hold ends. Zero is a point at FromMs.
	UntilMs int64 `json:"until_ms,omitempty"`
}

// HasMin reports whether the band sets a floor.
func (b SocBand) HasMin() bool { return b.MinSoC > 0 }

// HasMax reports whether the band sets a ceiling.
func (b SocBand) HasMax() bool { return b.MaxSoC > 0 }

// Target reports whether the band is pinched to one level.
func (b SocBand) Target() bool {
	return b.HasMin() && b.HasMax() && b.MinSoC == b.MaxSoC
}

// Point reports whether the band is a single instant.
func (b SocBand) Point() bool { return b.UntilMs == 0 }

// Live reports whether the band has not ended.
func (b SocBand) Live(now time.Time) bool {
	ms := now.UnixMilli()
	if b.Point() {
		return b.FromMs > ms
	}
	return b.UntilMs > ms
}

// Holds reports whether a hold covers now. A point never holds after,
// or before, its instant.
func (b SocBand) Holds(now time.Time) bool {
	if b.Point() {
		return false
	}
	ms := now.UnixMilli()
	return ms >= b.FromMs && ms < b.UntilMs
}

// overlaps reports whether the two bands constrain the same moment.
func (b SocBand) overlaps(o SocBand) bool {
	if b.Point() && o.Point() {
		return b.FromMs == o.FromMs
	}
	if b.Point() {
		return o.covers(b.FromMs)
	}
	if o.Point() {
		return b.covers(o.FromMs)
	}
	return b.FromMs < o.UntilMs && o.FromMs < b.UntilMs
}

func (b SocBand) covers(ms int64) bool {
	if b.Point() {
		return ms == b.FromMs
	}
	return ms >= b.FromMs && ms < b.UntilMs
}

// Validate reports whether the band can be stored at now. An empty id is
// allowed here; the API mints one before it stores the band.
func (b SocBand) Validate(now time.Time) error {
	if b.ID != "" && !ValidSocBandID(b.ID) {
		return fmt.Errorf("id must be 1–32 letters, digits, _ or -")
	}
	if !b.HasMin() && !b.HasMax() {
		return fmt.Errorf("send a minimum or a maximum")
	}
	if b.HasMin() && (!finite(b.MinSoC) || b.MinSoC > 1) {
		return fmt.Errorf("min must be above 0 and at most 1")
	}
	if b.HasMax() && (!finite(b.MaxSoC) || b.MaxSoC > 1) {
		return fmt.Errorf("max must be above 0 and at most 1")
	}
	if b.HasMin() && b.HasMax() && b.MinSoC > b.MaxSoC {
		return fmt.Errorf("min must not be above max")
	}
	if b.FromMs <= 0 {
		return fmt.Errorf("from must be set")
	}
	from := time.UnixMilli(b.FromMs)
	if from.Sub(now) > socBandMaxAhead {
		return fmt.Errorf("from must be at most 14 days ahead")
	}
	if b.Point() {
		if !from.After(now) {
			return fmt.Errorf("from must be in the future")
		}
		return nil
	}
	until := time.UnixMilli(b.UntilMs)
	if !until.After(from) {
		return fmt.Errorf("from must be before until")
	}
	if !until.After(now) {
		return fmt.Errorf("until must be in the future")
	}
	if until.Sub(now) > socBandMaxAhead {
		return fmt.Errorf("until must be at most 14 days ahead")
	}
	return nil
}

// BandConflictError is a list whose overlapping bands ask for a minimum
// above a maximum. The API answers 409. One band with min above max is a
// validation error, not this.
type BandConflictError struct{ Msg string }

func (e *BandConflictError) Error() string { return e.Msg }

// BandsConflict reports whether any two overlapping bands cross.
func BandsConflict(list []SocBand) error {
	for i := range list {
		for j := i + 1; j < len(list); j++ {
			if !list[i].overlaps(list[j]) {
				continue
			}
			minSoC, maxSoC, minSet, maxSet := combinedBand(list[i], list[j])
			if minSet && maxSet && minSoC > maxSoC {
				minBand, maxBand := list[i], list[j]
				if list[j].HasMin() && (!list[i].HasMin() || list[j].MinSoC > list[i].MinSoC) {
					minBand = list[j]
				}
				if list[i].HasMax() && (!list[j].HasMax() || list[i].MaxSoC < list[j].MaxSoC) {
					maxBand = list[i]
				}
				return &BandConflictError{Msg: fmt.Sprintf(
					"bands cross: %s wants at least %.0f%% and %s allows at most %.0f%%",
					bandName(minBand), minSoC*100, bandName(maxBand), maxSoC*100)}
			}
		}
	}
	return nil
}

func bandName(b SocBand) string {
	if b.ID != "" {
		return b.ID
	}
	return "a band"
}

func combinedBand(a, b SocBand) (minSoC, maxSoC float64, minSet, maxSet bool) {
	if a.HasMin() {
		minSoC, minSet = a.MinSoC, true
	}
	if b.HasMin() && (!minSet || b.MinSoC > minSoC) {
		minSoC, minSet = b.MinSoC, true
	}
	if a.HasMax() {
		maxSoC, maxSet = a.MaxSoC, true
	}
	if b.HasMax() && (!maxSet || b.MaxSoC < maxSoC) {
		maxSoC, maxSet = b.MaxSoC, true
	}
	return minSoC, maxSoC, minSet, maxSet
}

func plannedBandSoC(soc, socMax float64) float64 {
	if !finite(soc) || soc <= 0 {
		return 0
	}
	if !finite(socMax) || socMax <= 0 || socMax > 1 {
		socMax = 1
	}
	return min(soc, socMax)
}

// BandPlan is what a plan does for one band.
type BandPlan struct {
	Band SocBand `json:"band"`
	// PlannedMin and PlannedMax are the levels the plan aims for, each
	// capped at the operating top. Zero means that side was not set.
	PlannedMin float64 `json:"planned_min_soc,omitempty"`
	PlannedMax float64 `json:"planned_max_soc,omitempty"`
	InHorizon  bool    `json:"in_horizon"`
	// Released is set while the site is off the grid. Minimum and maximum
	// are both let go: the inverter has the battery.
	Released bool `json:"released,omitempty"`
	// ShortWh is how far outside the band the plan falls, in either
	// direction. The band is not narrowed to hide it.
	ShortWh float64 `json:"short_wh,omitempty"`
	// SpillWh is PV the plan spills in a slot where this band's ceiling
	// is what stopped the battery taking it.
	SpillWh float64 `json:"spill_wh,omitempty"`
}

// splitForSocBands cuts the timeline at each band boundary so a point
// lands on a slot end and a hold starts and ends on a slot edge. No band
// leaves the slots untouched.
func splitForSocBands(slots []Slot, bands []SocBand, nowMs int64) []Slot {
	var cuts []int64
	for _, b := range bands {
		if b.FromMs > nowMs {
			cuts = append(cuts, b.FromMs)
		}
		if !b.Point() && b.UntilMs > nowMs {
			cuts = append(cuts, b.UntilMs)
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

// applySocBands puts every band on the slot sets a replan plans with.
func applySocBands(sets [][]Slot, timeline []Slot, p Params, bands []SocBand) []BandPlan {
	plans := make([]BandPlan, 0, len(bands))
	for _, b := range bands {
		plans = append(plans, applyOneSocBand(sets, timeline, p, b))
	}
	return plans
}

func applyOneSocBand(sets [][]Slot, timeline []Slot, p Params, b SocBand) BandPlan {
	plan := BandPlan{
		Band:       b,
		PlannedMin: plannedBandSoC(b.MinSoC, p.SoCMax),
		PlannedMax: plannedBandSoC(b.MaxSoC, p.SoCMax),
	}
	if plan.PlannedMin == 0 && plan.PlannedMax == 0 {
		return plan
	}
	arrival, hold := bandSlots(timeline, b)
	if arrival < 0 && len(hold) == 0 {
		return plan
	}
	plan.InHorizon = true
	for _, set := range sets {
		stampBandOn(set, arrival, hold, plan)
	}
	return plan
}

func stampBandOn(slots []Slot, arrival int, hold []int, plan BandPlan) {
	if arrival >= 0 && arrival < len(slots) {
		stampArrival(&slots[arrival], plan)
	}
	for _, i := range hold {
		if i < 0 || i >= len(slots) {
			continue
		}
		stampHold(&slots[i], plan)
	}
}

// A point, and the slot that ends as a hold starts, only has to arrive.
func stampArrival(slot *Slot, plan BandPlan) {
	if plan.PlannedMin > 0 {
		slot.SoCTarget = max(slot.SoCTarget, plan.PlannedMin)
	}
	if plan.PlannedMax > 0 {
		slot.SoCCeiling = tightenCeiling(slot.SoCCeiling, plan.PlannedMax)
		slot.SoCCap = tightenCeiling(slot.SoCCap, plan.PlannedMax)
	}
	// A target is inside a closed band at that instant, so the arrival
	// slot also refuses to discharge under it.
	if plan.Band.Target() && plan.PlannedMin > 0 {
		slot.SoCFloor = max(slot.SoCFloor, plan.PlannedMin)
	}
}

// A hold keeps the band: floor and target for the minimum, ceiling and
// cap for the maximum.
func stampHold(slot *Slot, plan BandPlan) {
	if plan.PlannedMin > 0 {
		slot.SoCFloor = max(slot.SoCFloor, plan.PlannedMin)
		slot.SoCTarget = max(slot.SoCTarget, plan.PlannedMin)
	}
	if plan.PlannedMax > 0 {
		slot.SoCCeiling = tightenCeiling(slot.SoCCeiling, plan.PlannedMax)
		slot.SoCCap = tightenCeiling(slot.SoCCap, plan.PlannedMax)
	}
}

func tightenCeiling(cur, next float64) float64 {
	if next <= 0 {
		return cur
	}
	if cur <= 0 {
		return next
	}
	return min(cur, next)
}

func bandSlots(timeline []Slot, b SocBand) (int, []int) {
	arrival := refillSlot(timeline, time.UnixMilli(b.FromMs).Truncate(time.Minute))
	if b.Point() {
		return arrival, nil
	}
	var hold []int
	for i, slot := range timeline {
		end, err := checkedSlotEndMs(slot.StartMs, slot.LenMin)
		if err != nil || end <= b.FromMs || slot.StartMs >= b.UntilMs {
			continue
		}
		hold = append(hold, i)
	}
	return arrival, hold
}

// stampPlannedBand puts one band back onto slots that had their bounds
// cleared, using the levels the plan already chose.
func stampPlannedBand(slots []Slot, plan BandPlan) {
	if plan.Released || (plan.PlannedMin <= 0 && plan.PlannedMax <= 0) {
		return
	}
	arrival, hold := bandSlots(slots, plan.Band)
	stampBandOn(slots, arrival, hold, plan)
}

// releasedBandPlans keeps the bands and applies none of them.
func releasedBandPlans(list []SocBand, p Params) []BandPlan {
	out := make([]BandPlan, len(list))
	for i, b := range list {
		out[i] = BandPlan{
			Band:       b,
			PlannedMin: plannedBandSoC(b.MinSoC, p.SoCMax),
			PlannedMax: plannedBandSoC(b.MaxSoC, p.SoCMax),
			Released:   true,
		}
	}
	return out
}

// bandShortWh is how far outside the band a plan falls, in Wh. Under 1 Wh
// counts as reached. A point is judged at its instant, the same way a
// battery goal is.
func bandShortWh(slots []Slot, plan Plan, b BandPlan, p Params) float64 {
	if b.Released || !b.InHorizon || p.CapacityWh <= 0 {
		return 0
	}
	arrival, hold := bandSlots(slots, b.Band)
	worst := 0.0
	consider := func(t int, atDeadline bool) {
		if t < 0 || t >= len(slots) || t >= len(plan.Actions) {
			return
		}
		soc := plan.Actions[t].SoC
		end := slots[t].StartMs + int64(slots[t].LenMin)*60000
		if atDeadline && b.Band.FromMs < end {
			soc = p.InitialSoC
			if t > 0 {
				soc = plan.Actions[t-1].SoC
			}
		}
		if b.PlannedMin > 0 {
			if short := (b.PlannedMin - soc) * p.CapacityWh; short > worst {
				worst = short
			}
		}
		if b.PlannedMax > 0 {
			if over := (soc - b.PlannedMax) * p.CapacityWh; over > worst {
				worst = over
			}
		}
	}
	consider(arrival, true)
	for _, i := range hold {
		consider(i, false)
	}
	if worst <= 1 {
		return 0
	}
	return worst
}

// bandSpillWh is PV the plan spills where this band set a ceiling.
func bandSpillWh(slots []Slot, plan Plan, b BandPlan) float64 {
	if b.Released || b.PlannedMax <= 0 {
		return 0
	}
	arrival, hold := bandSlots(slots, b.Band)
	var wh float64
	add := func(t int) {
		if t < 0 || t >= len(slots) || t >= len(plan.Actions) {
			return
		}
		if spill := plan.Actions[t].PVSpillW; spill > 0 {
			wh += spill * slots[t].DurationHours()
		}
	}
	add(arrival)
	for _, i := range hold {
		add(i)
	}
	return wh
}

// goalPlanFromBand is the battery-goal view of the goal band, when that
// band is still a minimum-only point.
func goalPlanFromBand(b BandPlan) *GoalPlan {
	if b.Band.ID != SocBandGoalID || !b.Band.Point() || !b.Band.HasMin() || b.Band.HasMax() {
		return nil
	}
	return &GoalPlan{
		Goal:       BatteryGoal{SoC: b.Band.MinSoC, ByMs: b.Band.FromMs},
		PlannedSoC: b.PlannedMin,
		InHorizon:  b.InHorizon && !b.Released,
		ShortWh:    b.ShortWh,
	}
}
