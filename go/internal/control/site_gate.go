package control

import (
	"time"

	"github.com/srcfl/ftw/go/internal/sitelogic"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// SiteMeterFreshness is sitelogic.EvaluateGate on the telemetry store: the
// site meter's age and, with a fuse, its phase currents. Without a store
// or a site meter the gate stays open.
func SiteMeterFreshness(
	tel *telemetry.Store,
	meter string,
	fuseAmps float64,
	phases int,
	timeout time.Duration,
	now time.Time,
) sitelogic.GateDecision {
	if tel == nil || meter == "" {
		return sitelogic.GateDecision{}
	}
	in := sitelogic.GateInput{
		Meter: meter, FuseAmps: fuseAmps, Phases: phases, Timeout: timeout, Now: now,
	}
	if r := tel.Get(meter, telemetry.DerMeter); r != nil {
		in.MeterSeen, in.MeterUpdatedAt = true, r.UpdatedAt
	}
	if fuseAmps > 0 {
		in.PhaseMetrics = PhaseMetrics(tel.LatestMetricsByDriver(meter))
	}
	return sitelogic.EvaluateGate(in)
}

// SiteMeterGate is the pre-dispatch verdict for a site meter and fuse: its
// age and phase currents, and whether it repeats one reading while FTW's
// devices move. Only the running site meter can be frozen. Call it with
// the control lock held; it advances the frozen-meter detector.
func (s *State) SiteMeterGate(
	tel *telemetry.Store,
	meter string,
	fuseAmps float64,
	phases int,
	timeout time.Duration,
	now time.Time,
) sitelogic.GateDecision {
	s.ObserveSiteMeterFreeze(tel, now)
	frozen := meter == s.SiteMeterDriver && s.SiteMeterFrozen()
	return SiteMeterFreshness(tel, meter, fuseAmps, phases, timeout, now).FrozenMeter(frozen)
}

// PhaseMetrics converts telemetry metric snapshots for sitelogic.
func PhaseMetrics(snaps []telemetry.MetricSnapshot) []sitelogic.Metric {
	out := make([]sitelogic.Metric, 0, len(snaps))
	for _, m := range snaps {
		out = append(out, sitelogic.Metric{Name: m.Name, Value: m.Value, UpdatedAt: m.UpdatedAt})
	}
	return out
}
