package driverlab

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == HardwareArgument {
		if err := RunHardwareWorker(os.Stdin, os.Stdout); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func requireWorker(t *testing.T) {
	t.Helper()
	if !workerSupported {
		t.Skip("requires Linux child limits")
	}
}

func TestHardwareRunsWholeDriverWithLiveReadCallback(t *testing.T) {
	requireWorker(t)
	cases := []struct {
		protocol string
		topic    string
		source   string
		read     func(context.Context, DeviceRead) DeviceAnswer
	}{
		{
			protocol: "modbus",
			source: `
function driver_init()
  local ok, err = host.modbus_write(4000, 100)
  host.log("info", "write refused: " .. tostring(err ~= nil))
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
		{
			protocol: "mqtt",
			topic:    "charger/garage/state",
			source: `
function driver_init(config)
  assert(host.mqtt_subscribe("charger/+/state") == nil)
  assert(#host.mqtt_messages() == 0)
  assert(host.mqtt_publish("charger/garage/set", "start") ~= nil)
end
function driver_poll()
  for _, m in ipairs(host.mqtt_messages()) do
    host.emit_metric("reading_w", host.json_decode(m.payload).power, "W")
  end
end
`,
			read: func(_ context.Context, r DeviceRead) DeviceAnswer {
				if r.Topic != "charger/garage/state" {
					t.Errorf("unexpected MQTT read: %+v", r)
					return DeviceAnswer{Failed: true}
				}
				return DeviceAnswer{Body: []byte(`{"power":731}`)}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			got, err := Hardware(context.Background(), HardwareInput{
				Source: tc.source, Protocol: tc.protocol, Topic: tc.topic, HTTPHosts: []string{"device.test"},
			}, tc.read)
			if err != nil || got.Problem != "" || got.Reads != 1 || got.LastReadMS == 0 || len(got.Metrics) != 1 ||
				got.Metrics[0].Name != "reading_w" || got.Metrics[0].Value != 731 {
				t.Fatalf("hardware evidence: %+v, %v", got, err)
			}
		})
	}
}

func TestHardwareReportsLuaErrorsAndLogs(t *testing.T) {
	requireWorker(t)
	source := `function driver_init()
  host.log("info", "init ran")
end
function driver_poll()
  local r = host.modbus_read(1, 1, "holding")
  host.log("warn", "value " .. tostring(r[1]))
  error("register out of range")
end
`
	got, err := Hardware(context.Background(), HardwareInput{Source: source, Protocol: "modbus"},
		func(context.Context, DeviceRead) DeviceAnswer { return DeviceAnswer{Registers: []uint16{9}} })
	if err != nil || got.Problem != "poll" || got.Line != 7 || !strings.Contains(got.Error, "register out of range") ||
		strings.Contains(got.Error, "stack traceback") || got.Reads != 1 {
		t.Fatalf("lua failure: %+v, %v", got, err)
	}
	if len(got.Logs) != 2 || got.Logs[0] != (LogLine{Level: "info", Message: "init ran"}) ||
		got.Logs[1] != (LogLine{Level: "warn", Message: "value 9"}) {
		t.Fatalf("logs: %+v", got.Logs)
	}

	noisy := `function driver_init() host.log("info", "loaded") end
function driver_poll()
  for i = 1, 79 do host.log("info", string.rep("x", 300) .. i) end
  error("stop")
end`
	got, err = Hardware(context.Background(), HardwareInput{Source: noisy, Protocol: "modbus"},
		func(context.Context, DeviceRead) DeviceAnswer { return DeviceAnswer{Failed: true} })
	if err != nil || len(got.Logs) != MaxLogLines || got.Omitted != 30 || got.Logs[0].Message != "loaded" ||
		len(got.Logs[1].Message) != MaxLogBytes || got.Problem != "poll" {
		t.Fatalf("log limits: %d lines, %d omitted, %+v, %v", len(got.Logs), got.Omitted, got.Problem, err)
	}

	got, err = Hardware(context.Background(), HardwareInput{Source: "-- one\nfunction driver_init(! end", Protocol: "modbus"},
		func(context.Context, DeviceRead) DeviceAnswer { return DeviceAnswer{Failed: true} })
	if err != nil || got.Problem != "load" || got.Line != 2 {
		t.Fatalf("syntax error: %+v, %v", got, err)
	}
}

func TestHardwareDoesNotPassWithoutARealRead(t *testing.T) {
	requireWorker(t)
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

func TestHardwareEndsAHungRead(t *testing.T) {
	requireWorker(t)
	release := make(chan struct{})
	defer close(release)
	started := time.Now()
	_, err := Hardware(context.Background(), HardwareInput{
		Source: `function driver_poll() host.modbus_read(1, 1, "holding") end`, Protocol: "modbus",
	}, func(context.Context, DeviceRead) DeviceAnswer {
		<-release // ignores its context, as a blocked Modbus read does
		return DeviceAnswer{Failed: true}
	})
	if !errors.Is(err, ErrReadTimeout) || time.Since(started) > DeviceReadTimeout+5*time.Second {
		t.Fatalf("hung read: %v after %s", err, time.Since(started))
	}
}

func TestMemoryLimitTerminatesOnlyWorker(t *testing.T) {
	requireWorker(t)
	read := func(context.Context, DeviceRead) DeviceAnswer { return DeviceAnswer{Registers: []uint16{5}} }
	if _, err := Hardware(context.Background(), HardwareInput{
		Source: `local large = string.rep("x", 256 * 1024 * 1024)`, Protocol: "modbus",
	}, read); err == nil {
		t.Fatal("an oversized worker allocation did not hit the process memory limit")
	}
	got, err := Hardware(context.Background(), HardwareInput{
		Source: `function driver_poll() host.emit_metric("v", host.modbus_read(1, 1, "holding")[1], "W") end`, Protocol: "modbus",
	}, read)
	if err != nil || got.Problem != "" || got.Metrics[0].Value != 5 {
		t.Fatalf("worker after the limit: %+v, %v", got, err)
	}
}

func TestInputsAreCheckedBeforeStartingWorker(t *testing.T) {
	for _, in := range []HardwareInput{
		{Source: strings.Repeat("a", MaxSourceBytes+1), Protocol: "modbus"},
		{Source: "x", Protocol: "serial"},
		{Source: "x", Protocol: "mqtt", Topic: "ftw/#"},
		{Source: "x", Protocol: "mqtt", Topic: "$SYS/broker"},
		{Source: "x", Protocol: "modbus", Topic: "ftw/state"},
	} {
		if err := in.validate(); err == nil {
			t.Fatalf("invalid input passed validation: %+v", in.Protocol)
		}
	}
}

func TestTopicFilters(t *testing.T) {
	for _, tc := range []struct {
		filter string
		match  bool
	}{
		{"a/b/c", true}, {"a/+/c", true}, {"a/#", true}, {"#", true}, {"a/b", false}, {"a/+", false}, {"a/b/c/d", false}, {"a/#/c", false},
	} {
		if got := topicMatches(tc.filter, "a/b/c"); got != tc.match {
			t.Errorf("%s: got %t", tc.filter, got)
		}
	}
}
