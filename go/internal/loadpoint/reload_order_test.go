package loadpoint

import "testing"

// A settings save loads the chargers again while a car charges. An order on
// unknown phases counts as one on a single phase, so a three-phase charge
// looked like three times its current, and the fuse budget stopped the car
// for half a minute.
func TestLoadKeepsThePhasesOfTheLastOrder(t *testing.T) {
	cfg := []Config{{ID: "garage", DriverName: "charger", PhaseMode: "3p", MinChargeW: 11520, MaxChargeW: 11520}}
	m := NewManager()
	m.Load(cfg)
	m.SetCommanded("garage", 11520, "manual_hold")
	m.setCommandedPhases("garage", 3)
	m.Load(cfg)
	st, _ := m.State("garage")
	if !st.CommandedKnown || st.CommandedW != 11520 || st.CommandedPhases != 3 {
		t.Fatalf("order after a reload: known %t, %g W on %d phases", st.CommandedKnown, st.CommandedW, st.CommandedPhases)
	}
}
