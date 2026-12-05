package cars

import (
	"fmt"
	"math/bits"
	"slices"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/protocol"
)

// A car keeps a short list of goals, each with a level, a ready time and the
// days it applies to, and no day is in two of them (docs/cars.md, Goals). A
// charger runs one at a time: the goal for the car's next departure. The
// planner and the controller see that one goal, as they did when a car had
// only one.

// GoalEdit is car.goal.set's goal. The zero value leaves the goals alone.
type GoalEdit struct {
	// Goals, when not nil, replace the car's list. Empty removes every goal.
	Goals []protocol.CarGoal
	// One is a single goal, as a client that knows one goal per car sets
	// it: it takes the place of every goal it shares a day with.
	One *protocol.CarGoal
	// Clear removes every goal.
	Clear bool
}

// MaxGoals is the most goals a car keeps: one per weekday.
const MaxGoals = 7

// everyDay is the weekday mask of all seven days, Monday in bit 0.
const everyDay = 0x7F

// CheckGoals reports whether a list of goals is one a car may keep: at most
// MaxGoals, each with a level or the car's own limit, a ready time in the
// day and at least one weekday, no weekday in two goals. A once goal (days
// 0) is a car's only goal.
func CheckGoals(in []protocol.CarGoal) error {
	if len(in) > MaxGoals {
		return fmt.Errorf("%w: goals", ErrInvalid)
	}
	var seen uint8
	for _, g := range in {
		if _, err := scheduleFrom(g); err != nil {
			return fmt.Errorf("%w: goals", ErrInvalid)
		}
		days := g.Days
		switch {
		case g.TargetPermille <= 0 && !g.FinishAtLimit:
			return fmt.Errorf("%w: goals: a goal without a level", ErrInvalid)
		case days > everyDay:
			return fmt.Errorf("%w: goals: days", ErrInvalid)
		case days == 0 && len(in) > 1:
			return fmt.Errorf("%w: goals: a once goal is the only goal", ErrInvalid)
		case seen&days != 0:
			return fmt.Errorf("%w: goals: a day in two goals", ErrInvalid)
		}
		seen |= days
	}
	return nil
}

// goalsFrom checks a list of goals and turns it into the schedules a charger
// runs. Goals alike but for their days become one, and the list is in the
// order of each goal's first day, so the box keeps one form of each list.
func goalsFrom(in []protocol.CarGoal) ([]loadpoint.Schedule, error) {
	if err := CheckGoals(in); err != nil {
		return nil, err
	}
	var merged []protocol.CarGoal
next:
	for _, g := range in {
		for i := range merged {
			m := &merged[i]
			if m.TargetPermille == g.TargetPermille && m.ReadyByMin == g.ReadyByMin && m.FinishAtLimit == g.FinishAtLimit {
				m.Days |= g.Days
				continue next
			}
		}
		merged = append(merged, g)
	}
	out := make([]loadpoint.Schedule, 0, len(merged))
	for _, g := range merged {
		s, err := scheduleFrom(g)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sortGoals(out)
	return out, nil
}

// goalDays is the weekdays a goal applies to: 0 for a once goal, and
// everyDay for a recurring goal whose mask is 0.
func goalDays(s loadpoint.Schedule) uint8 {
	if !s.Recurring {
		return 0
	}
	if s.Days&everyDay == 0 {
		return everyDay
	}
	return s.Days & everyDay
}

func sortGoals(goals []loadpoint.Schedule) {
	slices.SortStableFunc(goals, func(a, b loadpoint.Schedule) int {
		return bits.TrailingZeros8(goalDays(a)) - bits.TrailingZeros8(goalDays(b))
	})
}

// withGoal is goals after a client that knows one goal per car sets one: it
// takes the place of every goal it shares a day with, and goals for other
// days stay. A once goal, and any goal beside one, take the whole list, as
// does a goal without a level, which leaves none (docs/cars.md, Clients that
// know one goal).
func withGoal(goals []loadpoint.Schedule, g loadpoint.Schedule) []loadpoint.Schedule {
	g = goalOnly(g)
	if !g.HasTarget() {
		return nil
	}
	days := goalDays(g)
	if days == 0 {
		return []loadpoint.Schedule{g}
	}
	out := make([]loadpoint.Schedule, 0, len(goals)+1)
	for _, o := range goals {
		if od := goalDays(o); od != 0 && od&days == 0 {
			out = append(out, o)
		}
	}
	out = append(out, g)
	sortGoals(out)
	return out
}

// goalsOf is a single goal as a list: one goal, or none.
func goalsOf(g loadpoint.Schedule) []loadpoint.Schedule {
	if g = goalOnly(g); g.HasTarget() {
		return []loadpoint.Schedule{g}
	}
	return nil
}

// nextGoal is the goal for the car's next departure: of its goals, the one
// whose ready time comes first after now, in loc. A goal for today whose
// time has passed counts from its next day.
func nextGoal(goals []loadpoint.Schedule, now time.Time, loc *time.Location) loadpoint.Schedule {
	switch len(goals) {
	case 0:
		return loadpoint.Schedule{}
	case 1:
		return goals[0]
	}
	best, at := goals[0], goals[0].NextDeadlineUTC(now, loc)
	for _, g := range goals[1:] {
		if t := g.NextDeadlineUTC(now, loc); t.Before(at) {
			best, at = g, t
		}
	}
	return best
}

// goalFor is the goal a charger runs for the car: the goal for its next
// departure, except while the charger holds a goal to the car's own limit
// that is due and not done. That one stays, so the rest of its charge is not
// put off to another day's goal, as the charger keeps it due when the car has
// one goal.
func goalFor(goals []loadpoint.Schedule, st loadpoint.State, now time.Time, loc *time.Location) loadpoint.Schedule {
	if st.PluggedIn && st.FinishAtVehicleLimit && !st.GoalComplete && !st.ChargingDeclined &&
		!st.TargetTime.IsZero() && !st.TargetTime.After(now) {
		for _, g := range goals {
			if sameGoal(g, st.Schedule) {
				return g
			}
		}
	}
	return nextGoal(goals, now, loc)
}

// goalNowLocked is the goal the car runs now, and the one its view shows
// as goal: the charger's choice while the car is on one.
func (r *Runtime) goalNowLocked(car *Car, byID map[string]loadpoint.State, now time.Time) loadpoint.Schedule {
	loc := r.deps.Loadpoints.Location()
	if lp, s := r.sessionOfLocked(car.ID); s != nil {
		if st, ok := byID[lp]; ok {
			return goalFor(car.Goals, st, now, loc)
		}
	}
	return nextGoal(car.Goals, now, loc)
}

// carGoals is a car's goals as the wire carries them. Never nil.
func carGoals(goals []loadpoint.Schedule) []protocol.CarGoal {
	out := make([]protocol.CarGoal, 0, len(goals))
	for _, s := range goals {
		if g := carGoal(s); g != nil {
			out = append(out, *g)
		}
	}
	return out
}
