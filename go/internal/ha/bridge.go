// Package ha is the Home Assistant MQTT bridge: MQTT autodiscovery +
// periodic state publish + command subscriber for mode/target/peak/ev.
//
// Uses the same site sign convention as the rest of the app. HA users see
// grid_w as + import / − export, PV as negative (generation), battery as
// + charge / − discharge. That matches everyone else's conventions so
// HA charts can be dropped in without sign fiddling.
package ha

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/mdnsresolve"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/internal/units"
)

// CommandCallbacks is how the bridge hands received commands back to the
// control loop. Caller provides these at construction time.
type CommandCallbacks struct {
	SetMode            func(string) error
	SetGridTarget      func(float64) error
	SetPeakLimit       func(float64) error
	SetEVCharging      func(float64, bool) error
	SetBatteryCoversEV func(bool) error
	// AnnounceConsumer takes what a consumer says it does, from
	// <prefix>/cmd/consumer/<name>: the JSON body of PUT /api/consumers/{name}.
	// An empty payload clears it. Nil leaves the topic unsubscribed. stored
	// is true for a retained message the broker replays, which may be old.
	AnnounceConsumer func(name string, payload []byte, stored bool) error
}

// PlanSource is the minimal interface the bridge needs to read the MPC plan.
// Pass an adapter wrapping *mpc.Service at construction; nil disables plan sensors.
type PlanSource interface {
	LatestPlan() Plan
}

// Plan is the MPC plan as seen by the HA bridge. The zero Plan has no slots.
type Plan struct {
	GeneratedAtMs int64          // when the planner made it; 0 without a plan
	Baselines     *PlanBaselines // nil when the planner made none
	Actions       []PlanAction
}

// PlanBaselines are the plan's counter-factual costs over its horizon, with
// the names /api/mpc/plan uses. Costs are in öre.
type PlanBaselines struct {
	NoBatteryOre       float64 `json:"no_battery_ore"`
	SelfConsumptionOre float64 `json:"self_consumption_ore"`
	FlatAvgOre         float64 `json:"flat_avg_ore"`
	AvgPriceOre        float64 `json:"avg_price_ore"`
	NetKWh             float64 `json:"net_kwh"`
}

// EnergySource is the minimal interface for the stored energy totals.
// Pass an adapter wrapping *state.Store at construction; nil disables energy sensors.
type EnergySource interface {
	// TodayEnergy is the energy since local midnight.
	TodayEnergy() (EnergyTotals, bool)
	// LifetimeEnergy is the energy since the box's stored history began. It
	// never falls, also across restarts; false means not known yet.
	LifetimeEnergy() (EnergyTotals, bool)
}

// EnergyTotals is accumulated energy in Wh, site convention (ExportWh and
// PVWh are positive magnitudes).
type EnergyTotals struct {
	ImportWh        float64
	ExportWh        float64
	PVWh            float64
	BatChargedWh    float64
	BatDischargedWh float64
	LoadWh          float64
}

// PlanAction is one slot in the MPC plan as seen by the HA bridge.
type PlanAction struct {
	SlotStartMs int64
	SlotLenMin  int
	BatteryW    float64
	GridW       float64
	SoCPct      float64
	PriceOre    float64 // total consumer price (öre/kWh)
	SpotOre     float64 // raw wholesale spot price (öre/kWh)
	CostOre     float64 // expected cost this slot (öre, negative = revenue)
	Reason      string  // human-readable DP reason
	EMSMode     string  // effective EMS mode the planner chose
	PVW         float64 // planned PV output (site-sign, ≤ 0)
	LoadW       float64 // planned load (site-sign, ≥ 0)
	// The forecasts before any caution the plan applied to PVW and LoadW;
	// nil when the planner did not record them.
	ForecastPVW   *float64
	ForecastLoadW *float64
}

// Bridge is an instance of the HA MQTT bridge.
//
// Lifecycle invariants:
//   - lifecycleMu serializes Reload + Stop so the connect/disconnect
//     dance never races with a second config-reload tick.
//   - mu guards every data field a diagnostic reader (IsConnected,
//     BrokerAddr, LastPublishMs, SensorsAnnounced) might touch.
//     publishLoop / publishState briefly acquire mu when bumping the
//     diagnostics counters; Reload deliberately does NOT hold mu while
//     waiting on the old loop's done channel — the loop needs mu to
//     update lastPublishMs on its way out and would otherwise deadlock.
type Bridge struct {
	tel    *telemetry.Store
	ctrl   *control.State
	ctrlMu *sync.Mutex
	cb     CommandCallbacks
	plan   PlanSource   // nil when MPC is not configured
	energy EnergySource // nil when state.Store is not available
	// Set before the publish loop starts; the callback reads the current
	// source topology shared by all live views.
	measurementOptions func() telemetry.ForecastOptions

	topicPrefix string // state, command and status topics start here: "ftw"
	discoPrefix string // e.g. "homeassistant"
	deviceID    string
	swVersion   string // Core's version, shown on Home Assistant's device page

	lifecycleMu sync.Mutex // serializes Reload + Stop

	mu               sync.Mutex
	cfg              *config.HomeAssistant
	client           paho.Client
	driverNames      []string
	stop             chan struct{}
	done             chan struct{}
	lastPublishMs    int64
	sensorsAnnounced int
	stopped          bool

	// announcedMetrics tracks emit_metric sensors already registered with HA.
	// Keys are "driverName:metricName". Reset on Reload so reconnect re-announces.
	announcedMetrics map[string]struct{}
	// announcedEVDrivers / announcedVehicleDrivers track lazily-discovered
	// EV charger and vehicle readers. Keys are driver names.
	announcedEVDrivers      map[string]struct{}
	announcedVehicleDrivers map[string]struct{}

	// coverMu orders the legacy battery-cover switch's announce and removal,
	// which both the connect handler and the publish loop send. coverShown is
	// nil until the first send.
	coverMu    sync.Mutex
	coverShown *bool

	// connectTimeout is the WaitTimeout passed to paho's Connect token.
	// 0 means "use defaultConnectTimeout"; tests override to keep the
	// refused-broker path fast.
	connectTimeout time.Duration
}

const defaultConnectTimeout = 10 * time.Second

// IsConnected returns true if the Paho MQTT client currently has an
// active connection to the broker.
func (b *Bridge) IsConnected() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	cli := b.client
	b.mu.Unlock()
	if cli == nil {
		return false
	}
	return cli.IsConnected()
}

// BrokerAddr returns the configured "host:port" string for diagnostics.
func (b *Bridge) BrokerAddr() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cfg == nil {
		return ""
	}
	return fmt.Sprintf("%s:%d", b.cfg.Broker, b.cfg.Port)
}

// LastPublishMs is the Unix milliseconds when the last state publish
// went out. 0 if nothing has been published yet.
func (b *Bridge) LastPublishMs() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastPublishMs
}

// SensorsAnnounced is the count of HA-discovery sensors we registered
// on connect. Non-zero means the auto-discovery worked.
func (b *Bridge) SensorsAnnounced() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sensorsAnnounced
}

// Start connects to the HA broker, publishes autodiscovery, and begins
// periodic state publishes. Returns immediately; the goroutine runs until
// Stop() is called.
//
// plan may be nil when the MPC planner is not configured; plan sensors
// are skipped in that case. swVersion is Core's version for the device page;
// empty leaves it out.
func Start(
	cfg *config.HomeAssistant,
	tel *telemetry.Store,
	ctrl *control.State, ctrlMu *sync.Mutex,
	driverNames []string,
	cb CommandCallbacks,
	plan PlanSource,
	energy EnergySource,
	measurementOptions func() telemetry.ForecastOptions,
	swVersion string,
) (*Bridge, error) {
	b := &Bridge{
		tel:                     tel,
		ctrl:                    ctrl,
		ctrlMu:                  ctrlMu,
		cb:                      cb,
		plan:                    plan,
		energy:                  energy,
		measurementOptions:      measurementOptions,
		topicPrefix:             "ftw",
		discoPrefix:             "homeassistant",
		deviceID:                "forty_two_watts", // kept: HA ties entity IDs and history to it
		swVersion:               swVersion,
		announcedMetrics:        make(map[string]struct{}),
		announcedEVDrivers:      make(map[string]struct{}),
		announcedVehicleDrivers: make(map[string]struct{}),
	}
	if err := b.connectAndStart(cfg, driverNames); err != nil {
		return nil, err
	}
	return b, nil
}

// Reload swaps the bridge's broker / credentials / driver list without
// requiring a process restart. The current MQTT client is disconnected,
// the publish loop drained, then a fresh paho client is built from
// newCfg and a new loop is started. Diagnostic counters reset because
// the new connection is its own thing. announcedMetrics is also reset
// so dynamic emit_metric sensors are re-announced on the new connection.
func (b *Bridge) Reload(newCfg *config.HomeAssistant, driverNames []string) error {
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()

	if b.stopped {
		return fmt.Errorf("ha: bridge stopped, cannot reload")
	}
	b.mu.Lock()
	b.announcedMetrics = make(map[string]struct{})
	b.announcedEVDrivers = make(map[string]struct{})
	b.announcedVehicleDrivers = make(map[string]struct{})
	b.mu.Unlock()
	b.teardown()
	return b.connectAndStart(newCfg, driverNames)
}

// connectAndStart wires a paho client from cfg, opens the connection,
// then starts the publish loop. Shared by Start (first-time wiring)
// and Reload (after a teardown). Caller is responsible for serializing
// access via lifecycleMu.
func (b *Bridge) connectAndStart(cfg *config.HomeAssistant, driverNames []string) error {
	b.mu.Lock()
	b.cfg = cfg
	b.driverNames = driverNames
	b.stop = make(chan struct{})
	b.done = make(chan struct{})
	b.lastPublishMs = 0
	b.sensorsAnnounced = 0
	b.mu.Unlock()

	opts := paho.NewClientOptions().
		AddBroker(fmt.Sprintf("tcp://%s:%d", cfg.Broker, cfg.Port)).
		// A Home Assistant broker is very often reached as homeassistant.local,
		// which the stdlib resolver cannot answer. See internal/mqtt for why a
		// TCP-only replacement is complete here.
		SetCustomOpenConnectionFn(func(uri *url.URL, o paho.ClientOptions) (net.Conn, error) {
			d := mdnsresolve.Dialer{
				Dialer:               net.Dialer{Timeout: o.ConnectTimeout},
				AllowUnverifiedLocal: cfg.AllowUnverifiedLocal,
			}
			return d.Dial("tcp", uri.Host)
		}).
		SetClientID("ftw-ha").
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(10*time.Second).
		// LWT: broker publishes "offline" if the EMS vanishes without a clean disconnect.
		// QoS 1 + retained so HA sees it immediately after reconnecting to the broker.
		SetWill(b.availTopic(), "offline", 1, true).
		SetOnConnectHandler(func(_ paho.Client) {
			slog.Info("HA MQTT connected", "broker", cfg.Broker)
			// Mark EMS as online before discovery so HA doesn't briefly
			// show entities as unavailable on the same connect.
			b.announceOnline()
			b.publishDiscovery()
			b.subscribeCommands()
		})
	if cfg.Username != "" {
		opts.SetUsername(cfg.Username)
	}
	if cfg.Password != "" {
		opts.SetPassword(cfg.Password)
	}
	cli := paho.NewClient(opts)

	b.mu.Lock()
	b.client = cli
	b.mu.Unlock()

	started := false
	defer func() {
		if !started {
			// ConnectRetry keeps a failed client dialling. Left running, it
			// would connect later and take HA commands with no publish loop
			// and no owner to stop it, beside the next Start's client.
			cli.Disconnect(0)
			b.mu.Lock()
			close(b.done)
			b.mu.Unlock()
		}
	}()

	timeout := b.connectTimeout
	if timeout == 0 {
		timeout = defaultConnectTimeout
	}
	tok := cli.Connect()
	if !tok.WaitTimeout(timeout) {
		return fmt.Errorf("ha: connect timeout after %s", timeout)
	}
	if err := tok.Error(); err != nil {
		return err
	}

	go b.publishLoop()
	started = true
	return nil
}

// teardown drops the current MQTT client + publish loop. Mirrors Stop()
// but doesn't flip the stopped flag, so it can be followed by another
// connectAndStart. Caller must hold lifecycleMu.
func (b *Bridge) teardown() {
	b.mu.Lock()
	stopCh := b.stop
	doneCh := b.done
	cli := b.client
	b.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		<-doneCh
	}
	if cli != nil {
		// Publish "offline" synchronously before disconnecting so HA
		// sees the EMS go away cleanly (e.g. on a planned restart).
		// Use IsConnectionOpen (not IsConnected): with ConnectRetry=true,
		// IsConnected() returns true even while retrying, so Publish would
		// block for WaitTimeout. Only publish "offline" when the TCP link
		// is actually up.
		if cli.IsConnectionOpen() {
			cli.Publish(b.availTopic(), 1, true, []byte("offline")).WaitTimeout(2 * time.Second)
		}
		cli.Disconnect(500)
	}
}

// Stop disconnects and waits for the publish loop to exit. Idempotent.
func (b *Bridge) Stop() {
	if b == nil {
		return
	}
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	if b.stopped {
		return
	}
	b.teardown()
	b.stopped = true
}

// legacyAvailTopic is where FTW announced itself before its topics moved to
// "ftw/". The broker keeps the last retained "online" there, and no will
// ever turns it "offline" again.
const legacyAvailTopic = "forty-two-watts/status"

// announceOnline marks FTW online and clears the stale retained status left
// under the former prefix, so nothing reads that FTW is live there.
func (b *Bridge) announceOnline() {
	b.publish(b.availTopic(), []byte("online"), true)
	if b.availTopic() != legacyAvailTopic {
		b.publish(legacyAvailTopic, []byte{}, true)
	}
}

// ---- Topic helpers ----

func (b *Bridge) availTopic() string            { return b.topicPrefix + "/status" }
func (b *Bridge) stateTopic(name string) string { return b.topicPrefix + "/state/" + name }
func (b *Bridge) cmdTopic(name string) string   { return b.topicPrefix + "/cmd/" + name }
func (b *Bridge) driverTopic(driver, field string) string {
	return fmt.Sprintf("%s/driver/%s/%s", b.topicPrefix, mqttObjectID(driver), mqttObjectID(field))
}

// mqttObjectID maps a free-form YAML driver name onto Home Assistant's
// discovery object-id alphabet: [A-Za-z0-9_-].
//
// Names that are already legal are returned unchanged, including case, so an
// existing Ev-Charger_1 entity is not duplicated as ev-charger_1 on upgrade.
// Names that need slugging keep a readable stem and append an FNV-1a tag of
// the original string so "Laddare, Garage" and "Laddare Garage" do not share
// a topic. The discovery `name` field still uses the human YAML name.
func mqttObjectID(name string) string {
	if mqttIDLegal(name) {
		return name
	}
	var b strings.Builder
	lastSep := true
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if ok {
			b.WriteRune(r)
			lastSep = r == '_' || r == '-'
			continue
		}
		if !lastSep {
			b.WriteByte('_')
			lastSep = true
		}
	}
	s := strings.Trim(b.String(), "_-")
	if s == "" {
		s = "driver"
	}
	return s + "_" + mqttNameTag(name)
}

func mqttIDLegal(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if !ok {
			return false
		}
	}
	return true
}

func mqttNameTag(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return fmt.Sprintf("%08x", h.Sum32())
}

func (b *Bridge) driverUniqueID(driver, suffix string) string {
	return b.deviceID + "_" + mqttObjectID(driver) + suffix
}

func (b *Bridge) driverDiscoveryTopic(kind, driver, object string) string {
	return fmt.Sprintf("%s/%s/%s/%s_%s/config", b.discoPrefix, kind, b.deviceID, mqttObjectID(driver), mqttObjectID(object))
}

// ---- Autodiscovery ----

// discoveryDevice is the device block embedded in every discovery message
// so HA groups all the sensors under one device page.
//
// Home Assistant's MQTT integration sets has_entity_name on every entity
// with a device, and ignores the key in a discovery message. So each name
// below describes only the entity, in sentence case, and Home Assistant puts
// the device name first: "FTW Grid power". A new entity's ID comes from the
// same names, sensor.ftw_grid_power, unless the owner chose other ID parts.
// Home Assistant keeps the ID it already gave a unique_id, so renaming an
// entity here never moves an existing install's IDs or history; unique_ids
// must never change.
//
// It has no configuration_url. Under the Home Assistant app the only address
// for FTW's pages is a path inside Home Assistant's own frontend, and that
// path moved in October 2026 (hassio/addon/<slug> became config/app/<slug>),
// so a fixed link breaks on one side of that change. On another host FTW
// cannot know which of its addresses Home Assistant's users can reach.
func (b *Bridge) discoveryDevice() map[string]any {
	dev := map[string]any{
		"identifiers":  []string{b.deviceID},
		"name":         "FTW",
		"manufacturer": "Sourceful",
		"model":        "Home EMS",
	}
	if b.swVersion != "" {
		dev["sw_version"] = b.swVersion
	}
	return dev
}

// categoryDiagnostic is Home Assistant's entity_category for entities that
// show how FTW works rather than what the home does. Home Assistant keeps
// them off its generated dashboards and lists them apart on the device page.
const categoryDiagnostic = "diagnostic"

// modeSelectOptions is the option list for the HA mode `select`. It MUST
// cover every value publishState can emit on the mode state topic (which is
// string(ctrl.Mode)), otherwise HA logs "Invalid option for select" the
// moment the active mode falls outside the list (e.g. any planner_* mode,
// which is the default UI choice). Derived from control.AllModes so the enum
// is the single source of truth and the two lists can't drift again — see
// TestModeSelectOptionsMatchAllModes for the guard.
func modeSelectOptions() []string {
	modes := control.AllModes()
	opts := make([]string, len(modes))
	for i, m := range modes {
		opts[i] = string(m)
	}
	return opts
}

// withAvail adds the availability topic keys to a discovery message map.
func (b *Bridge) withAvail(m map[string]any) map[string]any {
	m["availability_topic"] = b.availTopic()
	m["payload_available"] = "online"
	m["payload_not_available"] = "offline"
	return m
}

// publishDiscovery registers all sensors and controls with HA. Called on
// every reconnect — HA de-dupes by unique_id so it's safe to re-publish.
func (b *Bridge) publishDiscovery() {
	dev := b.discoveryDevice()
	total := 0

	// ---- Site-level sensors ----
	// category is empty for what the home does and diagnostic for FTW's own
	// workings: setpoints that a number entity also shows, the planner's
	// import ceiling and the meter's single phases.
	diag := categoryDiagnostic
	sensors := []struct {
		id, name, unit, devClass, stateClass string
		state                                string
		category                             string
	}{
		// Real-time power flow
		{"grid_power", "Grid power", "W", "power", "measurement", b.stateTopic("grid_w"), ""},
		{"pv_power", "PV power", "W", "power", "measurement", b.stateTopic("pv_w"), ""},
		{"battery_power", "Battery power", "W", "power", "measurement", b.stateTopic("bat_w"), ""},
		{"ev_power", "EV power", "W", "power", "measurement", b.stateTopic("ev_w"), ""},
		{"v2x_power", "V2X power", "W", "power", "measurement", b.stateTopic("v2x_w"), ""},
		// Live balance as the dashboard shows it.
		{"load_power", "Load power", "W", "power", "measurement", b.stateTopic("load_w"), ""},
		{"battery_soc", "Battery SoC", "%", "battery", "measurement", b.stateTopic("bat_soc_pct"), ""},
		// Control setpoints. The number entities below set and show them, so
		// these carry "setpoint" and the numbers keep the short name.
		{"grid_target", "Grid target setpoint", "W", "power", "", b.stateTopic("grid_target_w"), diag},
		{"peak_limit", "Peak limit setpoint", "W", "power", "", b.stateTopic("peak_limit_w"), diag},
		{"peak_import_ceiling", "Peak import ceiling", "W", "power", "", b.stateTopic("peak_import_ceiling_w"), diag},
		{"ev_charging", "EV charging setpoint", "W", "power", "", b.stateTopic("ev_charging_w"), diag},
		// Forecast from current MPC slot (only populated when plan is wired)
		{"pv_predicted", "PV power predicted", "W", "power", "measurement", b.stateTopic("pv_w_predicted"), ""},
		{"load_predicted", "Load power predicted", "W", "power", "measurement", b.stateTopic("load_w_predicted"), ""},
		// Per-phase power (site meter, available when driver emits l1_w/l2_w/l3_w)
		{"phase_1_power", "Phase L1 power", "W", "power", "measurement", b.stateTopic("phase_1_w"), diag},
		{"phase_2_power", "Phase L2 power", "W", "power", "measurement", b.stateTopic("phase_2_w"), diag},
		{"phase_3_power", "Phase L3 power", "W", "power", "measurement", b.stateTopic("phase_3_w"), diag},
		// Per-phase current (site meter, available when driver emits l1_a/l2_a/l3_a)
		{"phase_1_current", "Phase L1 current", "A", "current", "measurement", b.stateTopic("phase_1_a"), diag},
		{"phase_2_current", "Phase L2 current", "A", "current", "measurement", b.stateTopic("phase_2_a"), diag},
		{"phase_3_current", "Phase L3 current", "A", "current", "measurement", b.stateTopic("phase_3_a"), diag},
		// Today's energy totals, read from the stored history. They return to
		// zero at local midnight, the daily counter that total_increasing
		// describes, and a restart does not lower them.
		{"today_import", "Today grid import", "Wh", "energy", "total_increasing", b.stateTopic("today_import_wh"), ""},
		{"today_export", "Today grid export", "Wh", "energy", "total_increasing", b.stateTopic("today_export_wh"), ""},
		{"today_pv", "Today PV generation", "Wh", "energy", "total_increasing", b.stateTopic("today_pv_wh"), ""},
		{"today_bat_charged", "Today battery charged", "Wh", "energy", "total_increasing", b.stateTopic("today_bat_charged_wh"), ""},
		{"today_bat_discharged", "Today battery discharged", "Wh", "energy", "total_increasing", b.stateTopic("today_bat_discharged_wh"), ""},
		{"today_load", "Today load", "Wh", "energy", "total_increasing", b.stateTopic("today_load_wh"), ""},
		// Lifetime totals for Home Assistant's Energy dashboard: the stored
		// history since it began. They never return to zero, so Home
		// Assistant sees no reset at midnight or on a restart.
		{"total_import", "Total grid import", "kWh", "energy", "total_increasing", b.stateTopic("total_import_kwh"), ""},
		{"total_export", "Total grid export", "kWh", "energy", "total_increasing", b.stateTopic("total_export_kwh"), ""},
		{"total_pv", "Total PV generation", "kWh", "energy", "total_increasing", b.stateTopic("total_pv_kwh"), ""},
		{"total_bat_charged", "Total battery charged", "kWh", "energy", "total_increasing", b.stateTopic("total_bat_charged_kwh"), ""},
		{"total_bat_discharged", "Total battery discharged", "kWh", "energy", "total_increasing", b.stateTopic("total_bat_discharged_kwh"), ""},
		{"total_load", "Total load", "kWh", "energy", "total_increasing", b.stateTopic("total_load_kwh"), ""},
	}
	for _, s := range sensors {
		msg := b.withAvail(map[string]any{
			"name":                s.name,
			"unique_id":           b.deviceID + "_" + s.id,
			"state_topic":         s.state,
			"unit_of_measurement": s.unit,
			"device_class":        s.devClass,
			"device":              dev,
		})
		if s.stateClass != "" {
			msg["state_class"] = s.stateClass
		}
		if s.category != "" {
			msg["entity_category"] = s.category
		}
		data, _ := json.Marshal(msg)
		topic := fmt.Sprintf("%s/sensor/%s/%s/config", b.discoPrefix, b.deviceID, s.id)
		b.publish(topic, data, true)
	}
	total += len(sensors)

	// ---- Mode as HA select ----
	modeMsg := b.withAvail(map[string]any{
		"name":          "Mode",
		"unique_id":     b.deviceID + "_mode",
		"state_topic":   b.stateTopic("mode"),
		"command_topic": b.cmdTopic("mode"),
		"options":       modeSelectOptions(),
		"device":        dev,
	})
	data, _ := json.Marshal(modeMsg)
	b.publish(fmt.Sprintf("%s/select/%s/mode/config", b.discoPrefix, b.deviceID), data, true)
	total++

	// ---- Grid target as HA number ----
	targetMsg := b.withAvail(map[string]any{
		"name":                "Grid target",
		"unique_id":           b.deviceID + "_grid_target_cmd",
		"state_topic":         b.stateTopic("grid_target_w"),
		"command_topic":       b.cmdTopic("grid_target_w"),
		"min":                 -10000,
		"max":                 10000,
		"step":                50,
		"unit_of_measurement": "W",
		"device":              dev,
	})
	data, _ = json.Marshal(targetMsg)
	b.publish(fmt.Sprintf("%s/number/%s/grid_target/config", b.discoPrefix, b.deviceID), data, true)
	total++

	// ---- Peak limit as HA number ----
	peakMsg := b.withAvail(map[string]any{
		"name":                "Peak limit",
		"unique_id":           b.deviceID + "_peak_limit_cmd",
		"state_topic":         b.stateTopic("peak_limit_w"),
		"command_topic":       b.cmdTopic("peak_limit_w"),
		"min":                 0,
		"max":                 25000,
		"step":                100,
		"unit_of_measurement": "W",
		"icon":                "mdi:gauge",
		"device":              dev,
	})
	data, _ = json.Marshal(peakMsg)
	b.publish(fmt.Sprintf("%s/number/%s/peak_limit/config", b.discoPrefix, b.deviceID), data, true)
	total++

	// ---- EV charging target as HA number ----
	evMsg := b.withAvail(map[string]any{
		"name":                "EV charging power",
		"unique_id":           b.deviceID + "_ev_charging_cmd",
		"state_topic":         b.stateTopic("ev_charging_w"),
		"command_topic":       b.cmdTopic("ev_charging_w"),
		"min":                 0,
		"max":                 22000,
		"step":                100,
		"unit_of_measurement": "W",
		"icon":                "mdi:car-electric",
		"device":              dev,
	})
	data, _ = json.Marshal(evMsg)
	b.publish(fmt.Sprintf("%s/number/%s/ev_charging/config", b.discoPrefix, b.deviceID), data, true)
	total++

	// ---- Older site-wide battery cover as HA switch, only while it is on ----
	b.ctrlMu.Lock()
	coverOn := b.ctrl.BatteryCoversEV
	b.ctrlMu.Unlock()
	if b.syncLegacyCover(dev, coverOn, true) {
		total++
	}

	// ---- MPC plan + price + plan-stale sensors (only when planner is wired) ----
	if b.plan != nil {
		// Plan action sensor: state = "charge"/"discharge"/"idle", attrs = full 24h schedule.
		planMsg := b.withAvail(map[string]any{
			"name":                  "Plan",
			"unique_id":             b.deviceID + "_plan",
			"state_topic":           b.stateTopic("plan_action"),
			"json_attributes_topic": b.stateTopic("plan_json"),
			"icon":                  "mdi:calendar-clock",
			"device":                dev,
		})
		data, _ = json.Marshal(planMsg)
		b.publish(fmt.Sprintf("%s/sensor/%s/plan/config", b.discoPrefix, b.deviceID), data, true)
		total++

		// Current electricity price sensor: state = total consumer price (öre/kWh),
		// attrs = spot_ore, cost_ore, reason, ems_mode.
		priceMsg := b.withAvail(map[string]any{
			"name":                  "Electricity price",
			"unique_id":             b.deviceID + "_price_ore",
			"state_topic":           b.stateTopic("price_ore"),
			"json_attributes_topic": b.stateTopic("price_json"),
			"unit_of_measurement":   "öre/kWh",
			"icon":                  "mdi:cash-multiple",
			"device":                dev,
		})
		data, _ = json.Marshal(priceMsg)
		b.publish(fmt.Sprintf("%s/sensor/%s/price/config", b.discoPrefix, b.deviceID), data, true)
		total++

		// Plan-stale binary_sensor: "on" = planner fell back to self_consumption
		// because the plan was missing or older than 30 min.
		staleMsg := b.withAvail(map[string]any{
			"name":            "Plan stale",
			"unique_id":       b.deviceID + "_plan_stale",
			"state_topic":     b.stateTopic("plan_stale"),
			"payload_on":      "true",
			"payload_off":     "false",
			"device_class":    "problem",
			"entity_category": categoryDiagnostic,
			"icon":            "mdi:calendar-alert",
			"device":          dev,
		})
		data, _ = json.Marshal(staleMsg)
		b.publish(fmt.Sprintf("%s/binary_sensor/%s/plan_stale/config", b.discoPrefix, b.deviceID), data, true)
		total++
	}

	// ---- Per-driver sensors + health ----
	b.mu.Lock()
	knownEVs := make(map[string]struct{}, len(b.announcedEVDrivers))
	for k, v := range b.announcedEVDrivers {
		knownEVs[k] = v
	}
	knownVehicles := make(map[string]struct{}, len(b.announcedVehicleDrivers))
	for k, v := range b.announcedVehicleDrivers {
		knownVehicles[k] = v
	}
	b.mu.Unlock()

	for _, name := range b.driverNames {
		// Data sensors: live power and state of charge, so measurement.
		for _, s := range []struct{ id, label, unit, class string }{
			{"meter_w", " meter power", "W", "power"},
			{"pv_w", " PV power", "W", "power"},
			{"bat_w", " battery power", "W", "power"},
			{"bat_soc_pct", " battery SoC", "%", "battery"},
			{"v2x_w", " V2X power", "W", "power"},
			{"v2x_vehicle_soc_pct", " V2X vehicle SoC", "%", "battery"},
		} {
			msg := b.withAvail(map[string]any{
				"name":                name + s.label,
				"unique_id":           b.driverUniqueID(name, s.id),
				"state_topic":         b.driverTopic(name, s.id),
				"unit_of_measurement": s.unit,
				"device_class":        s.class,
				"state_class":         "measurement",
				"device":              dev,
			})
			d, _ := json.Marshal(msg)
			b.publish(b.driverDiscoveryTopic("sensor", name, s.id), d, true)
		}
		total += 6

		// Health binary_sensor: online/offline with JSON attributes for rich diagnostics.
		healthMsg := b.withAvail(map[string]any{
			"name":                  name + " online",
			"unique_id":             b.driverUniqueID(name, "_online"),
			"state_topic":           b.driverTopic(name, "online"),
			"json_attributes_topic": b.driverTopic(name, "health_json"),
			"payload_on":            "true",
			"payload_off":           "false",
			"device_class":          "connectivity",
			"entity_category":       categoryDiagnostic,
			"icon":                  "mdi:lan-connect",
			"device":                dev,
		})
		d, _ := json.Marshal(healthMsg)
		b.publish(b.driverDiscoveryTopic("binary_sensor", name, "online"), d, true)
		total++

		// Re-announce every live emit_metric sensor. Reading the snapshots here
		// preserves explicit units supplied by the driver across reconnects.
		for _, snap := range b.tel.LatestMetricsByDriver(name) {
			key := name + ":" + snap.Name
			b.mu.Lock()
			b.announcedMetrics[key] = struct{}{}
			b.mu.Unlock()
			b.announceMetric(dev, name, snap.Name, snap.Unit)
			total++
		}
	}

	// Re-announce EV charger and vehicle sensors lazily discovered before reconnect.
	for name := range knownEVs {
		b.announceEVDriver(dev, name)
		total++
	}
	for name := range knownVehicles {
		b.announceVehicleDriver(dev, name)
		total++
	}

	b.mu.Lock()
	b.sensorsAnnounced = total
	b.mu.Unlock()
}

// syncLegacyCover shows the switch for the older site-wide battery cover
// (battery_covers_ev) only while that setting is on. Per-loadpoint battery
// boost replaced it, and FTW's own pages also show it only while it is on,
// with a way to turn it off. Turning it off from Home Assistant therefore
// removes the switch: an empty retained config deletes the entity, and the
// same unique_id brings it back if the setting is turned on again. force
// sends even when nothing changed, as on each connect, so a config an older
// FTW left on the broker is replaced. It reports whether the switch is shown.
func (b *Bridge) syncLegacyCover(dev map[string]any, on, force bool) bool {
	b.coverMu.Lock()
	defer b.coverMu.Unlock()
	if !force && b.coverShown != nil && *b.coverShown == on {
		return on
	}
	topic := fmt.Sprintf("%s/switch/%s/battery_covers_ev/config", b.discoPrefix, b.deviceID)
	payload := []byte{}
	if on {
		payload, _ = json.Marshal(b.withAvail(map[string]any{
			"name":          "Legacy home-wide battery cover",
			"unique_id":     b.deviceID + "_battery_covers_ev_cmd",
			"state_topic":   b.stateTopic("battery_covers_ev"),
			"command_topic": b.cmdTopic("battery_covers_ev"),
			"payload_on":    "ON",
			"payload_off":   "OFF",
			"state_on":      "ON",
			"state_off":     "OFF",
			"icon":          "mdi:car-battery",
			"device":        dev,
		}))
	}
	b.publish(topic, payload, true)
	b.coverShown = &on
	return on
}

// announceMetric publishes a single HA discovery message for a driver emit_metric.
// Called when a metric is seen for the first time and on every reconnect.
// emit_metric is the host's call for diagnostics (temperatures, DC
// voltages, fault bits), so these entities are diagnostic.
func (b *Bridge) announceMetric(dev map[string]any, driver, metricName, explicitUnit string) {
	unit, devClass := metricUnitAndClass(metricName, explicitUnit)
	msg := b.withAvail(map[string]any{
		"name":            driver + " " + strings.ReplaceAll(metricName, "_", " "),
		"unique_id":       b.driverUniqueID(driver, "_"+metricName),
		"state_topic":     b.driverTopic(driver, metricName),
		"entity_category": categoryDiagnostic,
		"device":          dev,
	})
	if unit != "" {
		msg["unit_of_measurement"] = unit
	}
	if devClass != "" {
		msg["device_class"] = devClass
	}
	if sc := metricStateClass(metricName, unit, devClass); sc != "" {
		msg["state_class"] = sc
	}
	d, _ := json.Marshal(msg)
	b.publish(b.driverDiscoveryTopic("sensor", driver, metricName), d, true)
}

// metricUnitAndClass preserves a unit explicitly emitted by the driver and
// infers Home Assistant's device class from it. Legacy metrics without a unit
// retain the suffix-based fallback.
func metricUnitAndClass(name, explicitUnit string) (unit, devClass string) {
	if explicitUnit != "" {
		switch explicitUnit {
		case "W":
			return explicitUnit, "power"
		case "Wh", "kWh":
			return explicitUnit, "energy"
		case "°C":
			return explicitUnit, "temperature"
		case "V":
			return explicitUnit, "voltage"
		case "A":
			return explicitUnit, "current"
		case "Hz":
			return explicitUnit, "frequency"
		case "%":
			if strings.Contains(name, "soc") {
				return explicitUnit, "battery"
			}
			return explicitUnit, ""
		default:
			return explicitUnit, ""
		}
	}
	switch {
	case strings.HasSuffix(name, "_w"):
		return "W", "power"
	case strings.HasSuffix(name, "_kwh"):
		return "kWh", "energy"
	case strings.HasSuffix(name, "_wh"):
		return "Wh", "energy"
	case strings.HasSuffix(name, "_c"):
		return "°C", "temperature"
	case strings.HasSuffix(name, "_soc_pct"), strings.HasSuffix(name, "_soc"):
		return "%", "battery"
	case strings.HasSuffix(name, "_pct"):
		return "%", ""
	case strings.HasSuffix(name, "_v"):
		return "V", "voltage"
	case strings.HasSuffix(name, "_a"):
		return "A", "current"
	case strings.HasSuffix(name, "_hz"):
		return "Hz", "frequency"
	default:
		return "", ""
	}
}

// metricStateClass is the state_class that lets Home Assistant keep long-term
// statistics for a driver metric, or "" when no class fits its shape.
//
// Power, voltage, current, frequency, temperature and percentages are values
// at one moment: measurement. An energy value gets total_increasing only when
// its name marks a counter that never falls (a lifetime total or a meter's
// import/export register). Other energy values have no class: a capacity,
// one charging session's energy (ev_session_wh) or a vendor's heat-pump
// point can fall without starting from zero, and Home Assistant would count
// each rise after such a fall as new energy. A metric without a unit, such
// as a fault bit field or a counter of events, has no class either.
func metricStateClass(name, unit, devClass string) string {
	switch devClass {
	case "power", "voltage", "current", "frequency", "temperature", "battery":
		return "measurement"
	case "energy":
		if lifetimeEnergyCounter(name) {
			return "total_increasing"
		}
		return ""
	}
	if unit == "%" {
		return "measurement"
	}
	return ""
}

// lifetimeEnergyCounter reports a metric name that drivers use for an energy
// counter that only grows: ev_lifetime_wh (CTEK), ev_lifetime_kwh (Easee),
// meter_total_import_wh and meter_total_export_wh (a meter's registers).
// A meter register must end the name, before the unit: total_import_last_hour_wh
// is not one.
func lifetimeEnergyCounter(name string) bool {
	for _, part := range strings.Split(name, "_") {
		if part == "lifetime" {
			return true
		}
	}
	base := strings.TrimSuffix(strings.TrimSuffix(name, "_kwh"), "_wh")
	for _, register := range []string{"total_import", "total_export"} {
		if base == register || strings.HasSuffix(base, "_"+register) {
			return true
		}
	}
	return false
}

// ---- Command subscriber ----

func (b *Bridge) subscribeCommands() {
	b.client.Subscribe(b.cmdTopic("mode"), 0, func(_ paho.Client, m paho.Message) {
		mode := string(m.Payload())
		// A stored broker command is replayed on every reconnect. It
		// must not undo the boot rule that ends manual Charge.
		if mode == string(control.ModeCharge) && m.Retained() {
			slog.Warn("HA: ignored a retained Charge command; send a new command to charge")
			return
		}
		if b.cb.SetMode != nil {
			if err := b.cb.SetMode(mode); err != nil {
				slog.Warn("HA set mode failed", "err", err)
			}
		}
	})
	b.client.Subscribe(b.cmdTopic("grid_target_w"), 0, func(_ paho.Client, m paho.Message) {
		f, ok := commandWatts("grid_target_w", m.Payload())
		if !ok {
			return
		}
		if b.cb.SetGridTarget != nil {
			// As the peak limit below: a target FTW did not take, or could
			// not save, is logged, and the retained state topic republishes
			// the value FTW actually holds.
			if err := b.cb.SetGridTarget(f); err != nil {
				slog.Warn("HA set grid target failed", "w", f, "err", err)
			}
		}
	})
	b.client.Subscribe(b.cmdTopic("peak_limit_w"), 0, func(_ paho.Client, m paho.Message) {
		f, ok := commandWatts("peak_limit_w", m.Payload())
		if !ok {
			return
		}
		if b.cb.SetPeakLimit != nil {
			// A rejected peak limit (negative, or above the site's fuse)
			// must not vanish here — discarding it left the operator with
			// an HA slider showing a number FTW never took. Log it the way
			// SetMode does; the retained state topic republishes the value
			// FTW actually holds.
			if err := b.cb.SetPeakLimit(f); err != nil {
				slog.Warn("HA set peak limit failed", "w", f, "err", err)
			}
		}
	})
	b.client.Subscribe(b.cmdTopic("ev_charging_w"), 0, func(_ paho.Client, m paho.Message) {
		f, ok := commandWatts("ev_charging_w", m.Payload())
		if !ok {
			return
		}
		if b.cb.SetEVCharging != nil {
			_ = b.cb.SetEVCharging(f, f > 0)
		}
	})
	if b.cb.AnnounceConsumer != nil {
		prefix := b.cmdTopic("consumer") + "/"
		b.client.Subscribe(prefix+"+", 0, func(_ paho.Client, m paho.Message) {
			name := strings.TrimPrefix(m.Topic(), prefix)
			// A stored announcement replays on reconnect: its draw is of
			// an unknown time and is not taken as live; a forecast whose
			// time is over is refused there and only logged.
			if err := b.cb.AnnounceConsumer(name, m.Payload(), m.Retained()); err != nil {
				slog.Warn("HA consumer announcement refused", "consumer", name, "err", err)
			}
		})
	}
	b.client.Subscribe(b.cmdTopic("battery_covers_ev"), 0, func(_ paho.Client, m paho.Message) {
		on := string(m.Payload()) == "ON"
		if b.cb.SetBatteryCoversEV != nil {
			if err := b.cb.SetBatteryCoversEV(on); err != nil {
				slog.Warn("HA set battery covers EV failed", "on", on, "err", err)
			}
		}
	})
}

// commandWatts parses a number command. ParseFloat accepts "nan" and "inf";
// either would poison every battery order, be persisted, and blank every JSON
// read of the control state, so a non-finite value is dropped and logged.
func commandWatts(topic string, payload []byte) (float64, bool) {
	f, err := strconv.ParseFloat(string(payload), 64)
	if err != nil {
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		slog.Warn("HA command ignored: not a finite number", "topic", topic, "payload", string(payload))
		return 0, false
	}
	return f, true
}

// ---- State publish loop ----

func (b *Bridge) publishLoop() {
	defer close(b.done)
	interval := time.Duration(b.cfg.PublishIntervalS) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		select {
		case <-b.stop:
			return
		case <-t.C:
			b.publishState()
		}
	}
}

func (b *Bridge) publishState() {
	b.mu.Lock()
	b.lastPublishMs = time.Now().UnixMilli()
	b.mu.Unlock()

	// ---- Site-level aggregates ----
	b.ctrlMu.Lock()
	siteMeter := b.ctrl.SiteMeterDriver
	mode := string(b.ctrl.Mode)
	gridTarget := b.ctrl.GridTargetW
	peakLimit := b.ctrl.PeakLimitW
	peakCeiling := b.ctrl.PeakImportCeilingW
	evCharging := b.ctrl.EVChargingW
	batteryCoversEV := b.ctrl.BatteryCoversEV
	planStale := b.ctrl.PlanStale
	b.ctrlMu.Unlock()

	meter := b.tel.Get(siteMeter, telemetry.DerMeter)
	meterLive := meter == nil || b.tel.DriverHealth(siteMeter).TelemetryLive()
	gridW := 0.0
	if meter != nil {
		gridW = meter.SmoothedW
	}
	var pvW, batW, sumSoC float64
	var socCount int
	pvs, pvLive := b.tel.SiteReadings(telemetry.DerPV)
	for _, r := range pvs {
		pvW += r.SmoothedW
	}
	bats, batLive := b.tel.SiteReadings(telemetry.DerBattery)
	for _, r := range bats {
		batW += r.SmoothedW
		if r.SoC != nil {
			sumSoC += *r.SoC
			socCount++
		}
	}
	avgSoC := 0.0
	if socCount > 0 {
		avgSoC = sumSoC / float64(socCount)
	}
	evW := b.tel.SumOnlineEVW()
	v2xW := b.tel.SumOnlineV2XW()
	options := telemetry.ForecastOptions{}
	if b.measurementOptions != nil {
		options = b.measurementOptions()
	}
	live := b.tel.LiveMeasurementNow(siteMeter, options)

	b.publishLive(b.stateTopic("grid_w"), gridW, meterLive)
	b.publishLive(b.stateTopic("pv_w"), pvW, pvLive)
	b.publishLive(b.stateTopic("bat_w"), batW, batLive)
	b.publishValue("ev_w", evW)
	b.publishValue("v2x_w", v2xW)
	b.publishLive(b.stateTopic("load_w"), live.LoadW, live.LoadKnown)
	b.publishLive(b.stateTopic("bat_soc_pct"), units.PercentFromFraction(avgSoC), batLive)
	b.publishValue("grid_target_w", gridTarget)
	b.publishValue("peak_limit_w", peakLimit)
	b.publishValue("peak_import_ceiling_w", peakCeiling)
	b.publishValue("ev_charging_w", evCharging)
	b.publishString("mode", mode)
	bceState := "OFF"
	if batteryCoversEV {
		bceState = "ON"
	}
	b.publishString("battery_covers_ev", bceState)
	b.syncLegacyCover(b.discoveryDevice(), batteryCoversEV, false)

	// ---- Per-phase power + current (from site meter DerReading.Data) ----
	if meter != nil && len(meter.Data) > 0 {
		var phase struct {
			L1W *float64 `json:"l1_w"`
			L2W *float64 `json:"l2_w"`
			L3W *float64 `json:"l3_w"`
			L1A *float64 `json:"l1_a"`
			L2A *float64 `json:"l2_a"`
			L3A *float64 `json:"l3_a"`
		}
		if json.Unmarshal(meter.Data, &phase) == nil {
			if phase.L1W != nil {
				b.publishLive(b.stateTopic("phase_1_w"), *phase.L1W, meterLive)
			}
			if phase.L2W != nil {
				b.publishLive(b.stateTopic("phase_2_w"), *phase.L2W, meterLive)
			}
			if phase.L3W != nil {
				b.publishLive(b.stateTopic("phase_3_w"), *phase.L3W, meterLive)
			}
			if phase.L1A != nil {
				b.publishLive(b.stateTopic("phase_1_a"), *phase.L1A, meterLive)
			}
			if phase.L2A != nil {
				b.publishLive(b.stateTopic("phase_2_a"), *phase.L2A, meterLive)
			}
			if phase.L3A != nil {
				b.publishLive(b.stateTopic("phase_3_a"), *phase.L3A, meterLive)
			}
		}
	}

	// ---- Today's energy totals (since midnight local time) and lifetime totals ----
	if b.energy != nil {
		if snap, ok := b.energy.TodayEnergy(); ok {
			b.publishValue("today_import_wh", snap.ImportWh)
			b.publishValue("today_export_wh", snap.ExportWh)
			b.publishValue("today_pv_wh", snap.PVWh)
			b.publishValue("today_bat_charged_wh", snap.BatChargedWh)
			b.publishValue("today_bat_discharged_wh", snap.BatDischargedWh)
			b.publishValue("today_load_wh", snap.LoadWh)
		}
		if snap, ok := b.energy.LifetimeEnergy(); ok {
			b.publishKWh("total_import_kwh", snap.ImportWh)
			b.publishKWh("total_export_kwh", snap.ExportWh)
			b.publishKWh("total_pv_kwh", snap.PVWh)
			b.publishKWh("total_bat_charged_kwh", snap.BatChargedWh)
			b.publishKWh("total_bat_discharged_kwh", snap.BatDischargedWh)
			b.publishKWh("total_load_kwh", snap.LoadWh)
		}
	}

	// ---- MPC plan + price + plan-stale ----
	if b.plan != nil {
		b.publish(b.stateTopic("plan_stale"), []byte(strconv.FormatBool(planStale)), false)
		b.publishPlan()
	}

	// ---- Per-driver ----
	dev := b.discoveryDevice()
	for _, name := range b.driverNames {
		h := b.tel.DriverHealth(name)
		live := h.TelemetryLive()
		if r := b.tel.Get(name, telemetry.DerMeter); r != nil {
			b.publishLive(b.driverTopic(name, "meter_w"), r.SmoothedW, live)
		}
		if r := b.tel.Get(name, telemetry.DerPV); r != nil {
			b.publishLive(b.driverTopic(name, "pv_w"), r.SmoothedW, live)
		}
		if r := b.tel.Get(name, telemetry.DerBattery); r != nil {
			b.publishLive(b.driverTopic(name, "bat_w"), r.SmoothedW, live)
			if r.SoC != nil {
				b.publishLive(b.driverTopic(name, "bat_soc_pct"), units.PercentFromFraction(*r.SoC), live)
			}
		}
		if r := b.tel.Get(name, telemetry.DerV2X); r != nil {
			b.publishLive(b.driverTopic(name, "v2x_w"), r.SmoothedW, live)
			if r.SoC != nil {
				b.publishLive(b.driverTopic(name, "v2x_vehicle_soc_pct"), units.PercentFromFraction(*r.SoC), live)
			}
		}

		// Health: boolean state + rich JSON attributes.
		online := false
		if h != nil {
			online = h.IsOnline()
			attrs := map[string]any{
				"status":             h.Status.String(),
				"consecutive_errors": h.ConsecutiveErrors,
				"last_error":         h.LastError,
				"tick_count":         h.TickCount,
			}
			if h.LastSuccess != nil {
				attrs["last_seen"] = h.LastSuccess.UTC().Format(time.RFC3339)
			}
			if d, err := json.Marshal(attrs); err == nil {
				b.publish(b.driverTopic(name, "health_json"), d, false)
			}
		}
		b.publish(b.driverTopic(name, "online"), []byte(strconv.FormatBool(online)), false)

		// Emit_metric sensors — discover new ones, publish all.
		for _, snap := range b.tel.LatestMetricsByDriver(name) {
			key := name + ":" + snap.Name
			b.mu.Lock()
			_, known := b.announcedMetrics[key]
			if !known {
				b.announcedMetrics[key] = struct{}{}
			}
			b.mu.Unlock()
			if !known {
				b.announceMetric(dev, name, snap.Name, snap.Unit)
			}
			b.publishDriver(name, snap.Name, snap.Value)
		}
	}

	// ---- EV charger readings (DerEV) ----
	// Lazily discovered: on first sighting of a driver we register it with HA.
	for _, r := range b.tel.ReadingsByType(telemetry.DerEV) {
		name := r.Driver
		b.mu.Lock()
		_, known := b.announcedEVDrivers[name]
		if !known {
			b.announcedEVDrivers[name] = struct{}{}
		}
		b.mu.Unlock()
		if !known {
			b.announceEVDriver(dev, name)
		}
		b.publishLive(b.driverTopic(name, "ev_w"), r.SmoothedW, b.tel.DriverHealth(name).TelemetryLive())
		// Publish raw Data as JSON attributes so HA can surface charging_state,
		// charge_limit_pct, and any other fields the driver emits.
		attrs := map[string]any{
			"power_w":    r.SmoothedW,
			"updated_at": r.UpdatedAt.UTC().Format(time.RFC3339),
		}
		if len(r.Data) > 0 {
			var extra map[string]any
			if json.Unmarshal(r.Data, &extra) == nil {
				for k, v := range extra {
					attrs[k] = v
				}
			}
		}
		if d, err := json.Marshal(attrs); err == nil {
			b.publish(b.driverTopic(name, "ev_json"), d, false)
		}
	}

	// ---- Vehicle readings (DerVehicle) ----
	// Vehicle SoC + charging metadata from the vehicle itself (e.g. Tesla BLE).
	for _, r := range b.tel.ReadingsByType(telemetry.DerVehicle) {
		name := r.Driver
		b.mu.Lock()
		_, known := b.announcedVehicleDrivers[name]
		if !known {
			b.announcedVehicleDrivers[name] = struct{}{}
		}
		b.mu.Unlock()
		if !known {
			b.announceVehicleDriver(dev, name)
		}
		if r.SoC != nil {
			b.publishDriver(name, "vehicle_soc_pct", units.PercentFromFraction(*r.SoC))
		}
		if d, err := json.Marshal(vehicleAttrs(r)); err == nil {
			b.publish(b.driverTopic(name, "vehicle_json"), d, false)
		}
	}
}

// vehicleWhereKeys say where the car is and when its cable went in. They are
// for the box's own choice of car, and Home Assistant already knows them from
// its own entities; vehicle_json goes to a broker other clients read.
var vehicleWhereKeys = map[string]bool{"at_site": true, "site_distance_m": true, "plugged_since_ms": true}

// vehicleAttrs is a vehicle reading's vehicle_json: its level in percent and
// the driver's own fields, less where the car is.
func vehicleAttrs(r *telemetry.DerReading) map[string]any {
	attrs := map[string]any{
		"updated_at": r.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if len(r.Data) > 0 {
		var extra map[string]any
		if json.Unmarshal(r.Data, &extra) == nil {
			for k, v := range extra {
				if !vehicleWhereKeys[k] {
					attrs[k] = v
				}
			}
		}
	}
	if r.SoC != nil {
		attrs["soc_pct"] = units.PercentFromFraction(*r.SoC)
	}
	return attrs
}

// announceEVDriver publishes HA discovery for an EV charger reader.
func (b *Bridge) announceEVDriver(dev map[string]any, driver string) {
	msg := b.withAvail(map[string]any{
		"name":                  driver + " EV power",
		"unique_id":             b.driverUniqueID(driver, "_ev_w"),
		"state_topic":           b.driverTopic(driver, "ev_w"),
		"json_attributes_topic": b.driverTopic(driver, "ev_json"),
		"unit_of_measurement":   "W",
		"device_class":          "power",
		"state_class":           "measurement",
		"icon":                  "mdi:car-electric",
		"device":                dev,
	})
	d, _ := json.Marshal(msg)
	b.publish(b.driverDiscoveryTopic("sensor", driver, "ev_w"), d, true)
}

// announceVehicleDriver publishes HA discovery for a vehicle SoC reader.
func (b *Bridge) announceVehicleDriver(dev map[string]any, driver string) {
	msg := b.withAvail(map[string]any{
		"name":                  driver + " vehicle SoC",
		"unique_id":             b.driverUniqueID(driver, "_vehicle_soc"),
		"state_topic":           b.driverTopic(driver, "vehicle_soc_pct"),
		"json_attributes_topic": b.driverTopic(driver, "vehicle_json"),
		"unit_of_measurement":   "%",
		"device_class":          "battery",
		"state_class":           "measurement",
		"icon":                  "mdi:car-electric",
		"device":                dev,
	})
	d, _ := json.Marshal(msg)
	b.publish(b.driverDiscoveryTopic("sensor", driver, "vehicle_soc"), d, true)
}

// publishPlan reads the current MPC plan and publishes:
//   - plan_action: current slot action string (charge/discharge/idle)
//   - plan_json: current slot plus a compact 24 h schedule, bounded so Home
//     Assistant's recorder keeps it (#1296)
//   - plan_schedule_json: the whole horizon with every field, own topic
//   - price_ore: current consumer electricity price (öre/kWh)
//   - price_json: price attributes (spot_ore, cost_ore, reason, ems_mode)
func (b *Bridge) publishPlan() {
	snapshot := buildPlanSnapshot(b.plan.LatestPlan(), time.Now())
	currentAction := snapshot.Action
	cur := snapshot.Current
	curPVW, curLoadW := cur.PVW, cur.LoadW
	curPriceOre, curSpotOre, curCostOre := cur.PriceOre, cur.SpotOre, cur.CostOre
	curReason, curEMSMode := cur.Reason, cur.EMSMode

	b.publishString("plan_action", currentAction)
	// plan_json is the sensor's attribute set and stays under the recorder
	// limit; plan_schedule_json carries the full schedule for MQTT consumers.
	b.publish(b.stateTopic("plan_json"), snapshot.Attributes, false)
	b.publish(b.stateTopic("plan_schedule_json"), snapshot.Schedule, false)

	// Price sensor: standalone value + rich attributes for HA energy dashboard.
	b.publishValue("price_ore", curPriceOre)
	priceAttrs := map[string]any{
		"price_ore": curPriceOre,
		"spot_ore":  curSpotOre,
		"cost_ore":  curCostOre,
		"reason":    curReason,
		"ems_mode":  curEMSMode,
	}
	if d, err := json.Marshal(priceAttrs); err == nil {
		b.publish(b.stateTopic("price_json"), d, false)
	}

	// Predicted PV and load from the current MPC slot — exposed as standalone
	// sensors so HA dashboards can compare forecast vs. actual in real time.
	b.publishValue("pv_w_predicted", curPVW)
	b.publishValue("load_w_predicted", curLoadW)
}

// planActionLabel converts a signed battery power to a human-readable label.
// Mirrors the logic in mpc.actionToSlot.
func planActionLabel(batteryW float64) string {
	if batteryW > 100 {
		return "charge"
	}
	if batteryW < -100 {
		return "discharge"
	}
	return "idle"
}

// ---- Publish helpers ----

func (b *Bridge) publishValue(name string, v float64) {
	b.publish(b.stateTopic(name), []byte(strconv.FormatFloat(v, 'f', 2, 64)), false)
}

// publishKWh sends a Wh total as kWh to the watt-hour. Rounding keeps a
// total that never falls from falling.
func (b *Bridge) publishKWh(name string, wh float64) {
	b.publish(b.stateTopic(name), []byte(strconv.FormatFloat(wh/1000, 'f', 3, 64)), false)
}
func (b *Bridge) publishString(name string, s string) {
	b.publish(b.stateTopic(name), []byte(s), false)
}

// publishLive sends v, or None while its source is not live. HA's numeric
// MQTT sensors ignore an empty payload; None sets them to unknown.
func (b *Bridge) publishLive(topic string, v float64, live bool) {
	if !live {
		b.publish(topic, []byte("None"), false)
		return
	}
	b.publish(topic, []byte(strconv.FormatFloat(v, 'f', 2, 64)), false)
}
func (b *Bridge) publishDriver(driver, field string, v float64) {
	b.publish(b.driverTopic(driver, field), []byte(strconv.FormatFloat(v, 'f', 2, 64)), false)
}
func (b *Bridge) publish(topic string, payload []byte, retained bool) {
	tok := b.client.Publish(topic, 0, retained, payload)
	tok.WaitTimeout(3 * time.Second)
}

// unused import suppressors
var _ = context.Background
