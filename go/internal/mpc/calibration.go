package mpc

import (
	"fmt"
	"sort"
	"strings"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// calibratingBatteries names the batteries among drivers that answer and
// calibrate themselves, sorted. nil drivers means every battery that reports.
// A calibrating battery that has gone quiet is offline, not calibrating: the
// plan waits for it as for any other.
func (s *Service) calibratingBatteries(drivers []string) []string {
	if s == nil || s.Tele == nil {
		return nil
	}
	if drivers == nil {
		for _, r := range s.Tele.ReadingsByType(telemetry.DerBattery) {
			drivers = append(drivers, r.Driver)
		}
	}
	var out []string
	for _, name := range drivers {
		if h := s.Tele.DriverHealth(name); h != nil && h.IsOnline() && h.Calibrating {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func fleetDrivers(fleet []BatteryFleetMember) []string {
	out := make([]string, 0, len(fleet))
	for _, b := range fleet {
		out = append(out, b.Driver)
	}
	return out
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
