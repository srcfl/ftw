//go:build ftw_modbus_only

package main

import (
	"errors"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
)

// useMQTT: a Modbus-only build has no MQTT client (paho brings net/http and
// crypto/tls), so a driver with an mqtt block is refused with this reason.
func useMQTT(reg *drivers.Registry) {
	reg.MQTTFactory = func(string, *config.MQTTConfig) (drivers.MQTTCap, error) {
		return nil, errors.New("mqtt: not available in this FTW build (Modbus only)")
	}
}
