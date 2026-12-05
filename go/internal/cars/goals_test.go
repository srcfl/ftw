package cars

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/protocol"
)

// HannesB's Laddmål sheet: weekdays 80 % by 07:00, weekends 60 % by 10:00.
var (
	weekdays = protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x1F}
	weekends = protocol.CarGoal{TargetPermille: 600, ReadyByMin: 600, Days: 0x60}
)

func setGoals(t *testing.T, h *harness, id string, goals ...protocol.CarGoal) protocol.Car {
	t.Helper()
	if goals == nil {
		goals = []protocol.CarGoal{}
	}
	car, err := h.rt.SetGoal(id, GoalEdit{Goals: goals}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return car
}

func setOne(t *testing.T, h *harness, id string, g protocol.CarGoal) protocol.Car {
	t.Helper()
	car, err := h.rt.SetGoal(id, GoalEdit{One: &g}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return car
}

func wantGoals(t *testing.T, what string, car protocol.Car, want ...protocol.CarGoal) {
	t.Helper()
	if !slices.Equal(car.Goals, want) {
		t.Fatalf("%s: goals %+v, want %+v", what, car.Goals, want)
	}
}

// at moves the box's clock to t and runs a control tick there.
func (h *harness) at(t time.Time) {
	h.now = t.Add(-time.Second)
	h.tick(time.Second)
}

// expect checks the goal the car shows and the deadline and level the
// charger plans for.
func (h *harness) expect(what, id string, goal protocol.CarGoal, deadline time.Time) {
	h.t.Helper()
	car := h.car(id)
	if car.Goal == nil || *car.Goal != goal {
		h.t.Fatalf("%s: the car shows %+v, want %+v", what, car.Goal, goal)
	}
	st := h.state("easee")
	if !st.TargetTime.Equal(deadline) || st.TargetSoC != float64(goal.TargetPermille)/1000 {
		h.t.Fatalf("%s: the charger plans %.2f by %s, want %.2f by %s", what, st.TargetSoC,
			st.TargetTime.UTC(), float64(goal.TargetPermille)/1000, deadline.UTC())
	}
}

func utc(y int, mo time.Month, d, hh, mm int) time.Time {
	return time.Date(y, mo, d, hh, mm, 0, 0, time.UTC)
}

// A car stored with one goal, as a box saved it before goals per day, reads
// back as a list of that goal, and the charger plans exactly as before.
func TestAStoredGoalBecomesAListOfOne(t *testing.T) {
	before := newHarness(t, homeConfig(), map[string]loadpoint.Schedule{"easee": homeGoal(t)}, nil)
	before.start()
	before.tick(time.Second)
	want := before.state("easee")

	// The row as a release before goals per day wrote it: the goal under
	// goal, and no goals.
	raw, _ := before.kv.LoadConfig(StoreKey)
	var old map[string]any
	if err := json.Unmarshal([]byte(raw), &old); err != nil {
		t.Fatal(err)
	}
	for _, c := range old["cars"].([]any) {
		delete(c.(map[string]any), "goals")
	}
	b, _ := json.Marshal(old)
	kv := &memKV{rows: map[string]string{StoreKey: string(b)}}

	// No loadpoint row this time: the charger's goal comes from the car.
	h := newHarness(t, homeConfig(), nil, kv)
	h.start()
	h.tick(time.Second)
	every := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x7F}
	car := h.only()
	wantGoals(t, "after the move", car, every)
	if car.Goal == nil || *car.Goal != every {
		t.Fatalf("goal %+v", car.Goal)
	}
	got := h.state("easee")
	if !goalEqual(got.Schedule, want.Schedule) || !got.TargetTime.Equal(want.TargetTime) || got.TargetSoC != want.TargetSoC {
		t.Fatalf("the charger plans %+v by %s, before %+v by %s", got.Schedule, got.TargetTime, want.Schedule, want.TargetTime)
	}
	var stored record
	raw, _ = kv.LoadConfig(StoreKey)
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	if c := stored.Cars[0]; len(c.Goals) != 1 || !goalEqual(c.Goals[0], homeGoal(t)) || !goalEqual(c.Goal, homeGoal(t)) {
		t.Fatalf("stored %s", raw)
	}
}

// A box rolled back to a release before goals per day reads goal: the goal
// for the next departure when the box last saved. What that release saves
// comes back as a list of one.
func TestARollbackKeepsTheNextGoal(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	id := h.only().ID
	setGoals(t, h, id, weekdays, weekends)
	h.at(utc(2026, 10, 17, 8, 0)) // Saturday
	h.rt.mu.Lock()
	h.rt.dirty = true
	if err := h.rt.saveLocked(); err != nil {
		t.Fatal(err)
	}
	h.rt.mu.Unlock()
	raw, _ := h.kv.LoadConfig(StoreKey)
	var stored record
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	if g := carGoal(stored.Cars[0].Goal); g == nil || *g != weekends {
		t.Fatalf("a rolled-back box would read %+v", g)
	}

	// The older release saves its own goal and drops goals.
	var old map[string]any
	_ = json.Unmarshal([]byte(raw), &old)
	c := old["cars"].([]any)[0].(map[string]any)
	delete(c, "goals")
	c["goal"] = map[string]any{"soc": 0.5, "time_of_day_min": 360, "recurring": true}
	b, _ := json.Marshal(old)
	again := newHarness(t, homeConfig(), nil, &memKV{rows: map[string]string{StoreKey: string(b)}})
	again.start()
	wantGoals(t, "rolled forward", again.only(), protocol.CarGoal{TargetPermille: 500, ReadyByMin: 360, Days: 0x7F})
}

// The charger runs the goal for the car's next departure. A goal whose time
// today has passed counts from its next day, and the weekend's goal takes
// over from the weekdays' and gives way again.
func TestTheGoalForTheNextDepartureRuns(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	id := h.only().ID
	car := setGoals(t, h, id, weekends, weekdays)
	wantGoals(t, "in the order of their first day", car, weekdays, weekends)

	for _, step := range []struct {
		what     string
		at       time.Time
		goal     protocol.CarGoal
		deadline time.Time
	}{
		{"Thursday evening", utc(2026, 10, 15, 18, 0), weekdays, utc(2026, 10, 16, 7, 0)},
		{"Friday before seven", utc(2026, 10, 16, 6, 0), weekdays, utc(2026, 10, 16, 7, 0)},
		{"Friday after seven", utc(2026, 10, 16, 7, 1), weekends, utc(2026, 10, 17, 10, 0)},
		{"Saturday after ten", utc(2026, 10, 17, 10, 1), weekends, utc(2026, 10, 18, 10, 0)},
		{"Sunday after ten", utc(2026, 10, 18, 10, 1), weekdays, utc(2026, 10, 19, 7, 0)},
	} {
		h.at(step.at)
		h.expect(step.what, id, step.goal, step.deadline)
	}

	// Plugged in, the session's charger runs the same goal.
	h.plug("easee", "s1")
	h.at(utc(2026, 10, 23, 7, 1)) // Friday after seven
	h.expect("plugged in, Friday after seven", id, weekends, utc(2026, 10, 24, 10, 0))
}

// Midnight is the box's, not UTC's: Sunday 23:45 in Stockholm is still
// Sunday 22:45 UTC, and the goal for Monday 00:30 is the next one.
func TestGoalsAcrossMidnightInTheBoxsZone(t *testing.T) {
	stockholm, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Skip(err)
	}
	h := newHarness(t, homeConfig(), nil, nil)
	h.mgr.SetLocation(stockholm)
	h.start()
	id := h.only().ID
	sunday := protocol.CarGoal{TargetPermille: 500, ReadyByMin: 23 * 60, Days: 0x40}
	monday := protocol.CarGoal{TargetPermille: 700, ReadyByMin: 30, Days: 0x01}
	setGoals(t, h, id, sunday, monday)

	h.at(utc(2026, 11, 1, 21, 0)) // Sunday 22:00 CET
	h.expect("Sunday 22:00", id, sunday, utc(2026, 11, 1, 22, 0))
	h.at(utc(2026, 11, 1, 22, 45)) // Sunday 23:45 CET
	h.expect("Sunday 23:45", id, monday, utc(2026, 11, 1, 23, 30))
	h.at(utc(2026, 11, 1, 23, 31)) // Monday 00:31 CET
	h.expect("Monday 00:31", id, sunday, utc(2026, 11, 8, 22, 0))
}

// A ready time the clock skips in spring is met at the end of the skipped
// hour, and one it repeats in autumn is met the first time, once.
func TestGoalsOverDaylightSaving(t *testing.T) {
	stockholm, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Skip(err)
	}
	h := newHarness(t, homeConfig(), nil, nil)
	h.mgr.SetLocation(stockholm)
	h.start()
	id := h.only().ID
	sunday := protocol.CarGoal{TargetPermille: 600, ReadyByMin: 150, Days: 0x40} // 02:30
	rest := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x3F}
	setGoals(t, h, id, sunday, rest)

	// 29 March 2026: 02:00 CET becomes 03:00 CEST.
	h.at(utc(2026, 3, 28, 22, 0))
	h.expect("Saturday before spring", id, sunday, utc(2026, 3, 29, 1, 0))
	h.at(utc(2026, 3, 29, 1, 1))
	h.expect("Sunday after the skipped hour", id, rest, utc(2026, 3, 30, 5, 0))

	// 25 October 2026: 03:00 CEST becomes 02:00 CET, and 02:30 comes twice.
	h.at(utc(2026, 10, 24, 22, 0))
	h.expect("Saturday before autumn", id, sunday, utc(2026, 10, 25, 0, 30))
	h.at(utc(2026, 10, 25, 0, 31))
	h.expect("between the two 02:30s", id, rest, utc(2026, 10, 26, 6, 0))
}

// A client that knows one goal per car reads the goal for the next
// departure, and a goal it writes takes exactly the days it names. A goal
// it overlaps keeps its other days; a goal without a level takes its days
// out; only clear removes every goal.
func TestAOneGoalWriteTakesOnlyItsDays(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	id := h.only().ID
	every := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x7F}
	early := protocol.CarGoal{TargetPermille: 600, ReadyByMin: 360, Days: 0x1F}
	setOne(t, h, id, every)
	weekend := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x60}
	wantGoals(t, "weekdays over every day", setOne(t, h, id, early), early, weekend)
	if car := h.car(id); car.Goal == nil || *car.Goal != early {
		t.Fatalf("on Thursday an old client reads %+v", car.Goal)
	}

	later := protocol.CarGoal{TargetPermille: 900, ReadyByMin: 450, Days: 0x1F}
	wantGoals(t, "a new level on the same days", setOne(t, h, id, later), later, weekend)
	monToThu := protocol.CarGoal{TargetPermille: 850, ReadyByMin: 450, Days: 0x0F}
	friday := protocol.CarGoal{TargetPermille: 900, ReadyByMin: 450, Days: 0x10}
	wantGoals(t, "Monday to Thursday", setOne(t, h, id, monToThu), monToThu, friday, weekend)

	// The charger's own route, as an app from before cars and the box's
	// charger card write it.
	if ok, err := h.mgr.SetScheduleChecked("easee", loadpoint.NewSchedule(.7, 480, true, 0x10, false)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	friday = protocol.CarGoal{TargetPermille: 700, ReadyByMin: 480, Days: 0x10}
	wantGoals(t, "Friday through the charger", h.car(id), monToThu, friday, weekend)

	sunday := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x40}
	wantGoals(t, "Saturday without a level", setOne(t, h, id, protocol.CarGoal{ReadyByMin: 420, Days: 0x20}), monToThu, friday, sunday)
	wantGoals(t, "Friday alike Monday to Thursday",
		setOne(t, h, id, protocol.CarGoal{TargetPermille: 850, ReadyByMin: 450, Days: 0x10}),
		protocol.CarGoal{TargetPermille: 850, ReadyByMin: 450, Days: 0x1F}, sunday)
	wantGoals(t, "every day", setOne(t, h, id, every), every)

	setGoals(t, h, id, weekdays, weekends)
	car, err := h.rt.SetGoal(id, GoalEdit{Clear: true}, nil)
	if err != nil || car.Goal != nil || len(car.Goals) != 0 {
		t.Fatalf("clear: %+v %v", car, err)
	}
	if st := h.state("easee"); st.Schedule.HasTarget() || !st.TargetTime.IsZero() {
		t.Fatalf("the charger kept a goal: %+v by %s", st.Schedule, st.TargetTime)
	}
}

// A once goal sits beside the week. It is for the next time its ready time
// comes, and it wins until then, even over a weekly goal due before it.
// Then it goes and the week carries on. A weekly write leaves it alone, and
// a once write takes only its place.
func TestAOnceGoalSitsBesideTheWeek(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	id := h.only().ID
	setGoals(t, h, id, weekdays, weekends)

	trip := protocol.CarGoal{TargetPermille: 1000, ReadyByMin: 300} // 05:00
	wantGoals(t, "beside the week", setOne(t, h, id, trip), weekdays, weekends, trip)
	h.tick(time.Second)
	h.expect("Thursday evening", id, trip, utc(2026, 10, 16, 5, 0))

	late := protocol.CarGoal{TargetPermille: 500, ReadyByMin: 600} // 10:00
	wantGoals(t, "one once goal", setOne(t, h, id, late), weekdays, weekends, late)
	h.at(utc(2026, 10, 16, 6, 0))
	h.expect("Friday at six, the weekday goal due first", id, late, utc(2026, 10, 16, 10, 0))
	h.at(utc(2026, 10, 16, 10, 1))
	h.expect("after it", id, weekends, utc(2026, 10, 17, 10, 0))
	wantGoals(t, "after it", h.car(id), weekdays, weekends)

	setOne(t, h, id, late)
	wantGoals(t, "a weekly write", setOne(t, h, id, weekdays), weekdays, weekends, late)
	wantGoals(t, "a once write without a level", setOne(t, h, id, protocol.CarGoal{ReadyByMin: 600}), weekdays, weekends)

	wantGoals(t, "in a list", setGoals(t, h, id, late, weekends, weekdays), weekdays, weekends, late)
	if _, err := h.rt.SetGoal(id, GoalEdit{Goals: []protocol.CarGoal{late, trip}}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("two once goals: %v", err)
	}
	every := protocol.CarGoal{TargetPermille: 700, ReadyByMin: 420, Days: 0x7F}
	wantGoals(t, "every day", setOne(t, h, id, every), every, late)
}

// A car stored with a once goal, as a release before goals per day saved
// it, keeps it for the next time its ready time comes, as the charger read
// it after a restart. Once that has passed it goes.
func TestAStoredOnceGoalKeepsItsTime(t *testing.T) {
	before := newHarness(t, homeConfig(), nil, nil)
	before.start()
	raw, _ := before.kv.LoadConfig(StoreKey)
	var old map[string]any
	if err := json.Unmarshal([]byte(raw), &old); err != nil {
		t.Fatal(err)
	}
	c := old["cars"].([]any)[0].(map[string]any)
	delete(c, "goals")
	c["goal"] = map[string]any{"soc": 0.9, "time_of_day_min": 300, "recurring": false}
	b, _ := json.Marshal(old)

	h := newHarness(t, homeConfig(), nil, &memKV{rows: map[string]string{StoreKey: string(b)}})
	h.start()
	h.tick(time.Second)
	once := protocol.CarGoal{TargetPermille: 900, ReadyByMin: 300}
	id := h.only().ID
	wantGoals(t, "after the move", h.car(id), once)
	h.expect("Thursday evening", id, once, utc(2026, 10, 16, 5, 0))
	h.at(utc(2026, 10, 16, 5, 1))
	if car := h.car(id); car.Goal != nil || len(car.Goals) != 0 {
		t.Fatalf("a passed once goal stayed: %+v", car)
	}
	if st := h.state("easee"); st.Schedule.HasTarget() {
		t.Fatalf("the charger kept it: %+v", st.Schedule)
	}
}

// The charger's routes and a goal set by charger_id follow the same rules
// as car.goal.set: they take the days they name, a once goal sits beside the
// week, and only a clear removes every goal, also while the charger keeps
// the site's battery rule. In Stockholm the charger reads such a clear as a
// goal at 01:00 without a level, so the clear has to say what it is.
func TestTheChargerWritesOnlyTheDaysItNames(t *testing.T) {
	stockholm, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Skip(err)
	}
	h := newHarness(t, homeConfig(), nil, nil)
	h.mgr.SetLocation(stockholm)
	h.start()
	id := h.only().ID
	setGoals(t, h, id, weekdays, weekends)
	h.plug("easee", "s1")
	if st := h.state("easee"); st.CarID != id {
		t.Fatalf("the session's car is %q", st.CarID)
	}

	session := func(edit GoalEdit) {
		t.Helper()
		if _, err := h.rt.SetSessionGoal("easee", edit, nil); err != nil {
			t.Fatal(err)
		}
	}
	trip := protocol.CarGoal{TargetPermille: 1000, ReadyByMin: 300}
	session(GoalEdit{One: &trip})
	wantGoals(t, "once by charger", h.car(id), weekdays, weekends, trip)
	friday := protocol.CarGoal{TargetPermille: 700, ReadyByMin: 480, Days: 0x10}
	session(GoalEdit{One: &friday})
	monToThu := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x0F}
	wantGoals(t, "Friday by charger", h.car(id), monToThu, friday, weekends, trip)

	// The schedule route: Sunday without a level, then once without one.
	if ok, err := h.mgr.SetScheduleChecked("easee", loadpoint.NewSchedule(0, 600, true, 0x40, false)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	saturday := protocol.CarGoal{TargetPermille: 600, ReadyByMin: 600, Days: 0x20}
	wantGoals(t, "Sunday off by route", h.car(id), monToThu, friday, saturday, trip)
	if ok, err := h.mgr.SetScheduleChecked("easee", loadpoint.NewSchedule(0, 300, false, 0, false)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	wantGoals(t, "once off by route", h.car(id), monToThu, friday, saturday)

	// The route's null clears every goal.
	if ok, err := h.mgr.ClearScheduleChecked("easee"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	wantGoals(t, "cleared by route", h.car(id))

	// clear by charger_id, with the site's battery rule on the charger.
	ruled := loadpoint.NewSchedule(.8, 420, true, 0x1F, false)
	ruled.SurplusUnlockBatSoC = .5
	if ok, err := h.mgr.SetScheduleChecked("easee", ruled); !ok || err != nil {
		t.Fatal(ok, err)
	}
	setOne(t, h, id, weekends)
	wantGoals(t, "the week again", h.car(id), weekdays, weekends)
	session(GoalEdit{Clear: true})
	wantGoals(t, "cleared by charger", h.car(id))
	if st := h.state("easee"); st.Schedule.HasTarget() || st.Schedule.SurplusUnlockBatSoC != .5 {
		t.Fatalf("the charger holds %+v", st.Schedule)
	}
}

// Core checks every list as it arrives and keeps one form of it. A refused
// list changes nothing.
func TestTheBoxChecksAndFoldsAListOfGoals(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	id := h.only().ID
	setGoals(t, h, id, weekdays, weekends)

	nine := make([]protocol.CarGoal, 9)
	for i := range nine {
		nine[i] = protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 1 << (i % 7)}
	}
	for what, goals := range map[string][]protocol.CarGoal{
		"a day in two goals":  {weekdays, {TargetPermille: 600, ReadyByMin: 600, Days: 0x41}},
		"two once goals":      {{TargetPermille: 600, ReadyByMin: 600}, {TargetPermille: 800, ReadyByMin: 420}},
		"nine goals":          nine,
		"no level":            {{ReadyByMin: 420, Days: 0x1F}},
		"a ready time of 24h": {{TargetPermille: 800, ReadyByMin: 1440, Days: 0x1F}},
		"over 100 %":          {{TargetPermille: 1001, ReadyByMin: 420, Days: 0x1F}},
		"an eighth weekday":   {{TargetPermille: 800, ReadyByMin: 420, Days: 0x80}},
	} {
		if _, err := h.rt.SetGoal(id, GoalEdit{Goals: goals}, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
	wantGoals(t, "after refusals", h.car(id), weekdays, weekends)

	// Goals alike but for their days are one.
	mon := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x01}
	tue := protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x02}
	wed := protocol.CarGoal{TargetPermille: 600, ReadyByMin: 600, Days: 0x04}
	wantGoals(t, "folded", setGoals(t, h, id, wed, tue, mon),
		protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x03}, wed)
	week := make([]protocol.CarGoal, 7)
	for i := range week {
		week[i] = protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 1 << i}
	}
	wantGoals(t, "seven days alike", setGoals(t, h, id, week...), protocol.CarGoal{TargetPermille: 800, ReadyByMin: 420, Days: 0x7F})

	// An empty list is no goal.
	car := setGoals(t, h, id)
	if car.Goal != nil || len(car.Goals) != 0 {
		t.Fatalf("empty list: %+v", car)
	}
	h.tick(time.Second)
	if st := h.state("easee"); st.Schedule.HasTarget() || !st.TargetTime.IsZero() {
		t.Fatalf("the charger kept a goal: %+v", st.Schedule)
	}
}

// A visitor's session has one goal; a list names the car by its id.
func TestAListOfGoalsNamesTheCar(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	h.plug("easee", "s1")
	if _, err := h.rt.SetSessionGoal("easee", GoalEdit{Goals: []protocol.CarGoal{weekdays}}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("goals by charger: %v", err)
	}
}

// car.add carries the list as GET /api/cars has it, and a list wins over a
// single goal. An app that knows one goal per car copies that goal, which
// takes the place of the goals it shares a day with.
func TestCarAddCarriesTheGoals(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	car := h.add(protocol.Car{Name: "Volvo", CapacityWh: 69000, Goal: &weekends, Goals: []protocol.CarGoal{weekends, weekdays}})
	wantGoals(t, "added", car, weekdays, weekends)

	later := protocol.CarGoal{TargetPermille: 900, ReadyByMin: 450, Days: 0x1F}
	again, err := h.rt.Add(protocol.Car{ID: car.ID, Name: "Volvo", Goal: &later})
	if err != nil {
		t.Fatal(err)
	}
	wantGoals(t, "copied by an old app", again, later, weekends)

	if _, err := h.rt.Add(protocol.Car{ID: car.ID, Name: "Volvo", Goals: []protocol.CarGoal{weekdays, weekdays}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bad list: %v", err)
	}
	wantGoals(t, "after a refused add", h.car(car.ID), later, weekends)
}

// A goal to the car's own limit that is due and not done stays on the
// charger past its ready time, as with one goal, rather than giving way to
// another day's goal.
func TestADueGoalToTheCarsLimitStays(t *testing.T) {
	friday := loadpoint.NewSchedule(0, 420, true, 0x10, true)
	weekend, _ := scheduleFrom(weekends)
	goals := []loadpoint.Schedule{friday, weekend}
	at := utc(2026, 10, 16, 7, 30)
	st := loadpoint.State{PluggedIn: true, FinishAtVehicleLimit: true, TargetTime: utc(2026, 10, 16, 7, 0), Schedule: friday}
	if got := goalFor(goals, st, at, time.UTC); !sameGoal(got, friday) {
		t.Fatalf("a due goal gave way to %+v", got)
	}
	st.GoalComplete = true
	if got := goalFor(goals, st, at, time.UTC); !sameGoal(got, weekend) {
		t.Fatalf("a done goal stayed: %+v", got)
	}
}

// runs checks the goal the charger runs: to the car's own limit, or to soc,
// by deadline.
func (h *harness) runs(what string, finish bool, soc float64, deadline time.Time) {
	h.t.Helper()
	st := h.state("easee")
	if st.FinishAtVehicleLimit != finish || !st.TargetTime.Equal(deadline) || !finish && st.TargetSoC != soc {
		h.t.Fatalf("%s: the charger runs limit=%v %.2f by %s, want limit=%v %.2f by %s", what,
			st.FinishAtVehicleLimit, st.TargetSoC, st.TargetTime.UTC(), finish, soc, deadline.UTC())
	}
}

// stops is the car on s1 no longer asking for current, for longer than the
// charger waits.
func (h *harness) stops() {
	for range 2 {
		h.now = h.now.Add(loadpoint.SessionCompletionTimeout)
		h.mgr.ObserveSession("easee", true, 0, h.wh["easee"], false, "easee:EH1", "s1")
	}
	h.tick(time.Second)
	h.tick(time.Second)
}

// Through the charger: Friday's goal to the car's own limit is due at 07:00
// and the car still charges at 07:30. The charger keeps it due rather than
// hand over to the weekend's goal; once the car stops taking current, the
// weekend's goal runs. A once goal to the car's limit stays the same way,
// and then goes.
func TestAGoalToTheCarsLimitHandsOverToTheWeekend(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	id := h.only().ID
	friday := protocol.CarGoal{ReadyByMin: 420, Days: 0x10, FinishAtLimit: true}
	setGoals(t, h, id, friday, weekends)

	runs, stops := h.runs, h.stops

	h.at(utc(2026, 10, 16, 5, 0))
	h.plug("easee", "s1")
	h.tick(time.Second)
	runs("Friday at five", true, 1, utc(2026, 10, 16, 7, 0))
	h.deliver("easee", "s1", 14000) // two hours at 7 kW
	h.at(utc(2026, 10, 16, 7, 30))
	runs("Friday at half past seven, still charging", true, 1, utc(2026, 10, 16, 7, 0))
	if car := h.car(id); car.Goal == nil || *car.Goal != friday {
		t.Fatalf("the car shows %+v", car.Goal)
	}
	stops()
	runs("the car stopped", false, .6, utc(2026, 10, 17, 10, 0))
	h.unplug("easee")

	trip := protocol.CarGoal{ReadyByMin: 360, FinishAtLimit: true} // 06:00
	h.at(utc(2026, 10, 19, 4, 0))                                  // Monday
	wantGoals(t, "a trip beside the week", setOne(t, h, id, trip), friday, weekends, trip)
	h.plug("easee", "s1")
	h.tick(time.Second)
	runs("Monday at four", true, 1, utc(2026, 10, 19, 6, 0))
	h.deliver("easee", "s1", 21000)
	h.at(utc(2026, 10, 19, 7, 30))
	runs("Monday at half past seven, still charging", true, 1, utc(2026, 10, 19, 6, 0))
	wantGoals(t, "still charging", h.car(id), friday, weekends, trip)
	stops()
	wantGoals(t, "the car stopped", h.car(id), friday, weekends)
	runs("the car stopped", true, 1, utc(2026, 10, 23, 7, 0))
}

// A client that writes back the goals it read, with another day changed,
// or an old client that saves the once goal it shows, leaves the once goal
// for the time it was set for. Past that time and still charging, it goes
// when the car stops, and does not come back the next morning.
func TestAGoalWrittenBackKeepsTheOnceGoalsTime(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	id := h.only().ID
	trip := protocol.CarGoal{ReadyByMin: 360, FinishAtLimit: true} // 06:00
	h.at(utc(2026, 10, 19, 4, 0))                                  // Monday
	setGoals(t, h, id, weekdays, weekends, trip)
	h.plug("easee", "s1")
	h.tick(time.Second)
	h.deliver("easee", "s1", 21000)
	h.at(utc(2026, 10, 19, 7, 30))
	h.runs("past its time, still charging", true, 1, utc(2026, 10, 19, 6, 0))

	read := h.car(id)
	wantGoals(t, "read", read, weekdays, weekends, trip)
	sunday := protocol.CarGoal{TargetPermille: 700, ReadyByMin: 600, Days: 0x40}
	saturday := protocol.CarGoal{TargetPermille: 600, ReadyByMin: 600, Days: 0x20}
	setGoals(t, h, id, read.Goals[0], saturday, sunday, read.Goals[2])
	setOne(t, h, id, *read.Goal)
	h.tick(time.Second)
	wantGoals(t, "written back", h.car(id), weekdays, saturday, sunday, trip)
	h.runs("written back", true, 1, utc(2026, 10, 19, 6, 0))

	h.stops()
	wantGoals(t, "the car stopped", h.car(id), weekdays, saturday, sunday)
	h.runs("the car stopped", false, .8, utc(2026, 10, 20, 7, 0))
	h.unplug("easee")
	h.at(utc(2026, 10, 20, 5, 0))
	wantGoals(t, "the next morning", h.car(id), weekdays, saturday, sunday)
}
