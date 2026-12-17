package drivers

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
)

func TestAChangedModbusTimeoutRestartsTheDriver(t *testing.T) {
	mk := func(s int) config.Driver {
		return config.Driver{Name: "lk", Lua: "x.lua", Capabilities: config.Capabilities{
			Modbus: &config.ModbusConfig{Host: "10.0.0.1", Port: 502, UnitID: 1, TimeoutS: s}}}
	}
	if sameDriverConfig(mk(0), mk(15)) {
		t.Fatal("a new timeout would not reach the running driver")
	}
	if !sameDriverConfig(mk(15), mk(15)) {
		t.Fatal("an unchanged timeout restarts the driver")
	}
}
