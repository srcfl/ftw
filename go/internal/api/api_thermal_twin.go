package api

import (
	"net/http"
	"slices"

	"github.com/srcfl/ftw/go/internal/heattwin"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

// GET /api/thermal/twins — each declared room sensor's learned twin, in
// shadow. `shadow: true` is part of the answer, not decoration: nothing in
// Core plans or commands from these, and a reader must not infer that a
// trusted twin is steering anything. zones and updated_at are the common
// model's, and are there only where the owner has set it up. Where they have
// not, suggested is a heat-twin.json made from what the drivers report.
func (s *Server) handleThermalTwins(w http.ResponseWriter, r *http.Request) {
	twins := []thermaltwin.ZoneStatus{}
	if s.deps.ThermalTwin != nil {
		twins = s.deps.ThermalTwin.Snapshot()
	}
	out := map[string]any{
		"shadow":  true,
		"enabled": s.deps.ThermalTwin != nil,
		"twins":   twins,
	}
	if s.deps.HeatTwin != nil && s.deps.HeatTwin.Enabled() {
		zones, at := s.deps.HeatTwin.Snapshot()
		out["zones"] = zones
		if !at.IsZero() {
			out["updated_at"] = at
		}
	} else if s.deps.HeatTwin != nil && s.deps.Tel != nil {
		if v := s.suggestHeatTwin(); v != nil {
			out["suggested"] = v
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) suggestHeatTwin() *heattwin.Suggestion {
	metrics, power := map[string][]string{}, map[string][]string{}
	for d := range s.deps.Tel.AllHealth() {
		for _, m := range s.deps.Tel.LatestMetricsByDriver(d) {
			metrics[d] = append(metrics[d], m.Name)
		}
		for kind, t := range map[string]telemetry.DerType{"meter": telemetry.DerMeter, "pv": telemetry.DerPV, "battery": telemetry.DerBattery, "ev": telemetry.DerEV} {
			if s.deps.Tel.Get(d, t) != nil {
				power[kind] = append(power[kind], d)
			}
		}
	}
	for _, ds := range power {
		slices.Sort(ds)
	}
	if s.deps.Ctrl != nil && s.deps.CtrlMu != nil {
		s.deps.CtrlMu.Lock()
		site := s.deps.Ctrl.SiteMeterDriver
		s.deps.CtrlMu.Unlock()
		if slices.Contains(power["meter"], site) {
			power["meter"] = []string{site}
		}
	}
	return heattwin.Suggest(metrics, power)
}
