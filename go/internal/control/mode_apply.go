package control

import "fmt"

// removedModes are the planner modes FTW no longer has, each with the mode
// to use instead. A door refuses the old name and gives the new one, rather
// than run the new one unasked: planner_self never charged the battery from
// the grid, and passive arbitrage may.
var removedModes = map[Mode]Mode{
	"planner_self":  ModePlannerPassiveArbitrage,
	"planner_cheap": ModePlannerPassiveArbitrage,
}

// ModeInstead is the mode to use instead of m, if FTW has removed m.
func ModeInstead(m Mode) (Mode, bool) {
	use, ok := removedModes[m]
	return use, ok
}

// UnknownModeError refuses a mode FTW does not have. For a removed one it
// names the mode to use instead.
func UnknownModeError(m Mode) error {
	if use, ok := ModeInstead(m); ok {
		return fmt.Errorf("unknown mode: %s is removed, use %s (passive arbitrage); it may charge the battery from the grid", m, use)
	}
	return fmt.Errorf("unknown mode: %s", m)
}

// ApplyMode is where a site mode change happens.
//
// A mode change is three things, not one, and getting two of them without the
// third has already cost a night's battery: the mode itself, dropping any
// active manual hold so the new mode takes effect on the next dispatch tick,
// and resetting the PI integrator. The integral accumulated under the previous
// mode's error signal means nothing to the new one — leaving it in place
// pinned the output in the wrong direction across a live evening switch and
// discharged the fleet to 7 % overnight.
//
// Every door into a mode change goes through here so no future one can arrive
// with two of the three. Callers hold the outer ctrlMu.
func (s *State) ApplyMode(m Mode) error {
	if !IsValidMode(m) {
		return UnknownModeError(m)
	}

	s.Mode = m
	s.ClearBatteryManualHold()
	if s.PI != nil {
		s.PI.Reset()
	}
	return nil
}
