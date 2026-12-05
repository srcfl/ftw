package cars

import (
	"fmt"
	"math/bits"
	"slices"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/protocol"
)

// A car keeps a short list of goals (docs/cars.md, Goals): weekly goals, each
// a level, a ready time and the weekdays it applies to, with no weekday in
// two, and at most one once goal, for the next time its ready time comes. A
// charger runs one goal at a time: the once goal while it waits, else the
// weekly goal for the car's next departure. The planner and the controller
// see that one goal, as they did when a car had only one.
//
// The car's once goal keeps the instant it is for in FirstDeadlineMS, set
// when it is written. Once that instant has passed the goal goes, and the
// weekly goals carry on. A charger that still runs it to the car's own limit
// keeps it until the car stops.

// GoalEdit is car.goal.set's goal. The zero value leaves the goals alone.
type GoalEdit struct {
	// Goals, when not nil, replace the car's list. Empty removes every goal.
	Goals []protocol.CarGoal
	// One is a single goal, as a client that knows one goal per car sets
	// it: it takes exactly the days it names (withGoal).
	One *protocol.CarGoal
	// Clear removes every goal.
	Clear bool
}

// MaxGoals is the most goals a car keeps: a weekly goal for each weekday
// and one once goal.
const MaxGoals = 8

// everyDay is the weekday mask of all seven days, Monday in bit 0.
const everyDay = 0x7F

// CheckGoals reports whether a list of goals is one a car may keep: at most
// MaxGoals, each with a level or the car's own limit and a ready time in the
// day, no weekday in two goals, and at most one once goal (days 0).
func CheckGoals(in []protocol.CarGoal) error {
	if len(in) > MaxGoals {
		return fmt.Errorf("%w: goals", ErrInvalid)
	}
	var seen uint8
	once := false
	for _, g := range in {
		if _, err := scheduleFrom(g); err != nil {
			return fmt.Errorf("%w: goals", ErrInvalid)
		}
		switch {
		case g.TargetPermille <= 0 && !g.FinishAtLimit:
			return fmt.Errorf("%w: goals: a goal without a level", ErrInvalid)
		case g.Days > everyDay:
			return fmt.Errorf("%w: goals: days", ErrInvalid)
		case g.Days == 0 && once:
			return fmt.Errorf("%w: goals: two once goals", ErrInvalid)
		case seen&g.Days != 0:
			return fmt.Errorf("%w: goals: a day in two goals", ErrInvalid)
		}
		once = once || g.Days == 0
		seen |= g.Days
	}
	return nil
}

// goalsFrom checks a list of goals and turns it into the schedules a charger
// runs, in the one form the box keeps (tidyGoals). Its once goal has no
// instant until withOnceAt gives it one against the car's goals.
func goalsFrom(in []protocol.CarGoal) ([]loadpoint.Schedule, error) {
	if err := CheckGoals(in); err != nil {
		return nil, err
	}
	out := make([]loadpoint.Schedule, 0, len(in))
	for _, g := range in {
		s, err := scheduleFrom(g)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return tidyGoals(out), nil
}

// withOnceAt gives the once goal of a list that replaces prev the instant it
// is for (datedFrom).
func withOnceAt(goals, prev []loadpoint.Schedule, now time.Time, loc *time.Location) []loadpoint.Schedule {
	for i, g := range goals {
		if !g.Recurring {
			goals[i] = datedFrom(g, prev, now, loc)
		}
	}
	return goals
}

// goalDays is the weekdays a goal applies to: 0 for a once goal, and
// everyDay for a weekly goal whose mask is 0.
func goalDays(s loadpoint.Schedule) uint8 {
	if !s.Recurring {
		return 0
	}
	if s.Days&everyDay == 0 {
		return everyDay
	}
	return s.Days & everyDay
}

// tidyGoals is the one form the box keeps of a list: weekly goals alike but
// for their days are one, a goal for every day has mask 0 as a loadpoint
// schedule does, and the weekly goals come in the order of their first
// weekday, the once goal last.
func tidyGoals(goals []loadpoint.Schedule) []loadpoint.Schedule {
	if len(goals) == 0 {
		return nil
	}
	out := make([]loadpoint.Schedule, 0, len(goals))
next:
	for _, g := range goals {
		if d := goalDays(g); d != 0 {
			for i := range out {
				o := &out[i]
				if od := goalDays(*o); od != 0 && alike(*o, g) {
					o.Days = od | d
					continue next
				}
			}
		}
		out = append(out, g)
	}
	for i := range out {
		if out[i].Recurring && out[i].Days&everyDay == everyDay {
			out[i].Days = 0
		}
	}
	slices.SortStableFunc(out, func(a, b loadpoint.Schedule) int {
		return bits.TrailingZeros8(goalDays(a)) - bits.TrailingZeros8(goalDays(b))
	})
	return out
}

// alike reports two weekly goals that differ only in their days.
func alike(a, b loadpoint.Schedule) bool {
	a.Days = b.Days
	return sameGoal(a, b)
}

// datedFrom gives a once goal written over prev, the car's goals, the
// instant it is for. A once goal alike the car's keeps that one's instant,
// so a client that writes back the goals it read does not move a once goal
// to its next ready time, even one past its time that a charger still holds
// due. Any other once goal is dated from now.
func datedFrom(s loadpoint.Schedule, prev []loadpoint.Schedule, now time.Time, loc *time.Location) loadpoint.Schedule {
	if s.Recurring {
		return s
	}
	for _, o := range prev {
		if !o.Recurring && o.FirstDeadlineMS > 0 && sameGoal(o, s) {
			s.FirstDeadlineMS = o.FirstDeadlineMS
			return s
		}
	}
	return dated(s, now, loc)
}

// dated gives a once goal the instant it is for: the next time its ready
// time comes after now, in loc.
func dated(s loadpoint.Schedule, now time.Time, loc *time.Location) loadpoint.Schedule {
	if !s.Recurring {
		s.FirstDeadlineMS = s.NextDeadlineUTC(now, loc).UnixMilli()
	}
	return s
}

// onceAt is the instant a once goal is for; zero for a weekly goal.
func onceAt(s loadpoint.Schedule) time.Time {
	if s.Recurring || s.FirstDeadlineMS <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(s.FirstDeadlineMS)
}

// withGoal is goals after a client that knows one goal per car writes one
// (docs/cars.md, Clients that know one goal). It takes exactly the days it
// names: a weekly goal takes its weekdays from the goals that have them, and
// those goals keep their other days; a once goal takes the place of the
// car's once goal, and keeps its instant when alike it (datedFrom). A goal
// without a level removes what it names and adds nothing. Nothing else
// changes.
func withGoal(goals []loadpoint.Schedule, g loadpoint.Schedule, now time.Time, loc *time.Location) []loadpoint.Schedule {
	days := goalDays(g)
	out := make([]loadpoint.Schedule, 0, len(goals)+1)
	for _, o := range goals {
		od := goalDays(o)
		switch {
		case (od == 0) != (days == 0):
			// A once goal and a weekly goal never take each other's place.
			out = append(out, o)
		case od == 0:
			// The new once goal takes the place of the old.
		default:
			if rest := od &^ days; rest != 0 {
				o.Recurring, o.Days = true, rest
				out = append(out, o)
			}
		}
	}
	if g = goalOnly(g); g.HasTarget() {
		out = append(out, datedFrom(g, goals, now, loc))
	}
	return tidyGoals(out)
}

// goalsOf is a single goal as a list: one goal, or none. A once goal in it
// has no instant until the runtime dates it (dateOnce).
func goalsOf(g loadpoint.Schedule) []loadpoint.Schedule {
	if g = goalOnly(g); g.HasTarget() {
		return []loadpoint.Schedule{g}
	}
	return nil
}

// dateOnce gives a once goal saved before the car kept goals per day the
// instant it is for, as the charger reads it after a restart: the next time
// its ready time comes. One to the car's own limit keeps the instant it was
// saved for. It reports whether it dated one.
func dateOnce(goals []loadpoint.Schedule, now time.Time, loc *time.Location) bool {
	for i, g := range goals {
		if !g.Recurring && g.FirstDeadlineMS <= 0 {
			goals[i] = dated(g, now, loc)
			return true
		}
	}
	return false
}

// nextGoal is the goal for the car's next departure: its once goal while
// that waits, else of its weekly goals the one whose ready time comes first
// after now, in loc. A goal for today whose time has passed counts from its
// next day.
func nextGoal(goals []loadpoint.Schedule, now time.Time, loc *time.Location) loadpoint.Schedule {
	var (
		best loadpoint.Schedule
		at   time.Time
	)
	for _, g := range goals {
		if !g.Recurring {
			if onceAt(g).After(now) {
				return g
			}
			continue
		}
		if t := g.NextDeadlineUTC(now, loc); at.IsZero() || t.Before(at) {
			best, at = g, t
		}
	}
	return best
}

// heldDue reports a charger that runs a goal to the car's own limit whose
// ready time has passed while the car still charges to it. The charger keeps
// such a goal due rather than put the rest of its charge off to the next
// ready time (loadpoint.Manager.RollSchedules).
func heldDue(st loadpoint.State, now time.Time) bool {
	return st.PluggedIn && st.FinishAtVehicleLimit && !st.GoalComplete && !st.ChargingDeclined &&
		!st.TargetTime.IsZero() && !st.TargetTime.After(now)
}

// goalFor is the goal a charger runs for the car: the goal for its next
// departure, except while the charger holds one of the car's goals due
// (heldDue). That one stays, so the rest of its charge is not put off to
// another goal.
func goalFor(goals []loadpoint.Schedule, st loadpoint.State, now time.Time, loc *time.Location) loadpoint.Schedule {
	if heldDue(st, now) {
		for _, g := range goals {
			if sameGoal(g, st.Schedule) {
				return g
			}
		}
	}
	return nextGoal(goals, now, loc)
}

// endOnce is goals without a once goal whose instant has passed, unless the
// charger the car is on, st, still holds it due. It reports whether it took
// one out.
func endOnce(goals []loadpoint.Schedule, st loadpoint.State, now time.Time) ([]loadpoint.Schedule, bool) {
	for i, g := range goals {
		if g.Recurring || onceAt(g).After(now) || heldDue(st, now) && sameGoal(g, st.Schedule) {
			continue
		}
		out := slices.Delete(slices.Clone(goals), i, i+1)
		if len(out) == 0 {
			out = nil
		}
		return out, true
	}
	return goals, false
}

// chargerOfLocked is the state of the charger the car's session is on, or
// the zero state.
func (r *Runtime) chargerOfLocked(car *Car, byID map[string]loadpoint.State) loadpoint.State {
	if lp, s := r.sessionOfLocked(car.ID); s != nil {
		return byID[lp]
	}
	return loadpoint.State{}
}

// endOnceLocked takes each car's once goal out once it has passed.
func (r *Runtime) endOnceLocked(byID map[string]loadpoint.State, now time.Time) {
	for _, car := range r.rec.Cars {
		if goals, ended := endOnce(car.Goals, r.chargerOfLocked(car, byID), now); ended {
			car.Goals = goals
			r.dirty = true
		}
	}
}

// goalNowLocked is the goal the car runs now, and the one its view shows
// as goal: the charger's choice while the car is on one.
func (r *Runtime) goalNowLocked(car *Car, byID map[string]loadpoint.State, now time.Time) loadpoint.Schedule {
	return goalFor(car.Goals, r.chargerOfLocked(car, byID), now, r.deps.Loadpoints.Location())
}

// goalsNowLocked is the car's goals as its view shows them: without a once
// goal that has passed and that the next tick takes out.
func (r *Runtime) goalsNowLocked(car *Car, byID map[string]loadpoint.State, now time.Time) []loadpoint.Schedule {
	goals, _ := endOnce(car.Goals, r.chargerOfLocked(car, byID), now)
	return goals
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
