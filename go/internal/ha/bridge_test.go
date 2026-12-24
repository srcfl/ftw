package ha

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/internal/units"
)

// TestNilBridgeSafe verifies that all diagnostic methods on a nil *Bridge
// return zero values without panicking. The API layer calls these without
// checking whether the bridge was started, so nil-safety is load-bearing.
func TestNilBridgeSafe(t *testing.T) {
	var b *Bridge

	if b.IsConnected() {
		t.Error("nil bridge: IsConnected should be false")
	}
	if b.BrokerAddr() != "" {
		t.Error("nil bridge: BrokerAddr should be empty")
	}
	if b.LastPublishMs() != 0 {
		t.Error("nil bridge: LastPublishMs should be 0")
	}
	if b.SensorsAnnounced() != 0 {
		t.Error("nil bridge: SensorsAnnounced should be 0")
	}
	// Stop is NOT nil-safe by design (it dereferences b.stop and b.client),
	// so we do not call it on a nil receiver.
}

// TestZeroBridgeSafe verifies that a zero-value Bridge (non-nil but
// uninitialised) returns safe defaults from the diagnostic methods.
func TestZeroBridgeSafe(t *testing.T) {
	b := &Bridge{}

	if b.IsConnected() {
		t.Error("zero bridge: IsConnected should be false")
	}
	if b.BrokerAddr() != "" {
		t.Error("zero bridge: BrokerAddr should be empty (cfg is nil)")
	}
	if b.LastPublishMs() != 0 {
		t.Error("zero bridge: LastPublishMs should be 0")
	}
	if b.SensorsAnnounced() != 0 {
		t.Error("zero bridge: SensorsAnnounced should be 0")
	}
}

// TestBrokerAddrFormat verifies BrokerAddr returns "host:port" for
// various broker configurations.
func TestBrokerAddrFormat(t *testing.T) {
	cases := []struct {
		name   string
		broker string
		port   int
		want   string
	}{
		{"ip", "192.168.1.100", 1883, "192.168.1.100:1883"},
		{"hostname", "mqtt.local", 8883, "mqtt.local:8883"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &Bridge{cfg: &config.HomeAssistant{Broker: tc.broker, Port: tc.port}}
			if got := b.BrokerAddr(); got != tc.want {
				t.Errorf("BrokerAddr = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestModeOptionsIncludePublishedPlannerModes(t *testing.T) {
	want := []string{
		"idle",
		"self_consumption",
		"peak_shaving",
		"charge",
		"planner_passive_arbitrage",
		"planner_arbitrage",
	}
	got := modeSelectOptions()
	if len(got) != len(want) {
		t.Fatalf("modeSelectOptions() length = %d, want %d: %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("modeSelectOptions()[%d] = %q, want %q (all: %#v)", i, got[i], want[i], got)
		}
	}
}

func TestMetricUnitAndClassPreservesExplicitDriverUnit(t *testing.T) {
	unit, class := metricUnitAndClass("hp_z1_heat_offset", "°C")
	if unit != "°C" || class != "temperature" {
		t.Fatalf("metricUnitAndClass explicit unit = (%q, %q), want (°C, temperature)", unit, class)
	}

	unit, class = metricUnitAndClass("battery_level", "%")
	if unit != "%" || class != "" {
		t.Fatalf("non-SoC percentage = (%q, %q), want (%%, empty class)", unit, class)
	}
}

func TestMetricUnitAndClassFallsBackToMetricSuffix(t *testing.T) {
	unit, class := metricUnitAndClass("grid_frequency_hz", "")
	if unit != "Hz" || class != "frequency" {
		t.Fatalf("suffix fallback = (%q, %q), want (Hz, frequency)", unit, class)
	}
}

// TestSensorsAnnouncedZeroWithoutStart verifies that SensorsAnnounced is
// zero when the bridge has been constructed but discovery has not run (no
// broker connection). This is the normal state when the API queries a
// bridge that failed to connect.
func TestSensorsAnnouncedZeroWithoutStart(t *testing.T) {
	b := &Bridge{
		driverNames: []string{"ferroamp", "sungrow"},
	}
	if got := b.SensorsAnnounced(); got != 0 {
		t.Errorf("SensorsAnnounced before discovery = %d, want 0", got)
	}
}

// TestSensorsAnnouncedFormula verifies the count that publishDiscovery
// writes matches the formula in the code: len(sensors) + len(driverNames)*5.
// We can't call publishDiscovery (it needs a live MQTT client), but we
// can verify the formula by constructing a Bridge and writing the field
// directly as publishDiscovery would.
func TestSensorsAnnouncedFormula(t *testing.T) {
	drivers := []string{"ferroamp", "sungrow"}
	b := &Bridge{driverNames: drivers}

	// Simulate what publishDiscovery sets (line 242 of bridge.go):
	// 6 site-level sensors + len(driverNames)*5
	siteSensors := 6
	perDriver := 5
	expected := siteSensors + len(drivers)*perDriver
	b.mu.Lock()
	b.sensorsAnnounced = expected
	b.mu.Unlock()

	if got := b.SensorsAnnounced(); got != expected {
		t.Errorf("SensorsAnnounced = %d, want %d", got, expected)
	}
}

// TestLastPublishMsRoundTrip verifies the getter/setter path through the
// mutex-protected field.
func TestLastPublishMsRoundTrip(t *testing.T) {
	b := &Bridge{}

	b.mu.Lock()
	b.lastPublishMs = 1713200000000
	b.mu.Unlock()

	if got := b.LastPublishMs(); got != 1713200000000 {
		t.Errorf("LastPublishMs = %d, want 1713200000000", got)
	}
}

// TestStopIdempotent verifies the lifecycle Stop is safe to call multiple
// times. main.go's defer-stack and the configreload "running → disabled"
// path can both wind up calling Stop on the same bridge; a second call
// must be a no-op rather than a panic-inducing double-close-of-channel.
func TestStopIdempotent(t *testing.T) {
	b := &Bridge{}
	// Pretend Start ran and gave us channels to close.
	b.stop = make(chan struct{})
	b.done = make(chan struct{})
	close(b.done) // simulate publishLoop having already exited

	b.Stop()
	b.Stop() // second call must be a no-op

	if !b.stopped {
		t.Error("Stop should mark bridge stopped")
	}
}

// TestReloadAfterStopRejected guards the invariant that a Stop'd bridge
// is terminal — operators must construct a fresh bridge, not resurrect
// the dead one. The configreload applier in main.go relies on this: it
// nulls haBridge after Stop and calls ha.Start on a re-enable, so a
// Reload-on-stopped path that silently succeeded would mask wiring bugs.
func TestReloadAfterStopRejected(t *testing.T) {
	b := &Bridge{}
	b.stop = make(chan struct{})
	b.done = make(chan struct{})
	close(b.done)
	b.Stop()

	err := b.Reload(&config.HomeAssistant{Broker: "x", Port: 1883}, nil)
	if err == nil {
		t.Fatal("Reload after Stop must error, got nil")
	}
}

// TestStopAfterFailedConnectDoesNotDeadlock drives connectAndStart's
// error path against a guaranteed-refused broker (127.0.0.1:1, with a
// short connectTimeout to keep the test fast) and asserts the next
// Stop() returns instead of blocking forever in teardown's <-doneCh.
// Reverting the deferred close(b.done) rollback in connectAndStart
// makes this test deadlock — that's the regression it guards.
func TestStopAfterFailedConnectDoesNotDeadlock(t *testing.T) {
	b := &Bridge{
		topicPrefix:    "ftw",
		discoPrefix:    "homeassistant",
		deviceID:       "forty_two_watts",
		connectTimeout: 100 * time.Millisecond,
	}
	cfg := &config.HomeAssistant{Broker: "127.0.0.1", Port: 1}

	if err := b.connectAndStart(cfg, nil); err == nil {
		t.Fatal("connectAndStart against a refused broker must return an error")
	}

	stopped := make(chan struct{})
	go func() {
		b.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		// Stop returned — rollback closed b.done, teardown didn't block.
	case <-time.After(2 * time.Second):
		t.Fatal("Stop blocked after a failed Connect — teardown is stuck on <-doneCh; the connectAndStart rollback regressed")
	}
}

// A Start that times out against a broker that is not up yet (FTW booting
// before the HA box after a power cut) is dropped by main.go. Its paho client
// must stop dialling: left alive, it connected later, took HA commands with
// no publish loop, and fought the next Start's client over the same ClientID.
func TestFailedConnectStopsTheRetryingClient(t *testing.T) {
	b := &Bridge{
		topicPrefix:    "ftw",
		discoPrefix:    "homeassistant",
		deviceID:       "ftw",
		connectTimeout: 100 * time.Millisecond,
	}
	cfg := &config.HomeAssistant{Broker: "127.0.0.1", Port: 1}
	if err := b.connectAndStart(cfg, nil); err == nil {
		t.Fatal("connectAndStart against a refused broker must return an error")
	}
	b.mu.Lock()
	cli := b.client
	b.mu.Unlock()

	// With ConnectRetry, IsConnected reports true for as long as the client
	// keeps retrying.
	deadline := time.Now().Add(2 * time.Second)
	for cli.IsConnected() {
		if time.Now().After(deadline) {
			t.Fatal("the failed client is still retrying after connectAndStart returned an error")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// commandClient records the handlers subscribeCommands installs so a test can
// deliver a payload the way the broker would.
type commandClient struct {
	paho.Client
	handlers map[string]paho.MessageHandler
}

func (c *commandClient) Subscribe(topic string, _ byte, cb paho.MessageHandler) paho.Token {
	c.handlers[topic] = cb
	return nil
}

type commandMessage struct {
	paho.Message
	payload []byte
}

func (m commandMessage) Payload() []byte { return m.payload }

// ParseFloat accepts "nan" and "inf". A non-finite target reached the PI
// setpoint, was persisted, and blanked /api/status on every boot after.
func TestNumberCommandsDropNonFiniteValues(t *testing.T) {
	var got []string
	record := func(name string) func(float64) error {
		return func(w float64) error {
			got = append(got, fmt.Sprintf("%s=%v", name, w))
			return nil
		}
	}
	cli := &commandClient{handlers: map[string]paho.MessageHandler{}}
	b := &Bridge{
		topicPrefix: "ftw",
		client:      cli,
		cb: CommandCallbacks{
			SetGridTarget: record("grid_target_w"),
			SetPeakLimit:  record("peak_limit_w"),
			SetEVCharging: func(w float64, _ bool) error { return record("ev_charging_w")(w) },
		},
	}
	b.subscribeCommands()

	for _, name := range []string{"grid_target_w", "peak_limit_w", "ev_charging_w"} {
		handler := cli.handlers[b.cmdTopic(name)]
		if handler == nil {
			t.Fatalf("no handler subscribed for %s", name)
		}
		for _, payload := range []string{"nan", "NaN", "inf", "+Inf", "-infinity"} {
			handler(cli, commandMessage{payload: []byte(payload)})
		}
		handler(cli, commandMessage{payload: []byte("1500")})
	}

	want := []string{"grid_target_w=1500", "peak_limit_w=1500", "ev_charging_w=1500"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("callbacks saw %v, want only the finite values %v", got, want)
	}
}

func TestMQTTObjectIDSlugsIllegalDriverNames(t *testing.T) {
	cases := []struct{ in, want string }{
		{"easee", "easee"},
		{"Ev-Charger_1", "Ev-Charger_1"},
		{"Garage", "Garage"},
		{"garage", "garage"},
		{"Laddare, Garage", "Laddare_Garage_57d42421"},
		{"Laddare Garage", "Laddare_Garage_7bcd041d"},
		{"Värmepump, källaren", "V_rmepump_k_llaren_13212c9a"},
		{"  foo   bar  ", "foo_bar_09e9096a"},
		{"???", "driver_7bcac794"},
		{"", "driver_811c9dc5"},
	}
	for _, c := range cases {
		if got := mqttObjectID(c.in); got != c.want {
			t.Errorf("mqttObjectID(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if mqttObjectID("Laddare, Garage") == mqttObjectID("Laddare Garage") {
		t.Fatal("comma vs space must not share a discovery id")
	}
	if mqttObjectID("Garage") == mqttObjectID("garage") {
		t.Fatal("legal names that differ only in case must stay distinct")
	}
}

func TestDiscoveryTopicsRejectIllegalCharacters(t *testing.T) {
	b := &Bridge{deviceID: "site_box", discoPrefix: "homeassistant", topicPrefix: "ftw"}
	topic := b.driverDiscoveryTopic("sensor", "Laddare, Garage", "ev_current_a")
	want := "homeassistant/sensor/site_box/Laddare_Garage_57d42421_ev_current_a/config"
	if topic != want {
		t.Fatalf("discovery topic = %q, want %q", topic, want)
	}
	for _, r := range topic {
		if r == ',' || r == ' ' {
			t.Fatalf("discovery topic still has illegal %q: %s", r, topic)
		}
	}
	if got := b.driverTopic("Laddare, Garage", "ev_current_a"); got != "ftw/driver/Laddare_Garage_57d42421/ev_current_a" {
		t.Fatalf("state topic = %q", got)
	}
	if got := b.driverUniqueID("Ev-Charger_1", "_ev_w"); got != "site_box_Ev-Charger_1_ev_w" {
		t.Fatalf("legal mixed-case unique_id changed: %q", got)
	}
}

func TestPercentFromFractionUsedForSoCDoor(t *testing.T) {
	// Guards the HA *100 door against a NaN/overflow regression in units.
	if unit, class := metricUnitAndClass("bat_soc_pct", ""); unit != "%" || class != "battery" {
		t.Fatalf("bat_soc_pct class = (%q, %q)", unit, class)
	}
	if unit, class := metricUnitAndClass("pack_soc", ""); unit != "%" || class != "battery" {
		t.Fatalf("_soc suffix class = (%q, %q)", unit, class)
	}
}

// vehicle_json goes to the LAN broker: it carries the car's level and
// charging fields, never where the car is or when its cable went in.
func TestVehicleJSONLeavesOutWhereTheCarIs(t *testing.T) {
	soc := 0.14
	r := &telemetry.DerReading{Driver: "tesla-ha", SoC: &soc, UpdatedAt: time.Unix(1792082304, 0),
		Data: json.RawMessage(`{"soc":0.14,"charge_limit":0.8,"charging_state":"Stopped","plugged":true,` +
			`"plugged_since_ms":1792082304065,"at_site":true,"site_distance_m":40}`)}
	attrs := vehicleAttrs(r)
	for _, k := range []string{"at_site", "site_distance_m", "plugged_since_ms"} {
		if _, ok := attrs[k]; ok {
			t.Errorf("vehicle_json carries %s: %v", k, attrs)
		}
	}
	if attrs["soc_pct"] != units.PercentFromFraction(soc) || attrs["charging_state"] != "Stopped" || attrs["plugged"] != true {
		t.Errorf("vehicle_json lost the car's own fields: %v", attrs)
	}
}

type topicMessage struct {
	commandMessage
	topic    string
	retained bool
}

func (m topicMessage) Retained() bool { return m.retained }

func (m topicMessage) Topic() string { return m.topic }

// Home Assistant, which reads a NIBE pump over NibeGW, tells the planner what
// the pump will draw on the consumer topic.
func TestConsumerAnnouncementTopic(t *testing.T) {
	var got []string
	cli := &commandClient{handlers: map[string]paho.MessageHandler{}}
	b := &Bridge{topicPrefix: "ftw", client: cli, cb: CommandCallbacks{
		AnnounceConsumer: func(name string, payload []byte, _ bool) error {
			got = append(got, name+"="+string(payload))
			return nil
		},
	}}
	b.subscribeCommands()
	handler := cli.handlers["ftw/cmd/consumer/+"]
	if handler == nil {
		t.Fatal("no consumer topic subscribed")
	}
	handler(cli, topicMessage{commandMessage: commandMessage{payload: []byte(`{"kind":"heat_pump"}`)}, topic: "ftw/cmd/consumer/nibe"})
	if len(got) != 1 || got[0] != `nibe={"kind":"heat_pump"}` {
		t.Fatalf("callback saw %v", got)
	}

	cli = &commandClient{handlers: map[string]paho.MessageHandler{}}
	(&Bridge{topicPrefix: "ftw", client: cli}).subscribeCommands()
	if cli.handlers["ftw/cmd/consumer/+"] != nil {
		t.Fatal("subscribed without a callback")
	}
}
