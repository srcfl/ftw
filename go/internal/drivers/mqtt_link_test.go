package drivers

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// linkMQTT is an MQTT cap whose broker link the test sets.
type linkMQTT struct {
	mockMQTT
	linkMu sync.Mutex
	link   MQTTLink
	fn     func(MQTTLink)
}

func (m *linkMQTT) WatchLink(fn func(MQTTLink)) {
	m.linkMu.Lock()
	defer m.linkMu.Unlock()
	m.fn = fn
	fn(m.link)
}

func (m *linkMQTT) set(l MQTTLink) {
	m.linkMu.Lock()
	defer m.linkMu.Unlock()
	m.link = l
	if m.fn != nil {
		m.fn(l)
	}
}

// A hybrid driver: its readings come from elsewhere (Modbus on a CTEK), so
// they keep arriving while the broker is down.
const hybridEmitDriver = `
function driver_init(config) host.set_poll_interval(50) end
function driver_poll()
    host.emit("meter", { w = 1500 })
end
function driver_command(action, w, cmd) return true end
function driver_default_mode() return true end
`

func waitHealth(t *testing.T, tel *telemetry.Store, name, what string, ok func(*telemetry.DriverHealth) bool) *telemetry.DriverHealth {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		h := tel.DriverHealth(name)
		if h != nil && ok(h) {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: never %s; health %+v", name, what, h)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRegistryShowsADeadBrokerWhileEmitsSucceed(t *testing.T) {
	mq := &linkMQTT{link: MQTTLink{Broker: "192.168.1.50:1883", Since: time.Now()}}
	tel := telemetry.NewStore()
	r := NewRegistry(tel)
	r.MQTTFactory = func(string, *config.MQTTConfig) (MQTTCap, error) { return mq, nil }
	cfg := config.Driver{
		Name: "ctek",
		Lua:  writeTestDriver(t, hybridEmitDriver),
		Capabilities: config.Capabilities{
			MQTT: &config.MQTTConfig{Host: "192.168.1.50", Port: 1883},
		},
	}
	if err := r.Add(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	defer r.Remove("ctek")

	// Not yet connected, still within the grace: nothing to show.
	first := waitHealth(t, tel, "ctek", "emitted", func(h *telemetry.DriverHealth) bool { return h.LastSuccess != nil })
	if got := first.ShownStatus(time.Now()); got != telemetry.StatusOk {
		t.Fatalf("status within the grace = %v, want ok", got)
	}

	downAt := time.Now().Add(-time.Minute)
	mq.set(MQTTLink{Broker: "192.168.1.50:1883", Since: downAt, Reason: "not authorised"})
	// Emits after the broker went down must not wipe it.
	h := waitHealth(t, tel, "ctek", "emitted again", func(h *telemetry.DriverHealth) bool {
		return h.LastSuccess.After(*first.LastSuccess) && h.TickCount > first.TickCount
	})
	now := time.Now()
	if got := h.ShownStatus(now); got != telemetry.StatusDegraded {
		t.Errorf("status = %v, want degraded", got)
	}
	if got, want := h.ShownError(now), "MQTT broker 192.168.1.50:1883: not authorised"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if !h.TelemetryLive() || !h.IsOnline() || h.Status != telemetry.StatusOk {
		t.Errorf("the broker changed freshness or control: %+v", h)
	}

	mq.set(MQTTLink{Broker: "192.168.1.50:1883", Connected: true, Since: time.Now()})
	h = tel.DriverHealth("ctek")
	if got := h.ShownStatus(time.Now()); got != telemetry.StatusOk || h.ShownError(time.Now()) != "" {
		t.Errorf("after the broker came back: %v %q, want ok and no error", got, h.ShownError(time.Now()))
	}

	r.Remove("ctek")
	mq.set(MQTTLink{Broker: "192.168.1.50:1883", Since: downAt, Reason: "connection lost"})
	if h := tel.DriverHealth("ctek"); h != nil {
		t.Errorf("a report after Remove brought the driver back: %+v", h)
	}
}

// A cap that cannot report its link (a test fake, an older client) changes
// nothing.
func TestRegistryLeavesACapWithoutALinkAlone(t *testing.T) {
	tel := telemetry.NewStore()
	watchMQTTLink(tel, "x", &mockMQTT{})
	watchMQTTLink(tel, "x", nil)
	if tel.DriverHealth("x") != nil {
		t.Fatal("a cap without a link touched the store")
	}
}
