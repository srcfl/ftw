package fullcharge

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
)

const day = 24 * time.Hour

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// rig steps a keeper a minute at a time.
type rig struct {
	t      *testing.T
	k      *Keeper
	now    time.Time
	b      []Battery
	plan   bool
	block  bool
	prices time.Duration
	last   Output
	saves  int
	// pick answers a search; nil leaves it open.
	pick func(Search, time.Time) (*mpc.FullChargeWindow, bool)
	// asked are the searches made.
	asked []Search
}

func newRig(t *testing.T, days int, lastFull time.Time) *rig {
	r := &rig{t: t, k: New(""), now: t0, plan: true, prices: 30 * time.Hour,
		b: []Battery{{Driver: "a", Days: days, Ready: true, SoC: 0.5, Full: 1}}}
	r.k.Seed("a", lastFull)
	r.pick = func(s Search, now time.Time) (*mpc.FullChargeWindow, bool) {
		from := now.Add(4 * time.Hour)
		return &mpc.FullChargeWindow{Drivers: s.Drivers, FromMs: from.UnixMilli(), UntilMs: from.Add(WindowLength).UnixMilli(), CostOre: 120}, false
	}
	return r
}

func (r *rig) step() Output {
	r.now = r.now.Add(time.Minute)
	r.last = r.k.Step(r.now, Input{Batteries: r.b, CanPlan: r.plan, Blocked: r.block, PricesUntil: r.now.Add(r.prices)})
	if r.last.Save {
		r.saves++
	}
	if s := r.last.Search; s != nil {
		r.asked = append(r.asked, *s)
		if r.pick != nil {
			w, none := r.pick(*s, r.now)
			r.k.Found(w, none, r.now)
		}
	}
	return r.last
}

func (r *rig) run(d time.Duration) {
	for end := r.now.Add(d); r.now.Before(end); {
		r.step()
	}
}

func (r *rig) status() Status {
	r.t.Helper()
	s := r.k.Status(r.now, r.plan)
	if len(s) == 0 {
		r.t.Fatal("no status")
	}
	return s[0]
}

func (r *rig) wantState(want string) {
	r.t.Helper()
	if got := r.status().State; got != want {
		r.t.Fatalf("%s: state %q, want %q (%+v)", r.now.Sub(t0), got, want, r.status())
	}
}

func TestNothingHappensUntilItIsDue(t *testing.T) {
	r := newRig(t, 14, t0)
	r.run(12 * day)
	if len(r.asked) != 0 {
		t.Fatalf("asked for hours %d times, 12 days after a full charge", len(r.asked))
	}
	r.wantState(StateNotDue)
	r.run(13 * time.Hour) // a day and a half ahead
	if len(r.asked) != 1 || !r.asked[0].By.Equal(t0.Add(14*day)) {
		t.Fatalf("searches %+v, want one with the due time as its end", r.asked)
	}
	r.wantState(StatePlanned)
}

func TestAPlannedFullChargeIsHeldAndRestartsTheClock(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.step()
	if w := r.k.Window(); w == nil || w.CostOre != 120 {
		t.Fatalf("window %+v, want the one found", w)
	}
	if hold, ok := r.k.Holds(r.now)["a"]; !ok || hold {
		t.Fatalf("before the window: lifted %v held %v, want lifted and free to discharge", ok, hold)
	}
	r.run(4 * time.Hour)
	if hold := r.k.Holds(r.now)["a"]; !hold {
		t.Fatal("not held in its window")
	}
	r.wantState(StateCharging)
	r.b[0].SoC = 0.993
	r.run(HoldTime - 5*time.Minute)
	r.wantState(StateHolding)
	r.run(10 * time.Minute)
	if r.k.Window() != nil || r.k.Holds(r.now) != nil {
		t.Fatal("the window outlived the full charge")
	}
	r.wantState(StateNotDue)
	if s := r.status(); s.LastFullMs == nil || *s.DueMs < r.now.Add(13*day).UnixMilli() {
		t.Fatalf("status %+v, want the clock started over", s)
	}
}

func TestAFullChargeFromTheSunRestartsTheClock(t *testing.T) {
	r := newRig(t, 14, t0.Add(-10*day))
	r.b[0].SoC = 1
	r.run(HoldTime + 2*time.Minute)
	r.b[0].SoC = 0.4
	r.run(10 * day)
	if len(r.asked) != 0 {
		t.Fatal("planned a full charge though the sun gave one 10 days ago")
	}
}

func TestATouchOfTheTopIsNotAFullCharge(t *testing.T) {
	r := newRig(t, 14, t0.Add(-10*day))
	for range 6 {
		r.b[0].SoC = 1
		r.run(HoldTime - 10*time.Minute)
		r.b[0].SoC = 0.9
		r.run(time.Hour)
	}
	if s := r.status(); *s.LastFullMs != t0.Add(-10*day).UnixMilli() {
		t.Fatalf("short stays at the top counted as a full charge: %+v", s)
	}
}

// One high cell stops the charge early in a pack out of balance. Waiting at
// 100 % would never end; the level the BMS allows is what counts.
func TestABatteryThatTakesNoMoreIsFull(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.run(5 * time.Hour)
	r.b[0].SoC, r.b[0].OrderedW, r.b[0].ActualW = 0.96, 2000, 10
	r.run(refusedFor + HoldTime + 5*time.Minute)
	r.wantState(StateNotDue)
	if s := r.status(); s.LastFullSoC != 0.96 {
		t.Fatalf("status %+v, want the level it stopped at", s)
	}
	// The driver can say so itself, and then FTW orders nothing.
	r = newRig(t, 14, t0.Add(-20*day))
	r.run(5 * time.Hour)
	r.b[0].SoC, r.b[0].TakesNoCharge = 0.97, true
	r.run(refusedFor + HoldTime + 5*time.Minute)
	r.wantState(StateNotDue)
	// One that discharges does not refuse a charge, whatever the last order.
	r = newRig(t, 14, t0.Add(-10*day))
	r.b[0].SoC, r.b[0].OrderedW, r.b[0].ActualW = 0.97, 3000, -400
	r.run(4 * time.Hour)
	if s := r.status(); *s.LastFullMs != t0.Add(-10*day).UnixMilli() {
		t.Fatalf("a battery that discharges counted as full: %+v", s)
	}
	// Further down it is not full, whatever stops it.
	r = newRig(t, 14, t0.Add(-20*day))
	r.run(5 * time.Hour)
	r.b[0].SoC, r.b[0].OrderedW, r.b[0].ActualW = 0.90, 2000, 10
	r.run(4 * time.Hour)
	if s := r.status(); *s.LastFullMs != t0.Add(-20*day).UnixMilli() {
		t.Fatalf("a battery stopped at 90 %% counted as full: %+v", s)
	}
}

func TestABatterysOwnCeilingIsItsTop(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.b[0].Full, r.b[0].SoC = 0.9, 0.9
	r.run(HoldTime + 5*time.Minute)
	r.wantState(StateNotDue)
}

func TestASlowBatteryGetsMoreTimeThenRetriesLater(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.run(4*time.Hour + time.Minute)
	r.b[0].SoC = 0.95
	r.run(WindowLength + time.Hour)
	if r.k.Window() == nil {
		t.Fatal("gave up on a battery close to the top")
	}
	r.run(3 * time.Hour)
	if r.k.Window() != nil {
		t.Fatal("the window never ends")
	}
	r.wantState(StateRetry)
	s := r.status()
	if s.Failed != 1 || s.ReachedSoC != 0.95 || time.UnixMilli(*s.RetryMs).Sub(r.now) > day {
		t.Fatalf("status %+v, want one failure at 95 %% and a retry within a day", s)
	}
	// Each failure doubles the wait, up to the owner's interval.
	r.b[0].SoC = 0.5
	var waits []int
	for range 6 {
		before := r.k.records["a"].Failed
		for r.k.records["a"].Failed == before {
			r.step()
		}
		waits = append(waits, int(time.UnixMilli(r.k.records["a"].RetryMs).Sub(r.now).Hours()/24+0.5))
	}
	if want := []int{2, 4, 8, 14, 14, 14}; !equal(waits, want) {
		t.Fatalf("days between attempts %v, want %v", waits, want)
	}
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTheWindowGoesWithTheReasonForIt(t *testing.T) {
	for name, change := range map[string]func(*rig){
		"manual mode or off the grid": func(r *rig) { r.plan = false },
		"owner's band":                func(r *rig) { r.block, r.pick = true, nil },
		"setting turned off":          func(r *rig) { r.b[0].Days = 0 },
		"battery removed":             func(r *rig) { r.b = []Battery{{Driver: "b", Full: 1}} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 14, t0.Add(-20*day))
			r.step()
			change(r)
			if out := r.step(); r.k.Window() != nil || !out.WindowChanged || !out.Save {
				t.Fatalf("window %+v, output %+v: want it dropped, replanned and saved", r.k.Window(), out)
			}
			if failed := r.k.records["a"].Failed; failed != 0 {
				t.Fatalf("counted as %d failures", failed)
			}
		})
	}
}

func TestNoHoursIsSaidAndAskedAgainLater(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.pick = func(Search, time.Time) (*mpc.FullChargeWindow, bool) { return nil, true }
	r.run(10 * time.Hour)
	r.wantState(StateNoHours)
	if n := len(r.asked); n != 4 {
		t.Fatalf("%d searches in ten hours, want one every three", n)
	}
	r.plan = false
	r.wantState(StateNoPlan)
}

func TestWaitsForADayOfPricesBeforeItIsDue(t *testing.T) {
	r := newRig(t, 14, t0.Add(-13*day))
	r.prices = 10 * time.Hour
	r.run(2 * time.Hour)
	if len(r.asked) != 0 {
		t.Fatal("chose from ten hours of prices a day before it was due")
	}
	r.prices = 30 * time.Hour
	r.step()
	if len(r.asked) != 1 {
		t.Fatal("did not choose when the next day's prices came")
	}
	late := newRig(t, 14, t0.Add(-15*day))
	late.prices = 10 * time.Hour
	late.step()
	if len(late.asked) != 1 {
		t.Fatal("overdue, and still waiting for prices")
	}
}

// restart is what a new start of FTW after the time off knows.
func (r *rig) restart(off time.Duration) {
	r.k = New(r.k.Stored())
	r.now = r.now.Add(off)
}

func TestARestartKeepsTheWindowAndHoldsAnew(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.run(4*time.Hour + time.Minute)
	r.b[0].SoC = 1
	r.run(90 * time.Minute)
	r.restart(time.Minute)
	r.k.Step(r.now, Input{CanPlan: true}) // no driver has reported yet
	if r.k.Window() == nil {
		t.Fatal("the window did not survive the restart")
	}
	r.run(HoldTime - 5*time.Minute)
	r.wantState(StateHolding)
	r.run(10 * time.Minute)
	r.wantState(StateNotDue)
	if r.k.Window() != nil {
		t.Fatal("the window outlived the full charge")
	}
	if New("{broken").Window() != nil {
		t.Fatal("made a window from a broken record")
	}
}

// What FTW did not see is not a hold: not the days before a restart, the time
// it was off, a driver that was gone, or hours the clock was moved.
func TestOnlyAHoldThatWasSeenCounts(t *testing.T) {
	r := newRig(t, 14, t0)
	r.b[0].SoC = 1
	r.run(HoldTime + time.Minute)
	full := r.k.records["a"].LastFullMs
	r.b[0].SoC = 0.5
	r.run(9 * day)
	r.b[0].SoC = 0.95
	r.restart(time.Minute)
	r.run(HoldTime + time.Hour)
	if got := r.k.records["a"].LastFullMs; got != full {
		t.Fatalf("a restart at 95 %% counted as a full charge %s later", time.Duration(got-full)*time.Millisecond)
	}

	last := t0.Add(-20 * day)
	for name, gap := range map[string]func(*rig){
		"FTW off": func(r *rig) { r.restart(2 * time.Hour) },
		"driver gone": func(r *rig) {
			r.b[0].Ready = false
			r.run(2 * time.Hour)
			r.b[0].Ready = true
		},
		"clock set forward": func(r *rig) { r.now = r.now.Add(2 * time.Hour) },
		"clock set back":    func(r *rig) { r.now = r.now.Add(-2 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 14, last)
			r.run(5 * time.Hour)
			r.b[0].SoC = 1
			r.run(10 * time.Minute)
			gap(r)
			r.b[0].SoC = 0.99
			r.run(HoldTime - 5*time.Minute)
			if got := r.k.records["a"].LastFullMs; got != last.UnixMilli() {
				t.Fatal("counted time nobody saw")
			}
			r.run(10 * time.Minute)
			if got := r.k.records["a"].LastFullMs; got == last.UnixMilli() {
				t.Fatal("two hours seen at the top did not count")
			}
		})
	}
}

func TestAWindowThatEndedWhileFTWWasOffIsNotAFailure(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.run(time.Hour)
	r.restart(12 * time.Hour)
	r.step()
	if rec := r.k.records["a"]; rec.Failed != 0 || rec.RetryMs != 0 {
		t.Fatalf("record %+v, want no failure for hours FTW was off", rec)
	}
	r.step()
	r.wantState(StatePlanned)
}

func TestEveryBatteryWithTheSettingTakesPart(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.b = append(r.b, Battery{Driver: "b", Days: 30, Ready: true, SoC: 0.5, Full: 1},
		Battery{Driver: "c", Ready: true, SoC: 0.5, Full: 1})
	r.k.Seed("b", t0.Add(-5*day))
	r.step()
	if got := r.asked[0].Drivers; len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("drivers %v, want a and b", got)
	}
	r.run(4 * time.Hour)
	r.b[0].SoC = 1
	r.run(HoldTime + 5*time.Minute)
	holds := r.k.Holds(r.now)
	if _, ok := holds["a"]; ok || !holds["b"] {
		t.Fatalf("holds %v, want a released and b still held", holds)
	}
	if got := r.k.Window().Drivers; len(got) != 1 || got[0] != "b" {
		t.Fatalf("the planner still holds %v, want only b", got)
	}
}

func TestABatteryTurnedOffLeavesASharedWindow(t *testing.T) {
	r := newRig(t, 14, t0.Add(-20*day))
	r.b = append(r.b, Battery{Driver: "b", Days: 30, Ready: true, SoC: 0.5, Full: 1})
	r.k.Seed("b", t0.Add(-5*day))
	r.step()
	r.b[0].Days = 0
	out := r.step()
	if got := r.k.Window().Drivers; !out.WindowChanged || !out.Save || len(got) != 1 || got[0] != "b" {
		t.Fatalf("window %v, output %+v: want a out of it, a new plan and a save", got, out)
	}
	if out := r.step(); out.WindowChanged || out.Save {
		t.Fatalf("asked again: %+v", out)
	}
	// One that does not answer for a while stays.
	r.b[1].Ready = false
	if out := r.step(); out.WindowChanged || r.k.Window() == nil {
		t.Fatal("dropped a battery that did not answer")
	}
}

// The record is the hardware's, not the name's.
func TestTheRecordFollowsTheHardware(t *testing.T) {
	last := t0.Add(-5 * day)
	ran := func(device string) *rig {
		r := newRig(t, 14, last)
		r.b[0].Device = device
		r.step()
		return r
	}
	lastFull := func(r *rig) int64 {
		if s := r.status(); s.LastFullMs != nil {
			return *s.LastFullMs
		}
		return 0
	}
	t.Run("a restart before the serial number is read", func(t *testing.T) {
		r := ran("pylon:123")
		for _, id := range []string{"", "ep:modbus://10.0.0.2", "mac:aabb", "pylon:123"} {
			r.b[0].Device = id
			if out := r.step(); out.Save || lastFull(r) != last.UnixMilli() || r.k.records["a"].Device != "pylon:123" {
				t.Fatalf("%q: output %+v record %+v", id, out, r.k.records["a"])
			}
		}
	})
	t.Run("a serial number after the network card", func(t *testing.T) {
		r := ran("mac:aabb")
		r.b[0].Device = "pylon:123"
		if out := r.step(); !out.Save || lastFull(r) != last.UnixMilli() || r.k.records["a"].Device != "pylon:123" {
			t.Fatalf("output %+v record %+v", out, r.k.records["a"])
		}
	})
	t.Run("replaced", func(t *testing.T) {
		r := ran("pylon:123")
		r.b[0].Device = "pylon:456"
		r.step()
		if lastFull(r) != 0 || len(r.asked) != 1 {
			t.Fatalf("the new battery has the old one's record: %+v, %d searches", r.k.records["a"], len(r.asked))
		}
	})
	t.Run("renamed", func(t *testing.T) {
		r := ran("pylon:123")
		r.b[0].Driver, r.b[0].Device = "new name", ""
		if out := r.step(); len(out.Unknown) != 1 {
			t.Fatalf("output %+v, want a look in history", out)
		}
		r.k.Seed("new name", time.Time{}) // nothing stored by that name
		r.b[0].Device = "pylon:123"
		r.step()
		if lastFull(r) != last.UnixMilli() || len(r.k.records) != 1 {
			t.Fatalf("records %+v, want the old one under the new name", r.k.records)
		}
	})
	t.Run("two batteries that report one identity", func(t *testing.T) {
		r := newRig(t, 14, last)
		r.b = append(r.b, r.b[0])
		r.b[1].Driver = "b"
		r.k.Seed("b", t0.Add(-2*day))
		r.b[0].Device, r.b[1].Device = "pylon:123", "pylon:123"
		r.step()
		if len(r.k.records) != 2 || r.k.records["a"].LastFullMs != last.UnixMilli() {
			t.Fatalf("records %+v, want each its own", r.k.records)
		}
	})
}

func TestABatteryFullForDaysIsSavedSparingly(t *testing.T) {
	r := newRig(t, 14, t0)
	r.b[0].SoC = 1
	r.run(10 * day)
	if r.saves < 5 || r.saves > 11 {
		t.Fatalf("%d saves in ten days at the top, want about one a day", r.saves)
	}
}

func TestLastFullInHistory(t *testing.T) {
	at := func(h int, level float64) state.SeriesPoint {
		return state.SeriesPoint{TsMs: t0.Add(time.Duration(h) * time.Hour).UnixMilli(), V: level, Min: level, Max: level}
	}
	for name, tc := range map[string]struct {
		points []state.SeriesPoint
		want   int // hours, -1 for never
	}{
		"nothing stored": {nil, -1},
		"never full":     {[]state.SeriesPoint{at(0, .9), at(1, .95), at(2, .95)}, -1},
		"one hour":       {[]state.SeriesPoint{at(0, .9), at(1, 1), at(2, .9)}, -1},
		"two hours":      {[]state.SeriesPoint{at(0, .9), at(1, 1), at(2, .99), at(3, .7)}, 2},
		"the latest":     {[]state.SeriesPoint{at(0, 1), at(1, 1), at(5, .5), at(8, 1), at(9, 1), at(10, .4)}, 9},
		"a hole between": {[]state.SeriesPoint{at(0, 1), at(9, 1)}, -1},
		"in percent":     {[]state.SeriesPoint{at(0, 100), at(1, 99)}, 1},
	} {
		got := lastFullIn(tc.points)
		if tc.want < 0 && !got.IsZero() || tc.want >= 0 && !got.Equal(t0.Add(time.Duration(tc.want)*time.Hour)) {
			t.Errorf("%s: %v, want hour %d", name, got, tc.want)
		}
	}
}
