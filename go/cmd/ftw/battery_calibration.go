package main

import (
	"log/slog"
	"sort"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// batteryCalibrations remembers which batteries are calibrating themselves.
// A driver reports every poll; the control tick says once when a calibration
// starts and once when it ends, and replans on each, since the planner leaves
// a calibrating battery out and takes it back at its real charge level.
type batteryCalibrations struct {
	on map[string]bool
}

// observe returns the drivers whose calibration started and ended since the
// last call, sorted. A driver that is gone is forgotten without a word.
func (c *batteryCalibrations) observe(health map[string]telemetry.DriverHealth) (started, ended []string) {
	if c.on == nil {
		c.on = map[string]bool{}
	}
	for name, h := range health {
		if h.Calibrating && !c.on[name] {
			started = append(started, name)
			c.on[name] = true
		}
	}
	for name := range c.on {
		h, ok := health[name]
		if !ok {
			delete(c.on, name)
		} else if !h.Calibrating {
			ended = append(ended, name)
			delete(c.on, name)
		}
	}
	sort.Strings(started)
	sort.Strings(ended)
	return started, ended
}

// logBatteryCalibrations writes one line per change and reports whether
// there was any.
func logBatteryCalibrations(started, ended []string) bool {
	for _, name := range started {
		slog.Info("battery calibrating: it controls itself, and FTW plans without it until it is done", "driver", name)
	}
	for _, name := range ended {
		slog.Info("battery calibration done: FTW controls the battery again", "driver", name)
	}
	return len(started)+len(ended) > 0
}
