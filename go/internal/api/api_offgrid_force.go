package api

import (
	"net/http"
)

// OffGridForcer holds the operator's one-off forced charges while the site
// is off the grid (drivers.Registry implements it). A force covers one
// charger or V2X driver, for its session or until the grid is back,
// whichever ends first. It is kept in memory only: after a restart off grid
// every charger is at 0 W again.
//
// FTW does not know the inverter's island-mode output limit. A forced
// charge may take more than the inverter can give; the operator who passes
// force_off_grid accepts that risk. The fuse and import clamps still apply.
type OffGridForcer interface {
	ForceOffGrid(driver string) error
	EndOffGridForce(driver string)
	OffGridForced(driver string) bool
	OffGridForcedDrivers() []string
}

// offGridForceWarning goes out with a forced charge only: in the API
// response's warning field and in the log line. Nothing else in the
// off-grid flow carries it.
const offGridForceWarning = "FTW does not know the inverter's maximum output while the house is off the grid. " +
	"You forced this charge and take the risk: it can overload the inverter or drain the battery the house runs on."

func (s *Server) offGridHeld() bool {
	return s.deps.OffGridHeld != nil && s.deps.OffGridHeld()
}

func (s *Server) offGridForced(driver string) bool {
	return s.deps.OffGridForce != nil && s.deps.OffGridForce.OffGridForced(driver)
}

func writeOffGridConflict(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusConflict, map[string]string{"error": msg, "reason": "off_grid"})
}

// offGridForceGate refuses a force unless the gate is closed for the island
// alone. A stale meter or a setup block keeps its own reason: the fuse
// clamps a forced charge relies on need a fresh site meter.
func (s *Server) offGridForceGate(w http.ResponseWriter) bool {
	if s.deps.OffGridForce == nil || s.deps.SiteDispatchBlocked == nil {
		writeOffGridConflict(w, "site dispatch is inhibited: off_grid; a forced charge is not available")
		return false
	}
	if reason := s.deps.SiteDispatchBlocked(); reason != "" && reason != "off_grid" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "site dispatch is inhibited: " + reason, "reason": reason})
		return false
	}
	return true
}

// offGridEVForce decides an EV command while the off-grid latch is held.
// ok false means it has answered. forced means the command starts or
// resumes a forced charge on this charger. Pause is always the 0 W hold; on
// a forced charger it ends the force without the flag.
func (s *Server) offGridEVForce(w http.ResponseWriter, driver, action string, force bool) (forced, ok bool) {
	if action == "ev_pause" && s.offGridForced(driver) {
		return false, true
	}
	if !force {
		writeOffGridConflict(w, "site dispatch is inhibited: off_grid")
		return false, false
	}
	if !s.offGridForceGate(w) {
		return false, false
	}
	switch action {
	case "ev_pause":
		return false, true
	case "ev_start", "ev_resume":
	default:
		writeOffGridConflict(w, "site dispatch is inhibited: off_grid; a forced charge is a start or resume")
		return false, false
	}
	// The force ends with the loadpoint's session, which only a loadpoint
	// can tell.
	if s.deps.LoadpointCtrl == nil || s.deps.Loadpoints == nil {
		writeOffGridConflict(w, "site dispatch is inhibited: off_grid; a forced charge needs a configured loadpoint")
		return false, false
	}
	for _, st := range s.deps.Loadpoints.States() {
		if st.DriverName == driver {
			return true, true
		}
	}
	writeOffGridConflict(w, "site dispatch is inhibited: off_grid; a forced charge needs a configured loadpoint")
	return false, false
}

// offGridV2XForce decides a V2X command while the off-grid latch is held:
// only a forced charge of zero or more watts passes, and a stop of a forced
// driver needs no flag.
func (s *Server) offGridV2XForce(w http.ResponseWriter, driver, action string, powerW float64, force bool) bool {
	stop := action == "v2x_set_power" && powerW == 0
	if !force && !(stop && s.offGridForced(driver)) {
		writeOffGridConflict(w, "site dispatch is inhibited: off_grid")
		return false
	}
	if !s.offGridForceGate(w) {
		return false
	}
	if action != "v2x_set_power" || powerW < 0 {
		writeOffGridConflict(w, "site dispatch is inhibited: off_grid; a forced V2X command only charges the car")
		return false
	}
	return true
}
