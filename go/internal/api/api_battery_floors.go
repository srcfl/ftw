package api

import (
	"sort"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/socfloor"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// batteryFloorsStatus reports each battery's minimum charge levels with where
// they came from, and the backup energy above the off-grid ones.
//
// An inverter that reports its minimums is the source of truth; the config is
// the fallback; with neither the level is unknown and nothing is assumed
// (internal/socfloor). It only shows: off the grid FTW observes.
//
//	battery_floors[driver].on_grid  the level the planner and dispatch work to
//	battery_floors[driver].off_grid the level the inverter keeps for the house
//
// each as {fract, source, config_fract, mismatch}. on_grid also carries
// in_use_fract, the discharge floor dispatch works with now. That is the
// inverter's level when source is "inverter", and otherwise whatever floor
// Core had before it knew the inverter's.
//
// backup is {usable_wh, complete, discharge_efficiency}: the energy above the
// off-grid minimums, whether every battery's is known (when not, no time may
// be shown), and the efficiency the client divides by.
func (s *Server) batteryFloorsStatus(ctrl *control.State, caps map[string]float64, now time.Time) (map[string]any, map[string]any) {
	s.deps.CfgMu.RLock()
	var cfgBatteries map[string]config.Battery
	plannerMin, dischargeEff := 0.0, config.DefaultDischargeEfficiency
	if s.deps.Cfg != nil {
		cfgBatteries = s.deps.Cfg.Batteries
		if pl := s.deps.Cfg.Planner; pl != nil {
			plannerMin = pl.SoCMin
			if pl.DischargeEfficiency > 0 {
				dischargeEff = pl.DischargeEfficiency
			}
		}
	}
	// Copy what is read after the lock.
	cfgOn := map[string]*float64{}
	cfgOff := map[string]*float64{}
	for name, b := range cfgBatteries {
		var on *float64
		if b.SoCMin != nil {
			v := *b.SoCMin
			on = &v
		}
		if plannerMin > 0 && (on == nil || plannerMin > *on) {
			v := plannerMin
			on = &v
		}
		cfgOn[name] = on
		if b.SoCMinOffGrid != nil {
			v := *b.SoCMinOffGrid
			cfgOff[name] = &v
		}
	}
	s.deps.CfgMu.RUnlock()

	floors := map[string]any{}
	var batteries []socfloor.Battery
	socKnown := true
	readings := s.deps.Tel.ReadingsByType(telemetry.DerBattery)
	sort.Slice(readings, func(i, j int) bool { return readings[i].Driver < readings[j].Driver })
	for _, r := range readings {
		if !statusDriverTelemetryUsable(s.deps.Tel, r.Driver) {
			continue
		}
		name := r.Driver
		configOn := cfgOn[name]
		if configOn == nil && plannerMin > 0 {
			v := plannerMin
			configOn = &v
		}
		var devOn, devOff *float64
		if v, ok := r.SoCFloorOnGridNow(now); ok {
			devOn = &v
		}
		if v, ok := r.SoCFloorOffGridNow(now); ok {
			devOff = &v
		}
		on := socfloor.Resolve(devOn, configOn)
		off := socfloor.Resolve(devOff, cfgOff[name])
		onView := floorView(on)
		if ctrl != nil {
			inUse, _ := ctrl.SoCFloorInUse(name)
			onView["in_use_fract"] = inUse
		}
		floors[name] = map[string]any{"on_grid": onView, "off_grid": floorView(off)}

		capWh, hasCap := caps[name]
		if !hasCap || capWh <= 0 {
			continue
		}
		if r.SoC == nil || now.Sub(r.SoCUpdatedAt) > telemetry.BatterySoCMaxAge {
			socKnown = false
			continue
		}
		batteries = append(batteries, socfloor.Battery{CapacityWh: capWh, SoC: *r.SoC, OffGrid: off})
	}
	be := socfloor.BackupEnergy(batteries)
	backup := map[string]any{
		"usable_wh":            be.UsableWh,
		"complete":             be.Complete && socKnown,
		"discharge_efficiency": dischargeEff,
	}
	return floors, backup
}

func floorView(f socfloor.Floor) map[string]any {
	v := map[string]any{
		"source":       string(f.Source),
		"fract":        nil,
		"config_fract": nil,
		"mismatch":     f.Mismatch,
	}
	if f.Known() {
		v["fract"] = f.Fract
	}
	if f.Config != nil {
		v["config_fract"] = *f.Config
	}
	return v
}
