package drivers

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
)

// A corrected logger serial number must reconnect the driver.
func TestAChangedSolarmanSerialRestartsTheDriver(t *testing.T) {
	with := func(serial uint32) config.Driver {
		return config.Driver{Name: "balcony", Lua: "drivers/deye_micro.lua", Capabilities: config.Capabilities{
			Modbus: &config.ModbusConfig{Host: "192.0.2.5", Port: 8899, UnitID: 1, SolarmanSerial: serial}}}
	}
	if !sameDriverConfig(with(1), with(1)) {
		t.Error("the same settings differ")
	}
	if sameDriverConfig(with(1), with(2)) {
		t.Error("another serial number went unseen")
	}
}
