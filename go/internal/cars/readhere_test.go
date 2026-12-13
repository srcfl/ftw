package cars

import (
	"slices"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/protocol"
)

// read is a source's reading made at at: the cable, the place, and no time
// for the cable, as a source that reads a minute or more apart gives it.
func (h *harness) read(driver string, at time.Time, plugged bool, atSite *bool) {
	h.obs[driver] = telemetry.VehicleObservation{Driver: driver, SoC: .4, At: at, ChargingState: "Stopped",
		Plugged: boolp(plugged), AtSite: atSite, ReportedAt: h.now}
}

// One Easee and two cars read over Bluetooth, 13 December 2026: the car that
// was plugged in is read 20 s later, held at 0 A, with its cable in. The
// other is asleep with a reading from ten hours before. No source dates the
// cable, so the box asked; the reading made after the plug-in names the car.
func TestACarReadHereWithItsCableInAfterThePlugInIsNamed(t *testing.T) {
	h, elly, _ := twoCars(t)
	h.read("volvo-cloud", h.now.Add(-10*time.Hour), false, boolp(true))
	h.tick(time.Second)
	h.plug("easee", "s1")
	h.tick(20 * time.Second)
	h.read("tesla-ha", h.now, true, boolp(true))
	h.tick(5 * time.Second)
	if st := h.state("easee"); st.CarID != elly.ID || st.CarIdentifiedBy != protocol.CarIdentifiedByCar {
		t.Fatalf("the car read here with its cable in: %+v", st)
	}
	h.tick(2 * time.Minute)
	if len(h.asked) != 0 {
		t.Fatalf("the box asked after it had named the car: %d", len(h.asked))
	}
}

// A reading that comes after the box has asked still names the car.
func TestAReadingAfterTheBoxAskedNamesTheCar(t *testing.T) {
	h, elly, _ := twoCars(t)
	h.plug("easee", "s1")
	h.tick(90 * time.Second)
	if st := h.state("easee"); st.CarIdentifiedBy != protocol.CarIdentifiedByAsking {
		t.Fatalf("the box should ask: %+v", st)
	}
	h.read("tesla-ha", h.now, true, boolp(true))
	h.tick(5 * time.Second)
	if st := h.state("easee"); st.CarID != elly.ID || st.CarIdentifiedBy != protocol.CarIdentifiedByCar {
		t.Fatalf("a late reading: %+v", st)
	}
}

// What a "cable in" must come with. A reading from before the plug-in is
// the car that drove off yesterday, however late it arrives. A car that does
// not say it is here may be plugged in at work. Another charger with a cable
// in, or one that has not reported, could hold the car.
func TestACableInThatSaysNothingAboutThisPlugIn(t *testing.T) {
	two := []loadpoint.Config{{ID: "easee", DriverName: "easee", VehicleCapacityWh: 76000},
		{ID: "garage", DriverName: "garage", VehicleCapacityWh: 40000}}
	cases := []struct {
		name   string
		cfg    []loadpoint.Config
		readAt time.Duration // after the plug-in
		atSite *bool
		garage func(h *harness)
	}{
		{"read before the plug-in", homeConfig(), -time.Second, boolp(true), nil},
		{"no word on where the car is", homeConfig(), 20 * time.Second, nil, nil},
		{"another charger has a cable in", two, 20 * time.Second, boolp(true), func(h *harness) {
			h.mgr.ObserveSession("garage", true, 0, 0, true, "garage:G1", "g1")
			// Past the minute in which two plug-ins are no cable answer.
			h.tick(5 * time.Minute)
		}},
		{"another charger has not reported", two, 20 * time.Second, boolp(true), nil},
	}
	for _, tc := range cases {
		h := newHarness(t, tc.cfg, nil, nil)
		h.start()
		for _, c := range h.rt.Cars()[1:] {
			if err := h.rt.Remove(c.ID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.rt.UpdateCar(h.only().ID, Update{Sources: &[]string{"tesla-ha"}}); err != nil {
			t.Fatal(err)
		}
		h.add(protocol.Car{Name: "Volvo", CapacityWh: 40000, Sources: []string{"volvo-cloud"}})
		if tc.garage != nil {
			tc.garage(h)
		}
		plugAt := h.now
		h.plug("easee", "s1")
		h.tick(20 * time.Second)
		h.read("tesla-ha", plugAt.Add(tc.readAt), true, tc.atSite)
		h.tick(70 * time.Second)
		if st := h.state("easee"); st.CarID != "" || st.CarIdentifiedBy != protocol.CarIdentifiedByAsking {
			t.Fatalf("%s: the car was named: %+v", tc.name, st)
		}
	}
}

// Two cars read here with a cable in are no answer, as two cars claiming
// the plug-in are none: one is on a wall socket, and the newer reading does
// not say which. The session keeps the car it had while each is read in
// turn, and energy never moves between them.
func TestTwoCarsReadHereTakeNoTurns(t *testing.T) {
	h, elly, _ := twoCars(t)
	h.plug("easee", "s1")
	h.tick(10 * time.Second)
	h.read("tesla-ha", h.now, true, boolp(true))
	h.tick(5 * time.Second)
	for i := 0; i < 6; i++ {
		driver := []string{"volvo-cloud", "tesla-ha"}[i%2]
		h.tick(30 * time.Second)
		h.read(driver, h.now, true, boolp(true))
		h.tick(time.Second)
		if st := h.state("easee"); st.CarID != elly.ID || st.CarCorrected {
			t.Fatalf("read %d from %s moved the session: %+v", i, driver, st)
		}
	}
	if len(h.asked) != 0 {
		t.Fatalf("asked %d times", len(h.asked))
	}

	// Both read before either is named: the box asks.
	h, _, _ = twoCars(t)
	h.plug("easee", "s1")
	h.tick(10 * time.Second)
	h.read("tesla-ha", h.now, true, boolp(true))
	h.read("volvo-cloud", h.now, true, boolp(true))
	h.tick(60 * time.Second)
	if st := h.state("easee"); st.CarID != "" || st.CarIdentifiedBy != protocol.CarIdentifiedByAsking {
		t.Fatalf("two cars read here named one: %+v", st)
	}
}

// The older rule still corrects the new one, once: a car that says it is
// charging at this site while this charger alone delivers is stronger than a
// cable with no time. Readings in turn after that move nothing.
func TestACarChargingHereCorrectsAReadingOnce(t *testing.T) {
	h, elly, nelly := twoCars(t)
	h.plug("easee", "s1")
	h.tick(10 * time.Second)
	h.read("tesla-ha", h.now, true, boolp(true))
	h.tick(5 * time.Second)
	if st := h.state("easee"); st.CarID != elly.ID {
		t.Fatalf("the car read here: %+v", st)
	}
	h.deliver("easee", "s1", 50)
	h.obs["volvo-cloud"] = telemetry.VehicleObservation{Driver: "volvo-cloud", SoC: .4, At: h.now,
		ChargingState: "Charging", Plugged: boolp(true), AtSite: boolp(true), ReportedAt: h.now}
	h.tick(time.Second)
	if st := h.state("easee"); st.CarID != nelly.ID || st.CarCorrectedFrom != elly.ID {
		t.Fatalf("the car charging here: %+v", st)
	}
	for i, state := range []string{"Stopped", "Charging", "Stopped"} {
		h.deliver("easee", "s1", 50)
		h.obs["tesla-ha"] = telemetry.VehicleObservation{Driver: "tesla-ha", SoC: .4, At: h.now,
			ChargingState: state, Plugged: boolp(true), AtSite: boolp(true), ReportedAt: h.now}
		h.tick(time.Second)
		if st := h.state("easee"); st.CarID != nelly.ID {
			t.Fatalf("read %d (%s) moved the session back: %+v", i, state, st)
		}
	}
}

// A person's tap, also one made while the box was asking, outlives a
// reading that has no time for the cable: the other car may be on a wall
// socket.
func TestAReadingHereDoesNotCorrectATap(t *testing.T) {
	h, _, volvo := twoCars(t)
	h.plug("easee", "s1")
	h.tick(90 * time.Second)
	if _, err := h.tap("easee", volvo.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		h.tick(30 * time.Second)
		h.read("tesla-ha", h.now, true, boolp(true))
		h.tick(time.Second)
		if st := h.state("easee"); st.CarID != volvo.ID || st.CarIdentifiedBy != protocol.CarIdentifiedByTap {
			t.Fatalf("the tap was undone: %+v", st)
		}
	}
}

// At a plug-in the box cannot name, it asks the sources of each car that
// could be on it to read now, once. A box that names the car at once asks
// nobody.
func TestAPlugInNobodyNamesAsksTheCarsToRead(t *testing.T) {
	h, _, _ := twoCars(t)
	var asked []string
	h.rt.SetPlugInRead(func(d string) { asked = append(asked, d) })
	h.plug("easee", "s1")
	h.tick(5 * time.Second)
	h.tick(2 * time.Minute)
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"tesla-ha", "volvo-cloud"}) {
		t.Fatalf("asked %v", asked)
	}

	one := newHarness(t, homeConfig(), nil, nil)
	one.start()
	if _, err := one.rt.UpdateCar(one.only().ID, Update{Sources: &[]string{"tesla-ha"}}); err != nil {
		t.Fatal(err)
	}
	asked = nil
	one.rt.SetPlugInRead(func(d string) { asked = append(asked, d) })
	one.plug("easee", "s1")
	one.tick(5 * time.Second)
	if len(asked) != 0 {
		t.Fatalf("the only car was asked to read: %v", asked)
	}
}
