package main

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/energyforecast"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
)

// partsSource is the consumers hub, as the forecast adapter uses it.
type partsSource interface {
	Specs() []consumers.Spec
	Now(time.Time) ([]consumers.Spec, []consumers.LiveState, []consumers.Own)
	QuarterParts(int64, time.Time) ([]consumers.Quarter, *[3]float64)
	PendingRuns() []consumers.Run
	LearnedRuns([]consumers.Run)
	SetLearned(map[string]consumers.LearnedStatus, *consumers.RestPhases)
	SitePhases() int
}

// maxRunsPerUpdate is the worker's limit on runs in one update.
const maxRunsPerUpdate = 256

// SetParts lets the forecast learn and forecast the parts of the load, when
// the worker can.
func (r *rustForecast) SetParts(p partsSource) {
	r.mu.Lock()
	r.parts = p
	r.mu.Unlock()
}

func (r *rustForecast) partsFor() partsSource {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.partsSupported {
		return nil
	}
	return r.parts
}

func wireSpecs(specs []consumers.Spec) *[]energyforecast.PartSpec {
	out := make([]energyforecast.PartSpec, 0, len(specs))
	for _, s := range specs {
		w := energyforecast.PartSpec{ID: s.ID, Kind: string(s.Kind), Phases: s.Phases}
		if s.RunMinutes > 0 {
			m := float64(s.RunMinutes)
			w.RunMinutes = &m
		}
		out = append(out, w)
	}
	return &out
}

// partsUpdate fills an update with the parts: their list, what each drew
// over the observation's quarter, the household's phases then, and the
// finished runs the worker has not learned. It returns the runs it sent.
func partsUpdate(p partsSource, req *energyforecast.UpdateRequest, now time.Time) []consumers.Run {
	if p == nil {
		return nil
	}
	req.Parts = wireSpecs(p.Specs())
	for i := range req.Observations {
		o := &req.Observations[i]
		quarters, household := p.QuarterParts(o.ValidStartMs, now)
		for _, q := range quarters {
			o.Parts = append(o.Parts, energyforecast.QuarterPart{ID: consumers.PartID(q.Name), W: q.W, PhaseW: q.PhaseW, Announced: q.Announced})
		}
		o.HouseholdPhaseW = household
	}
	// Only runs over by the update's origin: one that ended later waits for
	// the update that reaches it.
	var runs []consumers.Run
	for _, run := range p.PendingRuns() {
		if run.EndMs <= req.OriginMs && len(runs) < maxRunsPerUpdate {
			runs = append(runs, run)
		}
	}
	for _, run := range runs {
		req.Runs = append(req.Runs, energyforecast.Run{ID: consumers.PartID(run.Name), StartMs: run.StartMs,
			EndMs: run.EndMs, EnergyWh: run.EnergyWh, ProfileW: run.ProfileW})
	}
	return runs
}

// withoutParts is the same update with nothing of the parts in it.
func withoutParts(req energyforecast.UpdateRequest) energyforecast.UpdateRequest {
	req.Parts, req.Runs = nil, nil
	obs := make([]energyforecast.Observation, len(req.Observations))
	for i, o := range req.Observations {
		o.Parts, o.HouseholdPhaseW = nil, nil
		obs[i] = o
	}
	req.Observations = obs
	return req
}

// updateWithParts sends an update with the parts. If the worker refuses it,
// it sends the update again without them, so a part's bad record never
// stops the house from learning, and drops the runs it sent.
func (r *rustForecast) updateWithParts(ctx context.Context, req energyforecast.UpdateRequest, now time.Time) (energyforecast.UpdateReply, error) {
	p := r.partsFor()
	runs := partsUpdate(p, &req, now)
	reply, err := r.client.Update(ctx, req)
	if err == nil {
		if p != nil {
			p.LearnedRuns(runs)
			learned, rest := learnedByName(p.Specs(), reply)
			p.SetLearned(learned, rest)
		}
		return reply, nil
	}
	if p == nil || ctx.Err() != nil {
		return reply, err
	}
	plain, plainErr := r.client.Update(ctx, withoutParts(req))
	if plainErr != nil {
		return plain, err
	}
	slog.Warn("forecast worker refused the parts of the load; learned the house without them", "err", err, "runs_dropped", len(runs))
	p.LearnedRuns(runs)
	return plain, nil
}

func learnedByName(specs []consumers.Spec, reply energyforecast.UpdateReply) (map[string]consumers.LearnedStatus, *consumers.RestPhases) {
	byID := map[string]string{}
	for _, s := range specs {
		byID[s.ID] = s.Name
	}
	out := map[string]consumers.LearnedStatus{}
	for _, p := range reply.Parts {
		name, ok := byID[p.ID]
		if !ok {
			continue
		}
		out[name] = consumers.LearnedStatus{Runs: p.Runs, TypicalMinutes: p.TypicalMinutes, TypicalW: p.TypicalW,
			HabitQuarters: p.HabitQuarters, HeatingWPerDegC: p.HeatingWPerDegC, HabitMAEW: p.HabitMAEW, FlatMAEW: p.FlatMAEW}
	}
	var rest *consumers.RestPhases
	if reply.RestPhases != nil {
		rest = &consumers.RestPhases{Share: reply.RestPhases.Share, Quarters: reply.RestPhases.Quarters}
	}
	return out, rest
}

// PredictParts forecasts the parts over the planner's slots from now, with
// the worker's current learning. A slot that has begun counts only its
// remaining time.
func (r *rustForecast) PredictParts(ctx context.Context, site forecastSite, slots []mpc.Slot, now time.Time, weather []state.ForecastPoint, away func(time.Time) bool) ([]consumers.SlotForecast, error) {
	p := r.partsFor()
	if p == nil {
		return nil, errors.New("forecast worker has no parts")
	}
	specs, live, own := p.Now(now)
	if len(specs) == 0 {
		return nil, errors.New("no parts")
	}
	r.mu.RLock()
	saved := r.saved
	r.mu.RUnlock()
	origin := now.UnixMilli()
	if saved.SiteID != site.SiteID || saved.ConfigRevision != rustConfigRevision(site) {
		saved = savedForecastState{}
	}
	if saved.LatestAvailableMS > origin {
		return nil, errors.New("forecast state newer than now")
	}
	type piece struct {
		slot       int
		start, end int64
	}
	var pieces []piece
	var horizon []energyforecast.HorizonSlot
	for i, s := range slots {
		end := s.StartMs + int64(s.LenMin)*60_000
		for at := s.StartMs / quarterMs * quarterMs; at < end; at += quarterMs {
			a, b := max(at, s.StartMs, origin), min(at+quarterMs, end)
			if a >= b || len(horizon) >= energyforecast.MaxHorizon {
				continue
			}
			home := away == nil || !away(time.UnixMilli(at))
			horizon = append(horizon, energyforecast.HorizonSlot{Interval: energyforecast.Interval{ValidStartMs: a, ValidEndMs: b},
				Features: rustFeatures(time.UnixMilli(at), site, home, forecastRow(weather, at, origin))})
			pieces = append(pieces, piece{i, a, b})
		}
	}
	if len(horizon) == 0 {
		return nil, errors.New("no remaining interval")
	}
	req := energyforecast.PredictRequest{RequestContext: energyforecast.RequestContext{
		RequestID: uuid.NewString(), SiteID: site.SiteID, ConfigRevision: rustConfigRevision(site), OriginMs: origin,
		Config: rustForecastConfig(site), State: saved.State}, Horizon: horizon, Parts: wireSpecs(specs)}
	for _, l := range live {
		w := energyforecast.PartLive{ID: l.ID, AtMs: l.AtMs, W: l.W}
		if len(l.PhaseW) == 3 {
			w.PhaseW = &[3]float64{l.PhaseW[0], l.PhaseW[1], l.PhaseW[2]}
		}
		if l.Running {
			start, wh, recent := l.RunStartMs, l.RunEnergyWh, l.RecentW
			w.RunStartMs, w.RunEnergyWh, w.RecentW = &start, &wh, &recent
		}
		req.PartsLive = append(req.PartsLive, w)
	}
	for _, o := range own {
		f := energyforecast.PartForecast{ID: o.ID}
		for _, w := range o.Windows {
			if w.EndMs > origin {
				f.Windows = append(f.Windows, energyforecast.PartWindow{StartMs: w.StartMs, EndMs: w.EndMs, W: w.W})
			}
		}
		if o.UntilMs > origin {
			until := o.UntilMs
			f.UntilMs = &until
		}
		if f.Windows == nil {
			f.Windows = []energyforecast.PartWindow{}
		}
		req.PartsForecast = append(req.PartsForecast, f)
	}
	reply, err := r.client.Predict(ctx, req)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	out := make([]consumers.SlotForecast, len(slots))
	covered := make([]int64, len(slots))
	sitePhases := p.SitePhases()
	for k, pc := range pieces {
		f := &out[pc.slot]
		sp := reply.Predictions[k].Parts
		weight := float64(pc.end - pc.start)
		f.PartsW += sp.W * weight
		f.HabitW += sp.HabitW * weight
		f.UnknownPhaseW += sp.UnknownPhaseW * weight
		for ph := range 3 {
			f.PhaseW[ph] += sp.PhaseW[ph] * weight
			f.RestShare[ph] += sp.RestShare[ph] * weight
		}
		if f.ByName == nil {
			f.ByName = map[string]float64{}
		}
		for j, part := range sp.ByPart {
			f.ByName[names[j]] += part.W * weight
		}
		covered[pc.slot] += pc.end - pc.start
	}
	for i := range out {
		f := &out[i]
		f.Source, f.SitePhases = "energyplan", sitePhases
		if covered[i] == 0 {
			continue
		}
		c := float64(covered[i])
		f.PartsW /= c
		f.HabitW /= c
		f.UnknownPhaseW /= c
		for ph := range 3 {
			f.PhaseW[ph] /= c
			f.RestShare[ph] /= c
		}
		for name, w := range f.ByName {
			f.ByName[name] = w / c
		}
	}
	return out, nil
}

const quarterMs = int64(15 * time.Minute / time.Millisecond)

// partsPredictor is a forecast candidate that also forecasts the parts.
type partsPredictor interface {
	PredictParts(ctx context.Context, site forecastSite, slots []mpc.Slot, now time.Time, weather []state.ForecastPoint, away func(time.Time) bool) ([]consumers.SlotForecast, error)
}

func partsSpans(slots []mpc.Slot) []consumers.Span {
	out := make([]consumers.Span, len(slots))
	for i, s := range slots {
		out[i] = consumers.Span{StartMs: s.StartMs, EndMs: s.StartMs + int64(s.LenMin)*60_000}
	}
	return out
}

// nextByName is what each part is expected to draw per slot, for its status.
func nextByName(slots []mpc.Slot, f []consumers.SlotForecast, now time.Time) map[string][]consumers.Window {
	out := map[string][]consumers.Window{}
	for i, s := range slots {
		start := max(s.StartMs, now.UnixMilli())
		end := s.StartMs + int64(s.LenMin)*60_000
		if start >= end {
			continue
		}
		for name, w := range f[i].ByName {
			out[name] = append(out[name], consumers.Window{StartMs: start, EndMs: end, W: math.Round(w)})
		}
	}
	return out
}
