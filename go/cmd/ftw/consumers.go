package main

import (
	"context"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/ha"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// consumerSampleEvery is how often Core reads the configured consumers. A
// sauna or a heat pump runs for many minutes; this is fast enough for the
// plan to hear of it well inside one slot.
const consumerSampleEvery = 10 * time.Second

// consumerReading reads a configured consumer's power from its driver: the
// meter reading (a Shelly on the sauna), or a named metric (hp_power_w from
// a heat pump driver). Only a driver that still reports counts.
func consumerReading(tel *telemetry.Store) consumers.ReadFunc {
	return func(driver, metric string) (float64, time.Time, bool) {
		if metric == "" {
			return tel.OnlineRawW(driver, telemetry.DerMeter)
		}
		if !tel.DriverHealth(driver).TelemetryLive() {
			return 0, time.Time{}, false
		}
		return tel.LatestMetric(driver, metric)
	}
}

// startConsumerInputs makes the one store every consumer input writes:
// configured drivers through the tracker, the local API and Home Assistant.
func startConsumerInputs(ctx context.Context, tel *telemetry.Store, cfg *config.Config) (*consumers.Store, *consumers.Tracker) {
	store := consumers.NewStore()
	tracker := consumers.NewTracker(store, consumerReading(tel))
	tracker.SetMeters(cfg.ConsumerMeters())
	go tracker.Run(ctx, consumerSampleEvery)
	return store, tracker
}

// withConsumerAnnouncements lets Home Assistant tell the planner what a
// consumer does, on the same path as PUT /api/consumers/{name}.
func withConsumerAnnouncements(cb ha.CommandCallbacks, store *consumers.Store) ha.CommandCallbacks {
	if store != nil {
		cb.AnnounceConsumer = func(name string, payload []byte) error {
			return store.AnnounceJSON(name, payload, time.Now())
		}
	}
	return cb
}
