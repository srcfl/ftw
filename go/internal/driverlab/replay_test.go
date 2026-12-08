package driverlab

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == ReplayArgument {
		if err := RunWorker(os.Stdin, os.Stdout); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	if len(os.Args) == 2 && os.Args[1] == HardwareArgument {
		if err := RunHardwareWorker(os.Stdin, os.Stdout); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const sampleTopic = "ftw/charger/test/state"

const sampleDriver = `
function driver_init(config)
  assert(os == nil and io == nil and package == nil and debug == nil)
  assert(loadfile == nil and dofile == nil and print == nil)
  assert(host.http_get == nil and host.tcp_open == nil and host.serial_read == nil)
  assert(host.mqtt_subscribe(config.state_topic) == nil)
  assert(#host.mqtt_messages() == 0)
end
function driver_poll()
  local messages = host.mqtt_messages()
  assert(#messages == 1 and messages[1].topic == "ftw/charger/test/state")
  local sample = host.json_decode(messages[1].payload)
  assert(#host.mqtt_messages() == 0)
  host.emit("ev", {w=sample.power, connected=sample.connected, charging=sample.charging, private=sample.private})
end
`

func samplePayload() []byte {
	return []byte(`{"power":420,"connected":true,"charging":false,"private":"only-in-sample"}`)
}

func checkSampleReading(t *testing.T, result ReplayResult) {
	t.Helper()
	r := result.Reading
	if result.Problem != "" || !result.SampleConsumed || r == nil || r.Kind != "ev" || r.PowerW != 420 ||
		r.Connected == nil || !*r.Connected || r.Charging == nil || *r.Charging {
		t.Fatalf("unexpected replay result: %+v reading: %+v", result, r)
	}
	body, err := json.Marshal(result)
	if err != nil || strings.Contains(string(body), "only-in-sample") || strings.Contains(string(body), "private") {
		t.Fatalf("replay returned fields outside the allowlist: %s (%v)", body, err)
	}
}

func TestLuaReplaysOneSelectedMessage(t *testing.T) {
	r := request{Source: sampleDriver, Topic: sampleTopic, Payload: samplePayload()}
	checkSampleReading(t, replayLua(t.Context(), r, time.Now()))
}

func TestLuaRefusesUnverifiedOrInvalidOutput(t *testing.T) {
	const subscribe = `function driver_init(config) host.mqtt_subscribe(config.state_topic) end
`
	for _, tc := range []struct {
		name, script, problem string
		consumed              bool
	}{
		{"emit_without_message", subscribe + `function driver_poll() host.emit("ev", {w=99}) end`, "emit_before_sample", false},
		{"writes_during_init", `function driver_init() host.mqtt_publish("commands", "start") end
function driver_poll() end`, "write_not_allowed", false},
		{"writes_after_read", subscribe + `function driver_poll()
  host.mqtt_messages()
  host.mqtt_pub("commands", "start")
  host.emit("meter", {w=99})
end`, "write_not_allowed", true},
		{"wrong_topic", `function driver_init() host.mqtt_subscribe("#") end
function driver_poll() host.mqtt_messages() end`, "topic_not_allowed", false},
		{"string_watts", subscribe + `function driver_poll() host.mqtt_messages(); host.emit("ev", {w="99"}) end`, "invalid_reading", true},
		{"infinite_watts", subscribe + `function driver_poll() host.mqtt_messages(); host.emit("meter", {w=math.huge}) end`, "invalid_reading", true},
		{"incorrect_flag_type", subscribe + `function driver_poll() host.mqtt_messages(); host.emit("ev", {w=99, charging=1}) end`, "invalid_reading", true},
		{"unexpected_kind", subscribe + `function driver_poll() host.mqtt_messages(); host.emit("private-value", {w=99}) end`, "invalid_reading", true},
		{"no_reading", subscribe + `function driver_poll() host.mqtt_messages() end`, "no_reading", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := request{Source: tc.script, Topic: sampleTopic, Payload: samplePayload()}
			out := replayLua(t.Context(), r, time.Now())
			if out.Problem != tc.problem || out.Reading != nil || out.SampleConsumed != tc.consumed {
				t.Fatalf("got %+v, want %s and consumed=%t", out, tc.problem, tc.consumed)
			}
		})
	}
}

func TestLuaReturnsOnlySourceLocation(t *testing.T) {
	for _, tc := range []struct {
		source, want string
		line         int
	}{
		{"-- line one\nfunction driver_init(! end", "syntax_error", 2},
		{"-- line one\nerror('private-runtime-error')", "runtime_error", 2},
	} {
		got := replayLua(t.Context(), request{Source: tc.source, Topic: sampleTopic}, time.Now())
		if got.Problem != tc.want || got.Line != tc.line {
			t.Fatalf("got %+v, want %s on line %d", got, tc.want, tc.line)
		}
	}
}

func TestLuaDeadlineIncludesTopLevel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	got := replayLua(ctx, request{Source: "while true do end", Topic: sampleTopic}, time.Now())
	if got.Problem != "timeout" || got.SampleConsumed || got.Reading != nil {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func TestReplaysInLinuxChild(t *testing.T) {
	if !workerSupported {
		t.Skip("the replay worker supports Linux")
	}
	result, err := Replay(t.Context(), sampleDriver, sampleTopic, samplePayload())
	if err != nil {
		t.Fatal(err)
	}
	checkSampleReading(t, result)
	result, err = Replay(t.Context(), "while true do end", sampleTopic, nil)
	if err != nil || result.Problem != "timeout" {
		t.Fatalf("top-level loop replay: %+v, %v", result, err)
	}
}

func TestMemoryLimitTerminatesOnlyWorker(t *testing.T) {
	if !workerSupported {
		t.Skip("the replay worker supports Linux")
	}
	if _, err := Replay(t.Context(), `local large = string.rep("x", 256 * 1024 * 1024)`, sampleTopic, nil); err == nil {
		t.Fatal("an oversized worker allocation did not hit the process memory limit")
	}
	result, err := Replay(t.Context(), sampleDriver, sampleTopic, samplePayload())
	if err != nil {
		t.Fatal(err)
	}
	checkSampleReading(t, result)
}

func TestLimitsBeforeStartingWorker(t *testing.T) {
	for _, r := range []request{
		{Source: strings.Repeat("a", MaxSourceBytes+1), Topic: sampleTopic},
		{Source: sampleDriver, Topic: sampleTopic, Payload: make([]byte, MaxSampleBytes+1)},
		{Source: sampleDriver, Topic: "ftw/#"},
	} {
		if err := r.validate(); err == nil {
			t.Fatal("invalid request passed validation")
		}
	}
}
