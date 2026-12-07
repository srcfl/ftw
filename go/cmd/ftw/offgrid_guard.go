package main

import (
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/srcfl/ftw/go/internal/gridstate"
	"github.com/srcfl/ftw/go/internal/telemetry"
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

// v2xForceSource is the part of drivers.Registry that ends forced charges.
type v2xForceSource interface {
	OffGridForcedDrivers() []string
	EndOffGridForce(driver string)
}

// endUnpluggedV2XForces ends a forced V2X charge once its driver reports the
// car unplugged: the force lasts one session. A forced EV charger ends with
// its loadpoint's manual hold instead (loadpoint.Controller).
func endUnpluggedV2XForces(reg v2xForceSource, tel *telemetry.Store) {
	for _, name := range reg.OffGridForcedDrivers() {
		r := tel.Get(name, telemetry.DerV2X)
		if r == nil || len(r.Data) == 0 {
			continue
		}
		var plug struct {
			Connected     *bool `json:"connected"`
			PlugConnected *bool `json:"plug_connected"`
		}
		if json.Unmarshal(r.Data, &plug) != nil {
			continue
		}
		connected := plug.Connected
		if connected == nil {
			connected = plug.PlugConnected
		}
		if connected != nil && !*connected {
			reg.EndOffGridForce(name)
			slog.Info("off-grid: forced V2X charge ended, the car is unplugged", "driver", name)
		}
	}
}
