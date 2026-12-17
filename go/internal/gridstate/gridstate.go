// Package gridstate tells whether the site is on the grid or islanded, from
// what its inverters report (#2125). A hybrid inverter with a backup switch
// keeps the house on its battery when the grid goes; its driver reports
// `grid_state` on the inverter stream, read from an explicit vendor status
// in the same poll, never from voltage, frequency or power. An inverter in
// backup mode forms its own grid with normal V and Hz.
//
// The site is off grid once a fresh report has said so for OffGridAfter,
// and back on grid once every fresh report has said on grid for
// OnGridAfter. With no fresh report it is unknown, and unknown keeps every
// behaviour as it was before grid state existed.
package gridstate

import (
	"slices"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// State is the site's grid state.
type State string

const (
	Unknown State = "unknown"
	OnGrid  State = "on_grid"
	OffGrid State = "off_grid"
)

const (
	// OffGridAfter is how long a report of an islanded inverter must hold
	// before the site counts as off grid. A FoxESS inverter opens its grid
	// relay for 9 to 20 s on its own fault checks, with the grid still there
	// (nathanmarlor/foxess_modbus#1314), and one spurious reading has been
	// seen; neither is an outage worth a notification.
	OffGridAfter = 30 * time.Second
	// OnGridAfter is how long every report must say on grid before the site
	// counts as back: a returning grid can drop again in its first minute.
	OnGridAfter = 60 * time.Second
	// FreshFor is how old a report may be. Drivers poll every few seconds;
	// a report older than this says nothing about the grid now.
	FreshFor = 30 * time.Second
)

// Report is one inverter's grid state as its driver read it.
type Report struct {
	Driver string `json:"driver"`
	State  State  `json:"state"`
}

// Status is the site's grid state and what it rests on.
type Status struct {
	State State `json:"state"`
	// SinceMs is when the site entered State, in Unix ms; 0 before the
	// first observation.
	SinceMs int64 `json:"since_ms,omitempty"`
	// Reports are the fresh reports the state rests on.
	Reports []Report `json:"reports,omitempty"`
}

// Tracker holds the site's grid state between observations.
type Tracker struct {
	mu     sync.Mutex
	status Status
	// raw is the state the latest reports point to, and rawSince when they
	// first did, for the debounce.
	raw      State
	rawSince time.Time
}

// New returns a tracker in the unknown state.
func New() *Tracker {
	return &Tracker{status: Status{State: Unknown}, raw: Unknown}
}

// Status is the latest observed state.
func (t *Tracker) Status() Status {
	if t == nil {
		return Status{State: Unknown}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.status
	out.Reports = slices.Clone(t.status.Reports)
	return out
}

// Observe folds the fresh reports at now into the state, and reports
// whether the state changed. A state is dated from when the reports first
// pointed to it, so an outage starts when the inverter first said so.
func (t *Tracker) Observe(now time.Time, reports []Report) (Status, bool) {
	raw := Unknown
	for _, r := range reports {
		if r.State == OffGrid {
			raw = OffGrid
			break
		}
		if r.State == OnGrid {
			raw = OnGrid
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if raw != t.raw || t.rawSince.IsZero() {
		t.raw, t.rawSince = raw, now
	}
	held := now.Sub(t.rawSince)
	next := t.status.State
	switch raw {
	case OffGrid:
		if held >= OffGridAfter {
			next = OffGrid
		}
	case OnGrid:
		if t.status.State != OffGrid || held >= OnGridAfter {
			next = OnGrid
		}
	default:
		next = Unknown
	}
	changed := next != t.status.State
	if changed || t.status.SinceMs == 0 {
		t.status.SinceMs = t.rawSince.UnixMilli()
	}
	t.status.State = next
	t.status.Reports = slices.Clone(reports)
	out := t.status
	out.Reports = slices.Clone(t.status.Reports)
	return out, changed
}

// Reports reads each driver's fresh grid state from its inverter stream: a
// driver whose telemetry is not live, or that has not reported for
// FreshFor, says nothing. A device fault does not silence it, since an
// islanding inverter may report the islanding as one
// (telemetry.Store.GridInverter).
func Reports(store *telemetry.Store, drivers []string, now time.Time) []Report {
	if store == nil {
		return nil
	}
	var out []Report
	for _, name := range drivers {
		r, ok := store.GridInverter(name)
		if !ok || now.Sub(r.UpdatedAt) > FreshFor {
			continue
		}
		switch State(r.GridState) {
		case OnGrid, OffGrid:
			out = append(out, Report{Driver: name, State: State(r.GridState)})
		}
	}
	slices.SortFunc(out, func(a, b Report) int {
		if a.Driver < b.Driver {
			return -1
		}
		if a.Driver > b.Driver {
			return 1
		}
		return 0
	})
	return out
}
