package cars

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/protocol"
)

// threeChargers is a box with three CTEK chargers on Modbus, with no tags and
// no OCPP, and two cars the owner added: X and Y. Neither car has a usual
// charger, so only a charger's setting, a tag, the car or a tap names one.
func threeChargers(t *testing.T) (*harness, protocol.Car, protocol.Car) {
	t.Helper()
	h := newHarness(t, []loadpoint.Config{
		{ID: "c1", DriverName: "ctek1"}, {ID: "c2", DriverName: "ctek2"}, {ID: "c3", DriverName: "ctek3"},
	}, nil, nil)
	h.start()
	for _, c := range h.rt.Cars() {
		if err := h.rt.Remove(c.ID); err != nil {
			t.Fatal(err)
		}
	}
	x := h.add(protocol.Car{Name: "X", CapacityWh: 60000})
	y := h.add(protocol.Car{Name: "Y", CapacityWh: 40000})
	return h, x, y
}

// setCars sets each charger's car, as a saved config reaches the loadpoints.
// A charger left out is for any car.
func (h *harness) setCars(cars map[string]string) {
	cfgs := h.mgr.Configs()
	for i := range cfgs {
		cfgs[i].Car = cars[cfgs[i].ID]
	}
	h.mgr.Load(cfgs)
}

// plugIn and unplugFrom drive one CTEK charger of several.
func (h *harness) plugIn(lp, session string) {
	h.mgr.ObserveSession(lp, true, 0, 0, true, lp+":1", session)
	h.rt.Tick()
}

func (h *harness) unplugFrom(lp string) {
	h.mgr.ObserveSession(lp, false, 0, 0, false, lp+":1", "")
	h.rt.Tick()
	h.now = h.now.Add(UnplugGrace)
	h.mgr.ObserveSession(lp, false, 0, 0, false, lp+":1", "")
	h.rt.Tick()
}

func (h *harness) wantCar(lp, car, by string) {
	h.t.Helper()
	if st := h.state(lp); st.CarID != car || st.CarIdentifiedBy != by {
		h.t.Fatalf("%s: car %q by %q, want %q by %q", lp, st.CarID, st.CarIdentifiedBy, car, by)
	}
}

// The owner's case: charger 1 is X's, charger 2 is Y's and charger 3 is for
// visitors. With X at charger 1 and Y away, today's rules name Y at charger 3,
// the only car left. With the setting a plug-in there is a visitor's and the
// box asks nothing; Y at charger 2 is Y.
func TestAChargerSetToACarOrToVisitors(t *testing.T) {
	t.Run("without the setting a visitor is named Y", func(t *testing.T) {
		h, x, y := threeChargers(t)
		h.plugIn("c1", "s1")
		if _, err := h.tap("c1", x.ID); err != nil {
			t.Fatal(err)
		}
		h.plugIn("c3", "s3")
		h.wantCar("c3", y.ID, protocol.CarIdentifiedByOnly)
	})
	t.Run("with it", func(t *testing.T) {
		h, x, y := threeChargers(t)
		h.setCars(map[string]string{"c1": x.ID, "c2": y.ID, "c3": loadpoint.CarVisitors})
		h.plugIn("c1", "s1")
		h.wantCar("c1", x.ID, protocol.CarIdentifiedByOnly)
		h.plugIn("c3", "s3")
		h.wantCar("c3", "", protocol.CarIdentifiedByNone)
		h.tick(90 * time.Second)
		h.wantCar("c3", "", protocol.CarIdentifiedByNone)
		if len(h.asked) != 0 {
			t.Fatalf("the box asked at a charger for visitors: %+v", h.asked)
		}
		if st := h.state("c3"); !st.SoCUnknown {
			t.Fatalf("a visitor got a level: %+v", st)
		}
		h.plugIn("c2", "s2")
		h.wantCar("c2", y.ID, protocol.CarIdentifiedByOnly)
		h.tick(90 * time.Second)
		if len(h.asked) != 0 {
			t.Fatalf("the box asked: %+v", h.asked)
		}
	})
	t.Run("a tap at the charger for visitors still names a car", func(t *testing.T) {
		h, x, _ := threeChargers(t)
		h.setCars(map[string]string{"c3": loadpoint.CarVisitors})
		h.plugIn("c3", "s3")
		if _, err := h.tap("c3", x.ID); err != nil {
			t.Fatal(err)
		}
		h.tick(90 * time.Second)
		h.wantCar("c3", x.ID, protocol.CarIdentifiedByTap)
	})
}

// A charger's car that is on another charger is not named, and no other
// car is either, even the only one left: the box asks after the minute.
func TestAChargersCarOnAnotherChargerIsNotNamed(t *testing.T) {
	h, x, y := threeChargers(t)
	h.setCars(map[string]string{"c1": x.ID})
	h.plugIn("c2", "s2")
	if _, err := h.tap("c2", x.ID); err != nil {
		t.Fatal(err)
	}
	h.plugIn("c1", "s1")
	h.wantCar("c1", "", protocol.CarIdentifiedByNone)
	h.tick(61 * time.Second)
	h.wantCar("c1", "", protocol.CarIdentifiedByAsking)
	if len(h.asked) != 1 || h.asked[0].LoadpointID != "c1" {
		t.Fatalf("car.which %+v, want one for c1", h.asked)
	}
	// X leaving charger 2 later does not make the car at charger 1 X.
	h.unplugFrom("c2")
	h.tick(time.Second)
	h.wantCar("c1", "", protocol.CarIdentifiedByAsking)
	if _, err := h.tap("c1", y.ID); err != nil {
		t.Fatal(err)
	}
	h.wantCar("c1", y.ID, protocol.CarIdentifiedByTap)
}

// A charger's car that its own source rules out is not named. When the box
// had named it at the plug-in, it lets go of it and asks; a later reading
// from outside the minute does not bring it back.
func TestAChargersCarRuledOutByItsSource(t *testing.T) {
	setup := func(t *testing.T) (*harness, protocol.Car) {
		h, x, _ := threeChargers(t)
		if _, err := h.rt.UpdateCar(x.ID, Update{Sources: &[]string{"x-cloud"}}); err != nil {
			t.Fatal(err)
		}
		h.setCars(map[string]string{"c1": x.ID})
		return h, x
	}
	t.Run("after the box named it", func(t *testing.T) {
		h, x := setup(t)
		h.plugIn("c1", "s1")
		h.wantCar("c1", x.ID, protocol.CarIdentifiedByOnly)
		h.tick(10 * time.Second)
		h.says("x-cloud", false, time.Time{}, boolp(false))
		h.tick(time.Second)
		h.wantCar("c1", "", protocol.CarIdentifiedByNone)
		if st := h.state("c1"); !st.CarCorrected || st.CarCorrectedFrom != x.ID {
			t.Fatalf("the box let go of X without saying so: %+v", st)
		}
		h.tick(time.Minute)
		h.wantCar("c1", "", protocol.CarIdentifiedByAsking)
		if len(h.asked) != 1 {
			t.Fatalf("asked %d times, want once", len(h.asked))
		}
		h.says("x-cloud", false, time.Time{}, nil)
		h.tick(30 * time.Second)
		h.wantCar("c1", "", protocol.CarIdentifiedByAsking)
	})
	t.Run("at the plug-in", func(t *testing.T) {
		h, _ := setup(t)
		h.says("x-cloud", false, time.Time{}, boolp(false))
		h.plugIn("c1", "s1")
		h.wantCar("c1", "", protocol.CarIdentifiedByNone)
		h.tick(61 * time.Second)
		h.wantCar("c1", "", protocol.CarIdentifiedByAsking)
		h.says("x-cloud", false, time.Time{}, nil)
		h.tick(30 * time.Second)
		h.wantCar("c1", "", protocol.CarIdentifiedByAsking)
	})
	t.Run("on a box with one car, which never asks", func(t *testing.T) {
		h, x := setup(t)
		for _, c := range h.rt.Cars() {
			if c.ID != x.ID {
				if err := h.rt.Remove(c.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		h.says("x-cloud", false, time.Time{}, boolp(false))
		h.plugIn("c1", "s1")
		h.wantCar("c1", "", protocol.CarIdentifiedByNone)
		// Read again minutes later, still away: the reading no longer
		// counts as this plug-in's, and the setting no longer names X.
		h.tick(2 * time.Minute)
		h.says("x-cloud", false, time.Time{}, boolp(false))
		h.tick(time.Second)
		h.wantCar("c1", "", protocol.CarIdentifiedByNone)
	})
}

// Real evidence beats the setting: a charger's tag naming another car, and
// another car's own word that its cable went in at the plug-in, both at a
// charger set to X and at one for visitors.
func TestEvidenceBeatsTheChargersSetting(t *testing.T) {
	t.Run("a tag", func(t *testing.T) {
		h, x, y := threeChargers(t)
		if _, err := h.rt.UpdateCar(y.ID, Update{Identifiers: &[]string{"rfid-y"}}); err != nil {
			t.Fatal(err)
		}
		h.setCars(map[string]string{"c1": x.ID, "c3": loadpoint.CarVisitors})
		h.plugIn("c1", "s1")
		h.wantCar("c1", x.ID, protocol.CarIdentifiedByOnly)
		h.rt.ChargerIdentified("c1", "rfid-y")
		h.tick(time.Second)
		h.wantCar("c1", y.ID, protocol.CarIdentifiedByCharger)
		h.unplugFrom("c1")
		h.rt.ChargerIdentified("c3", "rfid-y")
		h.plugIn("c3", "s3")
		h.wantCar("c3", y.ID, protocol.CarIdentifiedByCharger)
		h.tick(90 * time.Second)
		h.wantCar("c3", y.ID, protocol.CarIdentifiedByCharger)
	})
	for _, lp := range []string{"c1", "c3"} {
		t.Run("the car at "+lp, func(t *testing.T) {
			h, x, y := threeChargers(t)
			if _, err := h.rt.UpdateCar(y.ID, Update{Sources: &[]string{"y-cloud"}}); err != nil {
				t.Fatal(err)
			}
			h.setCars(map[string]string{"c1": x.ID, "c3": loadpoint.CarVisitors})
			h.plugIn(lp, "s1")
			plugAt := h.now
			h.says("y-cloud", true, plugAt.Add(5*time.Second), boolp(true))
			h.tick(time.Second)
			h.wantCar(lp, y.ID, protocol.CarIdentifiedByCar)
			h.tick(90 * time.Second)
			h.wantCar(lp, y.ID, protocol.CarIdentifiedByCar)
		})
	}
}

// A charger set to a car the box does not have, as one the owner removed,
// follows today's rules.
func TestAnUnknownChargerCarIsNoSetting(t *testing.T) {
	t.Run("an id no car has", func(t *testing.T) {
		h, x, y := threeChargers(t)
		h.setCars(map[string]string{"c1": newID()})
		h.plugIn("c2", "s2")
		if _, err := h.tap("c2", x.ID); err != nil {
			t.Fatal(err)
		}
		h.plugIn("c1", "s1")
		h.wantCar("c1", y.ID, protocol.CarIdentifiedByOnly)
	})
	t.Run("a removed car", func(t *testing.T) {
		h, x, y := threeChargers(t)
		h.setCars(map[string]string{"c1": x.ID, "c2": loadpoint.CarVisitors})
		if err := h.rt.Remove(x.ID); err != nil {
			t.Fatal(err)
		}
		h.plugIn("c1", "s1")
		h.wantCar("c1", y.ID, protocol.CarIdentifiedByOnly)
	})
	t.Run("a car id is never the visitors word", func(t *testing.T) {
		if validID(loadpoint.CarVisitors) {
			t.Fatal("the box would take visitors as a car id")
		}
	})
}

// A session keeps the setting its charger had at the plug-in until unplug,
// through a restart too: a change reaches the next plug-in only.
func TestASessionKeepsItsChargersSetting(t *testing.T) {
	t.Run("X to visitors 10 s after the plug-in keeps X", func(t *testing.T) {
		h, x, y := threeChargers(t)
		h.setCars(map[string]string{"c1": x.ID, "c2": y.ID})
		h.plugIn("c1", "s1")
		h.wantCar("c1", x.ID, protocol.CarIdentifiedByOnly)
		h.tick(10 * time.Second)
		h.setCars(map[string]string{"c1": loadpoint.CarVisitors, "c2": y.ID})
		h.tick(time.Second)
		h.wantCar("c1", x.ID, protocol.CarIdentifiedByOnly)
		h.tick(90 * time.Second)
		h.wantCar("c1", x.ID, protocol.CarIdentifiedByOnly)
		h.unplugFrom("c1")
		h.plugIn("c1", "s1b")
		h.wantCar("c1", "", protocol.CarIdentifiedByNone)
	})
	t.Run("visitors to any car after 90 s names no car", func(t *testing.T) {
		h, x, _ := threeChargers(t)
		h.setCars(map[string]string{"c1": x.ID, "c3": loadpoint.CarVisitors})
		h.plugIn("c1", "s1")
		h.plugIn("c3", "s3")
		h.tick(90 * time.Second)
		h.setCars(map[string]string{"c1": x.ID})
		h.tick(time.Second)
		h.wantCar("c3", "", protocol.CarIdentifiedByNone)
		h.tick(90 * time.Second)
		h.wantCar("c3", "", protocol.CarIdentifiedByNone)
		if len(h.asked) != 0 {
			t.Fatalf("the box asked for the visitor: %+v", h.asked)
		}
	})
	t.Run("a session opened with no setting keeps today's rules", func(t *testing.T) {
		h, x, y := threeChargers(t)
		h.plugIn("c1", "s1")
		if _, err := h.tap("c1", x.ID); err != nil {
			t.Fatal(err)
		}
		h.plugIn("c3", "s3")
		h.wantCar("c3", y.ID, protocol.CarIdentifiedByOnly)
		h.tick(5 * time.Second)
		h.setCars(map[string]string{"c3": loadpoint.CarVisitors})
		h.tick(time.Second)
		h.wantCar("c3", y.ID, protocol.CarIdentifiedByOnly)
	})
	t.Run("through a restart", func(t *testing.T) {
		h, x, _ := threeChargers(t)
		h.setCars(map[string]string{"c1": x.ID, "c3": loadpoint.CarVisitors})
		h.plugIn("c1", "s1")
		h.plugIn("c3", "s3")
		h.tick(90 * time.Second)
		h.wantCar("c3", "", protocol.CarIdentifiedByNone)

		// The box comes back with charger 3 set to any car. Its session
		// is still the visitor's, not Y's as today's rules would say.
		cfgs := h.mgr.Configs()
		for i := range cfgs {
			if cfgs[i].ID == "c3" {
				cfgs[i].Car = ""
			}
		}
		again := newHarness(t, cfgs, nil, h.kv)
		again.now = h.now.Add(time.Minute)
		again.start()
		again.plugIn("c1", "s1")
		again.plugIn("c3", "s3")
		again.tick(90 * time.Second)
		again.wantCar("c1", x.ID, protocol.CarIdentifiedByOnly)
		again.wantCar("c3", "", protocol.CarIdentifiedByNone)
		if len(again.asked) != 0 {
			t.Fatalf("asked after the restart: %+v", again.asked)
		}
	})
}
