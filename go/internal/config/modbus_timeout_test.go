package config

import (
	"strings"
	"testing"
)

func TestModbusTimeoutIsBounded(t *testing.T) {
	for _, tc := range []struct {
		seconds int
		ok      bool
	}{{0, true}, {15, true}, {MaxModbusTimeoutS, true}, {-1, false}, {MaxModbusTimeoutS + 1, false}} {
		cfg := &Config{Drivers: []Driver{{
			Name: "slow", Lua: "drivers/x.lua",
			Capabilities: Capabilities{Modbus: &ModbusConfig{Host: "10.0.0.1", Port: 502, UnitID: 1, TimeoutS: tc.seconds}},
		}}}
		err := cfg.Validate()
		refused := err != nil && strings.Contains(err.Error(), "timeout_s")
		if refused == tc.ok {
			t.Errorf("timeout_s %d: err %v, want accepted %v", tc.seconds, err, tc.ok)
		}
	}
}
