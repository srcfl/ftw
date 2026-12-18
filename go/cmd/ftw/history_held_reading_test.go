package main

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A driver whose last poll failed shows an earlier reading until the age
// limit. History takes that source as unknown, so the hold rules bound it:
// PV keeps only the inverters that still read, the battery holds within its
// budget, instead of counting energy the device never made.
func TestHistoryTakesAHeldReadingAsUnknown(t *testing.T) {
	w := func(v float64) *float64 { return &v }
	reading := telemetry.ForecastReading{
		At:       time.Now(),
		Known:    map[telemetry.DerType]bool{telemetry.DerMeter: true, telemetry.DerPV: true, telemetry.DerBattery: true, telemetry.DerEV: true, telemetry.DerV2X: true},
		GridW:    500,
		PVW:      -1500,
		BatteryW: 2000,
		Sources: map[string]telemetry.ForecastSource{
			"grid":    {Flow: telemetry.ForecastFlow{Driver: "grid", DerType: telemetry.DerMeter}, PowerW: w(500)},
			"sma":     {Flow: telemetry.ForecastFlow{Driver: "sma", DerType: telemetry.DerPV}, PowerW: w(-500)},
			"growatt": {Flow: telemetry.ForecastFlow{Driver: "growatt", DerType: telemetry.DerPV}, PowerW: w(-1000), Held: true},
			"hybrid":  {Flow: telemetry.ForecastFlow{Driver: "hybrid", DerType: telemetry.DerBattery}, PowerW: w(2000), Held: true},
		},
	}
	p := historySources(reading)
	if p.Missing&state.MissingPV == 0 || p.PVW != -500 {
		t.Fatalf("held inverter: PV %v W, missing %v; want the other inverter's -500 W, PV missing", p.PVW, p.Missing)
	}
	if p.Missing&state.MissingBattery == 0 || p.BatteryW != 0 {
		t.Fatalf("held battery: %v W, missing %v; want unknown", p.BatteryW, p.Missing)
	}
	if p.Missing&state.MissingGrid != 0 || p.GridW != 500 {
		t.Fatalf("the meter that read is %v W, missing %v", p.GridW, p.Missing)
	}
}
