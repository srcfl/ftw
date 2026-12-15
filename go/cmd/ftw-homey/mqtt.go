//go:build !ftw_modbus_only

package main

import (
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	mqttcli "github.com/srcfl/ftw/go/internal/mqtt"
)

// useMQTT lets drivers with an mqtt block connect to their broker. A build
// with ftw_modbus_only has no MQTT client (mqtt_lean.go).
func useMQTT(reg *drivers.Registry) {
	reg.MQTTFactory = func(name string, c *config.MQTTConfig) (drivers.MQTTCap, error) {
		return mqttcli.DialWithOptions(c.Host, c.Port, c.Username, c.Password, "ftw-"+name, c.AllowUnverifiedLocal)
	}
}
