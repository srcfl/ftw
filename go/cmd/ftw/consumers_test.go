package main

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/ha"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A Shelly on the sauna reports a meter reading, with its phases when the
// driver emits them; a heat pump driver reports hp_power_w. Both reach the
// consumers path while their driver reports, and neither once the watchdog
// takes it offline.
func TestConsumerReadingFromDrivers(t *testing.T) {
	tel := telemetry.NewStore()
	tel.Update("bastu", telemetry.DerMeter, 6000, nil, nil)
	tel.DriverHealthMut("bastu").RecordSuccess()
	tel.EmitMetric("nibe", "hp_power_w", 2400, "W", "", "")
	tel.DriverHealthMut("nibe").RecordSuccess()
	read := consumerReading(tel)

	if r, ok := read("bastu", ""); !ok || r.W != 6000 || r.PhaseW != nil || time.Since(r.At) > time.Minute {
		t.Fatalf("sauna = %+v %v", r, ok)
	}
	for i, w := range []float64{6000, 0, 0} {
		tel.EmitMetric("bastu", consumerPhaseMetrics[i], w, "W", "", "")
	}
	if r, ok := read("bastu", ""); !ok || len(r.PhaseW) != 3 || r.PhaseW[0] != 6000 {
		t.Fatalf("sauna by phase = %+v %v", r, ok)
	}
	if r, ok := read("nibe", "hp_power_w"); !ok || r.W != 2400 {
		t.Fatalf("heat pump = %+v %v", r, ok)
	}
	if _, ok := read("nibe", "no_such_metric"); ok {
		t.Fatal("a metric the driver never sent reads")
	}
	tel.DriverHealthMut("bastu").SetOffline()
	tel.DriverHealthMut("nibe").SetOffline()
	if _, ok := read("bastu", ""); ok {
		t.Fatal("an offline sauna meter still reads")
	}
	if _, ok := read("nibe", "hp_power_w"); ok {
		t.Fatal("an offline heat pump still reads")
	}
	if _, ok := read("gone", "hp_power_w"); ok {
		t.Fatal("a driver with no health reads")
	}
}

func TestHomeAssistantReportsConsumers(t *testing.T) {
	hub := consumers.NewHub(nil)
	cb := withConsumerAnnouncements(ha.CommandCallbacks{}, hub)
	if err := cb.AnnounceConsumer("nibe", []byte(`{"kind":"heat_pump","power_w":2800}`)); err != nil {
		t.Fatal(err)
	}
	if got := hub.Statuses(time.Now()); len(got) != 1 || got[0].Kind != consumers.KindHeatPump || got[0].Live == nil {
		t.Fatalf("statuses = %+v", got)
	}
	if withConsumerAnnouncements(ha.CommandCallbacks{}, nil).AnnounceConsumer != nil {
		t.Fatal("a callback without a hub")
	}
}

// Making a Shelly a known part of the load must not reset the house load
// model: the consumer's driver is no part of the household balance the
// model learns from, so it stays out of the learning revision.
func TestAConsumerBlockKeepsTheHouseModel(t *testing.T) {
	catalog := []drivers.CatalogEntry{
		{Path: "drivers/meter.lua", Filename: "meter.lua", Capabilities: []string{"meter"}},
		{Path: "drivers/shelly.lua", Filename: "shelly.lua", Capabilities: []string{"meter"}},
	}
	revision := func(consumer *config.Consumer) string {
		cfg := &config.Config{Drivers: []config.Driver{
			{Name: "meter", Lua: "drivers/meter.lua", IsSiteMeter: true},
			{Name: "bastu", Lua: "drivers/shelly.lua", Consumer: consumer},
		}}
		v := forecastSite{Meter: cfg.SiteMeterDriver(), Timezone: "Europe/Stockholm", Options: forecastMeasurementOptions(cfg, catalog)}
		learning := forecastLearningDrivers(v.Meter, v.Options.ExpectedFlows, cfg.Drivers)
		rev, err := forecastRevisionOf(v, nil, learning, nil)
		if err != nil {
			t.Fatal(err)
		}
		return rev
	}
	if revision(nil) != revision(&config.Consumer{Kind: "sauna", Phases: []int{1}}) {
		t.Fatal("a consumer block changes the house model's learning revision")
	}
}
