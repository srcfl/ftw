package driverlab

import (
	"context"
	"testing"

	"github.com/srcfl/ftw/go/internal/drivers"
)

func TestHardwareRunsWholeDriverWithLiveReadCallback(t *testing.T) {
	if !workerSupported {
		t.Skip("requires Linux child limits")
	}
	cases := []struct {
		protocol string
		source   string
		read     func(context.Context, DeviceRead) DeviceAnswer
	}{
		{
			protocol: "modbus",
			source: `
function driver_init()
  local ok = host.modbus_write(4000, 100)
  assert(ok)
end
function driver_poll()
  local r = assert(host.modbus_read(123, 1, "holding"))
  host.emit_metric("reading_w", r[1], "W")
end
`,
			read: func(_ context.Context, r DeviceRead) DeviceAnswer {
				if r.Address != 123 || r.Count != 1 || r.Kind != drivers.ModbusHolding {
					t.Errorf("unexpected Modbus read: %+v", r)
					return DeviceAnswer{Failed: true}
				}
				return DeviceAnswer{Registers: []uint16{731}}
			},
		},
		{
			protocol: "http",
			source: `
function driver_init()
  local body = host.http_post("http://device.test/write", "{}")
  assert(body == nil)
end
function driver_poll()
  local body = assert(host.http_get("http://device.test/readings"))
  host.emit_metric("reading_w", host.json_decode(body).power, "W")
end
`,
			read: func(_ context.Context, r DeviceRead) DeviceAnswer {
				if r.URL != "http://device.test/readings" {
					t.Errorf("unexpected HTTP read: %+v", r)
					return DeviceAnswer{Failed: true}
				}
				return DeviceAnswer{Status: 200, Body: []byte(`{"power":731}`)}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			got, err := Hardware(context.Background(), HardwareInput{
				Source: tc.source, Protocol: tc.protocol, HTTPHosts: []string{"device.test"},
			}, tc.read)
			if err != nil || got.Problem != "" || got.Reads != 1 || len(got.Metrics) != 1 ||
				got.Metrics[0].Name != "reading_w" || got.Metrics[0].Value != 731 {
				t.Fatalf("hardware evidence: %+v, %v", got, err)
			}
		})
	}
}

func TestHardwareDoesNotPassWithoutARealRead(t *testing.T) {
	if !workerSupported {
		t.Skip("requires Linux child limits")
	}
	got, err := Hardware(context.Background(), HardwareInput{
		Source: `function driver_poll() host.emit_metric("power", 99, "W") end`, Protocol: "http",
	}, func(context.Context, DeviceRead) DeviceAnswer {
		t.Fatal("a driver without read calls reached the device")
		return DeviceAnswer{Failed: true}
	})
	if err != nil || got.Reads != 0 || got.Problem != "no_device_read" {
		t.Fatalf("hardware evidence: %+v, %v", got, err)
	}
}
