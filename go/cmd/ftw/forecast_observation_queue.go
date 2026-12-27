package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/srcfl/ftw/go/internal/energyforecast"
	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/state"
)

// Keep a bounded backlog of completed intervals. The observer owns this queue;
// issuing forecasts and scoring them must not postpone the next measurement.
const maxPendingForecastObservations = 64

type forecastObservationJob struct {
	observation forecasting.Observation
	site        forecastSite
	weather     *state.ForecastPoint
	away        bool
	split       bool // someone left or came home inside this quarter
	archived    bool
}

func newObservationJob(o forecasting.Observation, site forecastSite, away loadmodel.Away) forecastObservationJob {
	return forecastObservationJob{observation: o, site: site,
		away: away.At(time.UnixMilli(o.StartMS)), split: away.Splits(o.StartMS, o.EndMS)}
}

func (f *forecastTracker) runObservations(ctx context.Context) {
	defer func() {
		drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		f.flushObservations(drain)
		if len(f.pendingObservations) > 0 {
			slog.Error("forecast archive: shutdown observations still pending", "intervals", len(f.pendingObservations))
		}
	}()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			f.observe(ctx)
		}
	}
}

// Capture new intervals before disk work, but let a recovered backlog free
// capacity before rejecting the captured evidence. The same deadline bounds
// both drains; recovery never postpones the next observation indefinitely.
func (f *forecastTracker) acceptObservations(ctx context.Context, jobs []forecastObservationJob, flush func(context.Context)) {
	if len(f.pendingObservations)+len(jobs) > maxPendingForecastObservations {
		flush(ctx)
	}
	for _, job := range jobs {
		f.enqueueObservation(job)
	}
	flush(ctx)
}

func (f *forecastTracker) enqueueObservation(job forecastObservationJob) {
	if len(f.pendingObservations) == maxPendingForecastObservations {
		f.mu.Lock()
		f.observationOverflow = true
		f.observationDrops++
		f.mu.Unlock()
		slog.Error("forecast archive: observation queue full", "start_ms", job.observation.StartMS)
		return
	}
	f.pendingObservations = append(f.pendingObservations, job)
}

func (f *forecastTracker) flushObservations(ctx context.Context) {
	f.flushObservationsWith(ctx, f.store.SaveForecastObservation, f.updateObservation)
}

// Save and update retries keep the original evidence and captured features.
// A successful save followed by a failed model update skips saving on retry.
func (f *forecastTracker) flushObservationsWith(ctx context.Context,
	save func(context.Context, forecasting.Observation) error,
	update func(context.Context, forecastObservationJob) error) {
	for len(f.pendingObservations) > 0 {
		if ctx.Err() != nil {
			return
		}
		job := &f.pendingObservations[0]
		writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		phase := "observation_save_pending"
		var err error
		if !job.archived {
			err = save(writeCtx, job.observation)
			if err == nil {
				job.archived = true
			}
		}
		if err == nil {
			phase = "model_save_pending"
			err = update(writeCtx, *job)
		}
		if err != nil && writeCtx.Err() != nil {
			err = errors.Join(err, writeCtx.Err())
		}
		cancel()
		f.mu.Lock()
		if err != nil {
			f.observationError = phase
		} else {
			f.observationError = ""
		}
		f.mu.Unlock()
		rejected := job.archived && energyforecast.IsObservationRejected(err) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
		if err != nil && !rejected {
			slog.Warn("forecast archive: observation retained for retry", "phase", phase, "start_ms", job.observation.StartMS, "err", err)
			return
		}
		if rejected {
			slog.Warn("forecast archive: archived observation rejected by model", "start_ms", job.observation.StartMS, "err", err)
		}
		f.pendingObservations[0] = forecastObservationJob{}
		f.pendingObservations = f.pendingObservations[1:]
		f.requestScoring()
	}
	f.mu.Lock()
	if f.observationOverflow {
		slog.Info("forecast archive: observation queue recovered", "dropped_intervals", f.observationDrops)
	}
	f.observationOverflow = false
	f.mu.Unlock()
}

func (f *forecastTracker) updateObservation(ctx context.Context, job forecastObservationJob) error {
	if f.candidate == nil {
		return nil
	}
	if f.configMu != nil {
		f.configMu.RLock()
		defer f.configMu.RUnlock()
	}
	f.learningMu.RLock()
	defer f.learningMu.RUnlock()
	current := f.site()
	// Old configuration evidence remains in the archive, but must not switch
	// the current model back to a previous identity when the queue recovers.
	if current.IdentityPending || current.Revision != job.site.Revision {
		return nil
	}
	site := f.learningSiteLocked(job.site)
	o := job.observation
	if job.split {
		// The archive keeps what was measured; the model learns the sun only.
		o.LoadKnown = false
	}
	return f.candidate.Update(ctx, site, o, job.weather, job.away)
}
