package config

import (
	"strings"
	"testing"
)

// A home whose only readable device is its inverter is set up while it only
// measures. Leaving measurement mode still asks for the meter.
func TestAHomeWithoutAMeterOnlyMeasures(t *testing.T) {
	solar := func() *Config {
		cfg := NewSetup()
		cfg.Drivers = []Driver{{Name: "solar", Lua: "drivers/x.lua",
			Capabilities: Capabilities{Modbus: &ModbusConfig{Host: "10.0.0.1", Port: 502, UnitID: 1}}}}
		return cfg
	}
	if err := solar().Validate(); err != nil {
		t.Errorf("measuring only: %v", err)
	}

	cfg := solar()
	cfg.Setup.MeasurementOnly = false
	cfg.Setup.ConnectionConfirmed, cfg.Setup.EquipmentReviewed = true, true
	cfg.Fuse = Fuse{MaxAmps: 20, Phases: 3, Voltage: 230}
	cfg.Setup.ConnectionDigest, cfg.Setup.MeterIdentity = cfg.SetupConnectionDigest(), "meter"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "live site meter") {
		t.Errorf("control without a meter: %v", err)
	}

	cfg = solar()
	cfg.Setup = nil
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "is_site_meter") {
		t.Errorf("an installation without a setup section: %v", err)
	}
}
