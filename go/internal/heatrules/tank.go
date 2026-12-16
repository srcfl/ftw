package heatrules

import (
	"errors"
	"strconv"
	"time"
)

// Tank is how cold the hot water may get while FTW holds back its heat
// (docs/adr/0012, the hot-water floor). It is Core's own check, whatever the
// rules say: water that stays lukewarm is where Legionella grows. Nil is
// 50 °C, two hours under it and never under 45 °C.
type Tank struct {
	FloorC       float64 `yaml:"floor_c" json:"floor_c"`
	MaxUnderMins float64 `yaml:"max_under_minutes" json:"max_under_minutes"`
	MinC         float64 `yaml:"min_c" json:"min_c"`
}

// DefaultTank is the limits when the owner sets none.
var DefaultTank = Tank{FloorC: 50, MaxUnderMins: 120, MinC: 45}

func (t *Tank) validate() error {
	if t != nil && (t.FloorC <= 0 || t.MinC <= 0 || t.MinC > t.FloorC || t.FloorC > 80 || t.MaxUnderMins < 0) {
		return errors.New("tank: need 0 < min_c <= floor_c <= 80 and max_under_minutes of 0 or more")
	}
	return nil
}

// TankState must outlive a restart: one does not give the tank two new hours.
type TankState struct {
	UnderSince *time.Time `json:"under_since,omitempty"`
	// Reheat is that a limit was reached. It lasts until the tank is back at
	// its floor.
	Reheat bool `json:"reheat,omitempty"`
}

// Check follows the tank's top temperature, nil when there is no fresh one,
// and says why its heat may not be held back now; empty means it may.
func (t *Tank) Check(st *TankState, topC *float64, now time.Time) string {
	if t == nil {
		t = &DefaultTank
	}
	if topC == nil {
		// The timer runs on: an unread tank is not a warm one.
		return "the hot water has no fresh reading"
	}
	c := *topC
	if c >= t.FloorC {
		*st = TankState{}
		return ""
	}
	if st.UnderSince == nil || st.UnderSince.After(now) {
		st.UnderSince = &now
	}
	if c < t.MinC || now.Sub(*st.UnderSince) >= time.Duration(t.MaxUnderMins*float64(time.Minute)) {
		st.Reheat = true
	}
	if st.Reheat {
		return "the hot water is " + deg(c) + " and must reach " + strconv.FormatFloat(t.FloorC, 'f', -1, 64) + " °C first"
	}
	return ""
}
