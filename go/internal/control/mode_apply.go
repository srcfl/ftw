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
// A mode change is two things: the mode itself, and dropping any active manual
// hold so the new mode takes effect on the next dispatch tick. Every door into
// a mode change goes through here so no future one can arrive with one of the
// two. The reactive loop keeps no memory of an earlier mode's error; when it
// did, a live evening switch discharged the fleet to 7 % overnight. Callers
// hold the outer ctrlMu.
func (s *State) ApplyMode(m Mode) error {
	if !IsValidMode(m) {
		return UnknownModeError(m)
	}

	s.Mode = m
	s.ClearBatteryManualHold()
	return nil
}
