package control

import (
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// batteryPhaseSite is a 16 A house with one battery on phase `on`, or evenly on all
// three when on is 0. The battery reaches each order two seconds later, and
// it and the meter are read every two seconds.
type batteryPhaseSite struct {
	t        *testing.T
	st       *State
	now      time.Time
	house    [3]float64 // A
	on       int
	batteryW float64
}

func newBatteryPhaseSite(t *testing.T, on int, houseA float64) *batteryPhaseSite {
	s := &batteryPhaseSite{t: t, st: riseState(0), on: on, house: [3]float64{houseA, houseA, houseA}}
	s.now = s.st.now()
	s.st.clock = func() time.Time { return s.now }
	s.st.batteryPhase = nil
	return s
}

func (s *batteryPhaseSite) amps() [3]float64 {
	a := s.house
	for i := range a {
		switch s.on {
		case 0:
			a[i] += s.batteryW / 690
		case i + 1:
			a[i] += s.batteryW / 230
		}
	}
	return a
}

// charge asks for askW for that long and returns the most any phase carried.
func (s *batteryPhaseSite) charge(askW float64, long time.Duration) (mostA float64) {
	s.t.Helper()
	ask(s.st, askW)
	for end := s.now.Add(long); s.now.Before(end); s.now = s.now.Add(2 * time.Second) {
		store := riseStore(s.t, s.amps(), s.batteryW)
		store.Get("meter", telemetry.DerMeter).UpdatedAt = s.now
		store.Get("bat", telemetry.DerBattery).UpdatedAt = s.now
		s.batteryW = batteryOrder(s.t, store, s.st)
		for _, a := range s.amps() {
			mostA = math.Max(mostA, math.Abs(a))
		}
	}
	return mostA
}

func (s *batteryPhaseSite) learn() {
	s.t.Helper()
	for _, w := range []float64{500, 2000, 500} {
		s.charge(w, 40*time.Second)
	}
	if got := s.st.batteryPhase["bat"]; got != (seenPhase{phase: s.on, times: 2}) {
		s.t.Fatalf("battery on %d seen as %+v after two moves", s.on, got)
	}
}

func TestMeterShowsWhichPhaseTheBatteryIsOn(t *testing.T) {
	for on := range 4 {
		s := newBatteryPhaseSite(t, on, 5)
		s.learn()
		s.on = (on + 1) % 4 // rewired
		s.charge(500, 40*time.Second)
		s.charge(2000, 40*time.Second)
		if got := s.st.batteryPhase["bat"]; got != (seenPhase{phase: s.on, times: 1}) {
			t.Errorf("one move after it went from %d to %d the battery counts as %+v", on, s.on, got)
		}
	}
}

// Every phase carries 5 A of house. A battery on one phase fills its phase at
// 11 A × 230 V, one on all three at 11 A × 690 V. Core does not know which it
// has, and no phase may pass the fuse while it finds out.
func TestUnknownBatteryNeverChargesOverTheFuse(t *testing.T) {
	for on := range 4 {
		s := newBatteryPhaseSite(t, on, 5)
		if mostA := s.charge(5000, 5*time.Minute); mostA > 16.01 {
			t.Errorf("battery on %d: a phase carried %.1f A on a 16 A fuse", on, mostA)
		}
		want := 5000.0
		if on > 0 {
			want = 11 * 230
		}
		if math.Abs(s.batteryW-want) > 50 {
			t.Errorf("battery on %d charges %.0f W after five minutes, want %.0f W", on, s.batteryW, want)
		}
	}
}

// The house alone puts L2 over the line. A battery on L1 cannot help there and
// keeps charging; one on L2 gives way by what L2 is over, watt for watt.
func TestReliefKnowsTheBatterysPhase(t *testing.T) {
	for _, c := range []struct {
		on    int
		wantW float64
	}{{1, 1500}, {2, 1500 - 2*230}} {
		s := newBatteryPhaseSite(t, c.on, 5)
		s.learn()
		s.charge(1500, 40*time.Second)
		s.house[1] = 18
		if c.on == 2 {
			s.house[1] = 18 - 1500.0/230
		}
		s.charge(1500, 2*time.Second)
		if math.Abs(s.batteryW-c.wantW) > 1 {
			t.Errorf("battery on L%d with L2 at 18 A of 16: order %.0f W, want %.0f W", c.on, s.batteryW, c.wantW)
		}
	}
}

// The relief is one total that Core splits between the batteries by their room,
// so it follows a phase only when all of them sit on it.
func TestReliefFollowsAPhaseOnlyWhenEveryBatteryIsOnIt(t *testing.T) {
	st := NewState(0, 50, "meter")
	st.batteryPhase = map[string]seenPhase{"a": {1, 2}, "b": {1, 2}, "c": {2, 2}, "even": {0, 2}, "once": {1, 1}}
	for _, c := range []struct {
		drivers []string
		want    int
	}{{[]string{"a"}, 1}, {[]string{"a", "b"}, 1}, {[]string{"c"}, 2}, {[]string{"a", "c"}, 0}, {[]string{"a", "even"}, 0}, {[]string{"even", "a"}, 0}, {[]string{"a", "once"}, 0}, {[]string{"a", "new"}, 0}, {nil, 0}} {
		var targets []DispatchTarget
		for _, d := range c.drivers {
			targets = append(targets, DispatchTarget{Driver: d})
		}
		if got := st.allOnPhase(targets); got != c.want {
			t.Errorf("batteries %v: relief follows phase %d, want %d", c.drivers, got, c.want)
		}
	}
}

// A battery read every 30 s went from 0 to 1200 W and back between two
// readings of 0 W, as Core ordered. The meter reading in between shows the
// oven it answered, and must not be taken for the battery's phase.
func TestBatteryThatMovedUnseenTeachesNothing(t *testing.T) {
	s := newBatteryPhaseSite(t, 0, 5)
	s.st.SiteMeterDriver = "meter"
	targets := []DispatchTarget{{Driver: "bat"}}
	read := func(amps [3]float64, meterAt time.Duration, batteryW float64, batteryAt time.Duration) {
		start := s.now
		defer func() { s.now = start }()
		s.now = start.Add(max(meterAt, batteryAt))
		store := riseStore(t, amps, batteryW)
		store.Get("meter", telemetry.DerMeter).UpdatedAt = start.Add(meterAt)
		store.Get("bat", telemetry.DerBattery).UpdatedAt = start.Add(batteryAt)
		s.st.watchBatteryPhases(targets, store)
	}
	at := func(sec int) time.Duration { return time.Duration(sec) * time.Second }
	order := func(sec int, w float64) {
		s.st.batteryCommands["bat"] = s.st.batteryCommands["bat"].add(s.now.Add(at(sec)), w)
	}
	order(-60, 0)
	order(20, 1200)
	order(40, 0)
	order(60, 1200)
	for round := range 4 {
		// The battery reads 0 W, then 1200 W, by turns; L1 moves by as much.
		w, sec := float64(round%2)*1200, 60*round
		a := [3]float64{5 + w/230, 5, 5}
		order(sec-25, w)
		order(sec-10, 1200-w)
		order(sec+10, w)
		read(a, at(sec-8), w, at(sec-9))
		read(a, at(sec+6), w, at(sec-9))
		read(a, at(sec+20), w, at(sec+21))
	}
	if got := s.st.batteryPhase["bat"]; got.times > 0 {
		t.Fatalf("learned %+v from readings 30 s apart with other orders in between", got)
	}
}
