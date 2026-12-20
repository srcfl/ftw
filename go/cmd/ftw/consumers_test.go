package main

import (
	"strconv"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/ha"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A Shelly on the sauna reports a meter reading; a heat pump driver reports
// hp_power_w. Both reach the consumers path while their driver reports, and
// neither once the watchdog takes it offline.
func TestConsumerReadingFromDrivers(t *testing.T) {
	tel := telemetry.NewStore()
	tel.Update("bastu", telemetry.DerMeter, 6000, nil, nil)
	tel.DriverHealthMut("bastu").RecordSuccess()
	tel.EmitMetric("nibe", "hp_power_w", 2400, "W", "", "")
	tel.DriverHealthMut("nibe").RecordSuccess()
	read := consumerReading(tel)

	if w, at, ok := read("bastu", ""); !ok || w != 6000 || time.Since(at) > time.Minute {
		t.Fatalf("sauna = %v %v %v", w, at, ok)
	}
	if w, _, ok := read("nibe", "hp_power_w"); !ok || w != 2400 {
		t.Fatalf("heat pump = %v %v", w, ok)
	}
	if _, _, ok := read("nibe", "no_such_metric"); ok {
		t.Fatal("a metric the driver never sent reads")
	}
	tel.DriverHealthMut("bastu").SetOffline()
	tel.DriverHealthMut("nibe").SetOffline()
	if _, _, ok := read("bastu", ""); ok {
		t.Fatal("an offline sauna meter still reads")
	}
	if _, _, ok := read("nibe", "hp_power_w"); ok {
		t.Fatal("an offline heat pump still reads")
	}
	if _, _, ok := read("gone", "hp_power_w"); ok {
		t.Fatal("a driver with no health reads")
	}
}

func TestHomeAssistantAnnouncesConsumers(t *testing.T) {
	store := consumers.NewStore()
	cb := withConsumerAnnouncements(ha.CommandCallbacks{}, store)
	until := time.Now().Add(time.Hour).UnixMilli()
	if err := cb.AnnounceConsumer("nibe", []byte(`{"kind":"heat_pump","running":true,"power_w":2800,"until_ms":`+
		strconv.FormatInt(until, 10)+`}`)); err != nil {
		t.Fatal(err)
	}
	if got := store.Reports(time.Now()); len(got) != 1 || got[0].Kind != consumers.KindHeatPump {
		t.Fatalf("reports = %+v", got)
	}
	if withConsumerAnnouncements(ha.CommandCallbacks{}, nil).AnnounceConsumer != nil {
		t.Fatal("a callback without a store")
	}
}
