package mpc

import (
	"fmt"
	"slices"
	"strings"
)

// calibratingBatteries names the batteries among drivers that answer and
// calibrate themselves, sorted; nil drivers means every one. A calibrating
// battery that has gone quiet is offline: the plan waits for it as for any
// other.
func (s *Service) calibratingBatteries(drivers []string) []string {
	if s == nil || s.Tele == nil {
		return nil
	}
	all := s.Tele.CalibratingBatteries()
	if drivers == nil {
		return all
	}
	var out []string
	for _, name := range all {
		if slices.Contains(drivers, name) {
			out = append(out, name)
		}
	}
	return out
}

// fleetDrivers names the fleet's batteries the planner counts.
func fleetDrivers(fleet []BatteryFleetMember) []string {
	out := make([]string, 0, len(fleet))
	for _, b := range fleet {
		if b.Driver != "" && b.CapacityWh > 0 {
			out = append(out, b.Driver)
		}
	}
	return out
}

// onlyCalibrating reports whether every battery in drivers calibrates
// itself. When another one is offline the plan waits for it, as before.
func onlyCalibrating(drivers, calibrating []string) bool {
	if len(calibrating) == 0 {
		return false
	}
	for _, d := range drivers {
		if !slices.Contains(calibrating, d) {
			return false
		}
	}
	return true
}

// withoutBattery plans the site as one without a battery.
func withoutBattery(p Params) Params {
	p.CapacityWh, p.InitialSoC, p.MaxChargeW, p.MaxDischargeW = 0, 0, 0, 0
	p.Storages = nil
	return p
}

func calibrationWarning(names []string) string {
	if len(names) == 1 {
		return fmt.Sprintf("%s is calibrating and controls itself. The plan leaves it out until it is done, then plans from its real charge level.", names[0])
	}
	return fmt.Sprintf("%s are calibrating and control themselves. The plan leaves them out until they are done, then plans from their real charge levels.",
		strings.Join(names, ", "))
}

// calibrationWait is why Core's own planner, which needs a battery, keeps
// the last plan while every battery calibrates.
func calibrationWait(names []string) string {
	return "Waiting for " + strings.Join(names, ", ") + " to finish calibrating: Core's own planner needs a battery it can control"
}
