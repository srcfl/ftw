package main

import (
	"sync"

	"github.com/srcfl/ftw/go/internal/gridstate"
)

// offGridGuard latches "do not actuate" for the life of the process.
//
// gridstate debounces what the UI and the journal call an outage. Control
// cannot wait for that, and it cannot trust the debounced value on its own:
// a config reload restarts the inverter driver, which drops the grid report,
// and the tracker then goes unknown immediately. Unknown used to mean "behave
// as before", which put the inverter back in dispatch for the few seconds
// until the next poll. The latch closes that window. It is not cleared by a
// reload, by a missing report, or by any state other than a fresh on-grid
// reading from every report.
type offGridGuard struct {
	mu   sync.Mutex
	held bool
}

func newOffGridGuard() *offGridGuard { return &offGridGuard{} }

// Held reports whether device writes are suppressed.
func (g *offGridGuard) Held() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.held
}

// Observe folds one gridstate sample into the latch. A fresh off-grid report
// suppresses immediately, before the outage debounce. Unknown, an empty
// report list, and a mix of states keep a hold that is already set and never
// start one. Only an on-grid status whose reports are all on-grid releases it.
func (g *offGridGuard) Observe(st gridstate.Status) (held, changed bool) {
	if g == nil {
		return false, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	next := offGridSuppress(g.held, st)
	changed = next != g.held
	g.held = next
	return next, changed
}

func offGridSuppress(held bool, st gridstate.Status) bool {
	for _, r := range st.Reports {
		if r.State == gridstate.OffGrid {
			return true
		}
	}
	if st.State == gridstate.OffGrid {
		return true
	}
	if st.State == gridstate.OnGrid && len(st.Reports) > 0 {
		for _, r := range st.Reports {
			if r.State != gridstate.OnGrid {
				return held
			}
		}
		return false
	}
	return held
}
