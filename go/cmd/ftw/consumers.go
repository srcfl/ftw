package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/ha"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// consumerSampleEvery is how often Core reads the configured parts of the
// load. A sauna or a heat pump runs for many minutes; this is fast enough
// for the plan to hear of it well inside one slot.
const consumerSampleEvery = 10 * time.Second

// consumerPhaseMetrics are the per-phase powers a meter driver may emit.
var consumerPhaseMetrics = [...]string{"meter_l1_w", "meter_l2_w", "meter_l3_w"}

// consumerReading reads a configured part's power from its driver: the
// meter reading (a Shelly on the sauna), with its phases when the driver
// emits them, or a named metric (hp_power_w from a heat pump driver). Only
// a driver that still reports counts, and not one that reports a car
// charger: FTW counts that apart from the household, so taking it out of the
// household again would count it twice.
func consumerReading(tel *telemetry.Store) consumers.ReadFunc {
	warned := map[string]bool{} // read from the tracker's one goroutine
	return func(driver, metric string) (consumers.Reading, bool) {
		if tel.Get(driver, telemetry.DerEV) != nil || tel.Get(driver, telemetry.DerV2X) != nil {
			if !warned[driver] {
				warned[driver] = true
				slog.Warn("a car charger's driver cannot be a consumer; FTW counts it apart from the household", "driver", driver)
			}
			return consumers.Reading{}, false
		}
		if metric != "" {
			if !tel.DriverHealth(driver).TelemetryLive() {
				return consumers.Reading{}, false
			}
			w, at, ok := tel.LatestMetric(driver, metric)
			return consumers.Reading{W: w, At: at}, ok
		}
		w, at, ok := tel.OnlineRawW(driver, telemetry.DerMeter)
		if !ok {
			return consumers.Reading{}, false
		}
		r := consumers.Reading{W: w, At: at, PhaseW: meterPhases(tel, driver)}
		if r.PhaseW != nil {
			return r, true
		}
		var phases []float64
		for _, name := range consumerPhaseMetrics {
			pw, pat, ok := tel.LatestMetric(driver, name)
			if !ok || at.Sub(pat).Abs() > consumers.MaxReadingAge || pw < 0 {
				phases = nil
				break
			}
			phases = append(phases, pw)
		}
		r.PhaseW = phases
		return r, true
	}
}

// meterPhases reads a meter reading's phase powers (l1_w..l3_w, as the
// Shelly driver sends them); nil when it has none.
func meterPhases(tel *telemetry.Store, driver string) []float64 {
	r := tel.Get(driver, telemetry.DerMeter)
	if r == nil {
		return nil
	}
	var d struct {
		L1 *float64 `json:"l1_w"`
		L2 *float64 `json:"l2_w"`
		L3 *float64 `json:"l3_w"`
	}
	if json.Unmarshal(r.Data, &d) != nil || d.L1 == nil || d.L2 == nil || d.L3 == nil {
		return nil
	}
	out := []float64{*d.L1, *d.L2, *d.L3}
	for _, w := range out {
		if math.IsNaN(w) || math.IsInf(w, 0) || w < 0 {
			return nil
		}
	}
	return out
}

// evPhaseMaxW is the car charging above which the household's phases are
// not read: a car often charges on one phase, and taking it as balanced
// would teach the rest of the house an imbalance it does not have.
const evPhaseMaxW = 100

// householdPhases reads the household's draw on each phase: the site
// meter's phase powers, less a third each of what the battery and PV add,
// which are taken as balanced. It reads only a live meter whose phase
// powers add up to its total, and not while a car charges.
func householdPhases(tel *telemetry.Store, site func() (string, telemetry.ForecastOptions)) consumers.SiteFunc {
	return func() ([3]float64, time.Time, bool) {
		meter, opts := site()
		if meter == "" || !tel.DriverHealth(meter).TelemetryLive() {
			return [3]float64{}, time.Time{}, false
		}
		r := tel.Get(meter, telemetry.DerMeter)
		if r == nil {
			return [3]float64{}, time.Time{}, false
		}
		var d struct {
			L1 *float64 `json:"l1_w"`
			L2 *float64 `json:"l2_w"`
			L3 *float64 `json:"l3_w"`
		}
		if json.Unmarshal(r.Data, &d) != nil || d.L1 == nil || d.L2 == nil || d.L3 == nil {
			return [3]float64{}, time.Time{}, false
		}
		m := tel.ForecastMeasurementNow(meter, opts)
		if !m.Valid || math.Abs(m.EVW)+math.Abs(m.V2XW) >= evPhaseMaxW {
			return [3]float64{}, time.Time{}, false
		}
		sum := *d.L1 + *d.L2 + *d.L3
		if math.Abs(sum-m.GridW) > max(150, 0.05*math.Abs(m.GridW)) {
			return [3]float64{}, time.Time{}, false
		}
		other := (m.GridW - m.HouseholdW) / 3
		return [3]float64{*d.L1 - other, *d.L2 - other, *d.L3 - other}, r.UpdatedAt, true
	}
}

// startConsumerInputs makes the one hub every part of the load reports to:
// configured drivers through the tracker, the local API and Home Assistant.
// The reported parts are kept in the box's config store.
func startConsumerInputs(ctx context.Context, tel *telemetry.Store, cfg *config.Config, persist consumers.Persister, site func() (string, telemetry.ForecastOptions)) (*consumers.Hub, *consumers.Tracker) {
	hub := consumers.NewHub(persist)
	hub.SetSitePhases(cfg.Fuse.Phases)
	tracker := consumers.NewTracker(hub, consumerReading(tel), householdPhases(tel, site))
	tracker.SetMeters(cfg.ConsumerMeters())
	go tracker.Run(ctx, consumerSampleEvery)
	return hub, tracker
}

// withConsumerAnnouncements lets Home Assistant report a part of the load,
// on the same path as PUT /api/consumers/{name}.
func withConsumerAnnouncements(cb ha.CommandCallbacks, hub *consumers.Hub) ha.CommandCallbacks {
	if hub != nil {
		cb.AnnounceConsumer = func(name string, payload []byte, stored bool) error {
			return hub.ReportJSON(name, payload, stored, time.Now())
		}
	}
	return cb
}
