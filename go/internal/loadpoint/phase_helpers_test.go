package loadpoint

import "testing"

// PhaseFor is the exported reference implementation of the phase decision. The Easee Lua driver implements the
// same rule locally — these tests pin the contract so any future
// Go-side driver (or refactor) stays consistent with what the Lua
// driver does.

func TestPhaseForLockedModes(t *testing.T) {
	if got := PhaseFor("1p", 5000, 3680); got != 1 {
		t.Errorf("PhaseFor(\"1p\", high) = %d, want 1 (locked)", got)
	}
	if got := PhaseFor("3p", 100, 3680); got != 3 {
		t.Errorf("PhaseFor(\"3p\", low) = %d, want 3 (locked)", got)
	}
}

func TestPhaseForEmptyDefaultsToThree(t *testing.T) {
	// Backward compat: pre-switching configs leave phase_mode unset.
	// The whole fleet has been on 3Φ, so empty must NOT silently
	// flip them to 1Φ on a low wantW.
	if got := PhaseFor("", 1000, 3680); got != 3 {
		t.Errorf("PhaseFor(\"\", 1000) = %d, want 3", got)
	}
}

func TestPhaseForAutoBelowSplit(t *testing.T) {
	if got := PhaseFor("auto", 2000, 3680); got != 1 {
		t.Errorf("PhaseFor auto, 2000 < 3680 = %d, want 1", got)
	}
}

func TestPhaseForAutoAtOrAboveSplit(t *testing.T) {
	if got := PhaseFor("auto", 3680, 3680); got != 3 {
		t.Errorf("PhaseFor auto, 3680 == split = %d, want 3", got)
	}
	if got := PhaseFor("auto", 6000, 3680); got != 3 {
		t.Errorf("PhaseFor auto, 6000 > 3680 = %d, want 3", got)
	}
}

func TestPhaseForAutoNonStandardVoltage(t *testing.T) {
	// 240 V × 16 A = 3840 split; wantW=3700 below that → 1Φ.
	if got := PhaseFor("auto", 3700, 3840); got != 1 {
		t.Errorf("PhaseFor auto at 240V split, 3700 = %d, want 1", got)
	}
	if got := PhaseFor("auto", 3900, 3840); got != 3 {
		t.Errorf("PhaseFor auto at 240V split, 3900 = %d, want 3", got)
	}
}
