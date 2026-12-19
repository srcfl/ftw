package ocpp

import (
	"encoding/json"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/lorenzodonini/ocpp-go/ocpp1.6/core"
	"github.com/lorenzodonini/ocpp-go/ocpp1.6/types"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Handler implements ocpp1.6/core.CentralSystemHandler. One Handler is shared
// across every connected charger; per-charger state lives in the chargers
// map. All access is mutex-guarded — handler callbacks fire from the OCPP
// library's goroutines.
type Handler struct {
	tel                *telemetry.Store
	heartbeatIntervalS int

	mu       sync.Mutex
	chargers map[string]*chargerState
	// approved is the set of names config adopts: charger ids, and outlet
	// addresses "<id>:<n>" a loadpoint names. A charger none of them names is
	// "pending": it may connect and is visible in Snapshot, but nothing it
	// reports enters telemetry — no DerEV reading, no driver health, no
	// metrics — so it cannot influence dispatch. See SetApprovedIDs.
	approved map[string]bool
	// split holds, per charger, the connectors adopted on their own by an
	// address. A charger with none is one loadpoint, as before.
	split map[string]map[int]bool

	// managed is the approved names a loadpoint names, which FTW orders.
	// bootLimit, set by the Server, holds each at 0 A from its boot until
	// FTW's first order, once the connector statuses after the boot have
	// been quiet for bootLimitSettle. See boot_limit.go.
	managed         map[string]bool
	bootLimit       func(id string)
	bootLimitSettle time.Duration

	nextTxID int

	// vehicleIdentified, when set, fires once per new vehicle identity seen
	// on an APPROVED charger's transaction — main.go uses it to apply the
	// matching vehicle profile (capacity, charging policy) to the loadpoint.
	// The name is the one the loadpoint uses: the outlet address on a split
	// charger. Pending chargers never fire it: quarantine means no influence.
	vehicleIdentified func(name, vehicleID, source string)

	// chargingNeeds, when set, fires on every NotifyEVChargingNeeds an
	// APPROVED charger reports — main.go uses it to size the session on
	// what the car asked for (see charging_needs.go). Pending chargers
	// never fire it, for the same reason they never fire the one above.
	chargingNeeds func(name string, needs ChargingNeeds)

	// identityReported, when set, fires when an APPROVED charger says what
	// it is (BootNotification) — main.go writes its row in the device
	// registry from it. See identity.go.
	identityReported func(ChargerIdentity)
	// later, set by the Server, runs the three callbacks above after the
	// charger's socket lock is released. See boundCall.
	later func(id string, fn func())

	// capabilityProbe, set by the Server, asks a charger which feature
	// profiles it supports (see capabilities.go). Fired from OnConnect and
	// OnBootNotification until the charger answers, then never again.
	capabilityProbe func(id string)
	// probing holds the chargers with a capability request in flight, so
	// the connect and boot triggers — which arrive milliseconds apart, long
	// before any answer — ask once between them rather than twice.
	probing map[string]bool
	// identityProbe asks for a fresh BootNotification; only that message can
	// establish hardware identity on a new socket. See identity_probe.go.
	identityProbe        func(string, Version, func(error)) error
	identityProbeTiming  identityProbeTiming
	identityProbeStopped bool
}

// chargerState is what we accumulate from successive OCPP messages for one
// charge point. Survives the OCPP library's stateless handler invocations.
// What belongs to one outlet — a car, a transaction, a meter — lives in
// outlets; see connectors.go.
type chargerState struct {
	// online is whether the charger currently holds a WebSocket session.
	// Distinct from an outlet's connected, which tracks whether a vehicle is
	// on it. A charger can be online with nothing plugged in, and still
	// needs to accept a default charging profile in that state.
	online           bool
	powerConnectedAt time.Time
	// outlets holds each connector's state by connectorId (1.6) or evseId
	// (2.0.1). Connector 0 is the charge point itself and holds only a meter
	// a charger with more than one outlet reports there.
	outlets map[int]*outletState
	// remainderPublished: a split charger last published a reading under
	// its plain id for the outlets no loadpoint names. The next one goes out
	// even at 0 W, so the earlier value does not linger.
	remainderPublished bool
	// lastAmps is the most recent charge-point-wide per-phase limit this
	// charger accepted. A resume with no rate of its own restores it.
	lastAmps float64
	// lastPhases is the phase count lastAmps named; 0 named none.
	lastPhases int
	// version is the OCPP dialect this charger connected with, which decides
	// how commands are encoded on the way back.
	version Version
	// stoppedTxID is the last stop that matched no outlet. A late meter
	// value for it must not take it up again.
	stoppedTxID int
	// vendor and model come from BootNotification and exist so the UI can
	// label a charger with what it actually is rather than its URL segment.
	// serial is the hardware-stable half of its identity — what the device
	// row is keyed on, when the charger reports one at all. firmware is
	// shown next to them and is otherwise unused.
	vendor   string
	model    string
	serial   string
	firmware string
	// identityCurrent is set only by BootNotification on this connection.
	connectionGeneration  uint64 // process-local socket epoch; never a physical session ID
	identityCurrent       bool
	identityProbeTimer    *time.Timer
	identityProbeEpoch    uint64
	identityProbeAttempts int
	identityProbeAfter    time.Time
	// bootLimitPending marks a boot that may get the 0 A start limit once
	// the status burst after it settles with no car. bootLimitEpoch names
	// the latest settle timer. See boot_limit.go.
	bootLimitPending bool
	bootLimitEpoch   uint64
	// vehicleID is the identity presented when the last transaction on any
	// outlet started: the RFID idTag on 1.6, or a 2.0.1 idToken — where the
	// token type MacAddress (autocharge) or eMAID (ISO 15118) names the
	// actual vehicle rather than a card. vehicleIDSource records which kind
	// it was. Kept after the session ends so the UI can show what was last
	// seen. Each outlet keeps its own as well.
	vehicleID       string
	vehicleIDSource string
	// featureProfiles is the raw capability answer from the probe in
	// capabilities.go (the SupportedFeatureProfiles CSV on 1.6, a
	// synthesized SmartChargingCtrlr line on 2.0.1); empty until one
	// arrived. steerable is the verdict derived from it: nil = never
	// answered, false = telemetry only, true = accepts charging profiles.
	featureProfiles string
	steerable       *bool
	// switchesPhases is ConnectorSwitch3to1PhaseSupported (1.6) or
	// SmartChargingCtrlr.Phases3to1 (2.0.1) as the probe read it. Absent,
	// false or not yet answered: the charger keeps its wired phases.
	switchesPhases bool
	// needs is the last NotifyEVChargingNeeds this charger's car reported
	// (2.0.1 only), nil until one arrives. Kept after the session ends so
	// the UI can show what the last car asked for.
	needs *ChargingNeeds
}

// NewHandler returns a Handler ready to register with a CentralSystem.
// heartbeatIntervalS is what we tell each charger to use in the
// BootNotification confirmation.
func NewHandler(tel *telemetry.Store, heartbeatIntervalS int) *Handler {
	return &Handler{
		tel:                 tel,
		heartbeatIntervalS:  heartbeatIntervalS,
		chargers:            map[string]*chargerState{},
		approved:            map[string]bool{},
		split:               map[string]map[int]bool{},
		probing:             map[string]bool{},
		identityProbeTiming: defaultIdentityProbeTiming,
		nextTxID:            firstTxID(time.Now()),
	}
}

// txIDEpoch keeps clock-based transaction ids far below the 32-bit limit
// many chargers store them in.
var txIDEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// firstTxID starts a run's transaction ids at the seconds since txIDEpoch.
// A charger keeps its transaction id while Core restarts, so a restart must
// not hand that id to another transaction. The start moves on one per
// second, and a home starts far fewer transactions than that.
func firstTxID(now time.Time) int {
	return max(1, int(now.Sub(txIDEpoch)/time.Second))
}

// SetApprovedIDs declares which names are part of the site — the charger ids
// and outlet addresses loadpoints name in config. Everything else that
// connects is quarantined as pending: accepted at the protocol level so the
// operator can see it in the UI and adopt it, but kept out of telemetry so an
// unknown-but-authenticated device cannot fabricate EV load and steer
// dispatch (the DerEV sum suppresses home-battery discharge). Replaces the
// previous set.
//
// Loadpoints hot-reload, so this is called again on every config apply:
// adoption takes effect on the next message from the charger, and a name
// that is no longer published — a removed loadpoint, or a charger that was
// split into outlets — gets a zero reading first, for the same reason
// OnDisconnect pushes one: its last non-zero power must not linger in the
// DerEV sum it is no longer part of.
func (h *Handler) SetApprovedIDs(ids []string) {
	m := make(map[string]bool, len(ids))
	split := map[string]map[int]bool{}
	for _, id := range ids {
		if id == "" {
			continue
		}
		m[id] = true
		if charger, n, ok := parseConnectorAddress(id); ok {
			if split[charger] == nil {
				split[charger] = map[int]bool{}
			}
			split[charger][n] = true
		}
	}
	h.mu.Lock()
	before := map[string]bool{}
	namesBefore := map[string][]string{}
	wasAdopted := map[string]bool{}
	for id := range h.chargers {
		namesBefore[id] = h.namesLocked(id)
		for _, name := range namesBefore[id] {
			before[name] = true
		}
		wasAdopted[id] = h.adoptedLocked(id)
	}
	for name := range h.approved {
		before[name] = true
	}
	h.approved = m
	h.split = split
	after := map[string]bool{}
	// Only an online charger that stays adopted under other names — split
	// into outlets or joined back — publishes again now. Republishing an
	// unchanged charger would stamp its last reading fresh; a newly adopted
	// one joins at its next message, as before.
	var refresh []string
	for id, charger := range h.chargers {
		if wasAdopted[id] && !h.adoptedLocked(id) {
			h.cancelIdentityProbeLocked(charger)
		}
		h.scheduleIdentityProbeLocked(id, charger)
		names := h.namesLocked(id)
		for _, name := range names {
			after[name] = true
		}
		if wasAdopted[id] && charger.online && len(names) > 0 && !slices.Equal(names, namesBefore[id]) {
			refresh = append(refresh, id)
		}
	}
	var revoked []string
	for name := range before {
		if !after[name] && !m[name] {
			revoked = append(revoked, name)
		}
	}
	sort.Strings(revoked)
	h.mu.Unlock()
	for _, name := range revoked {
		blob, _ := json.Marshal(map[string]any{"type": "ev", "w": 0.0, "forecast_power": telemetry.ForecastPowerSample{Version: 1}})
		h.tel.Update(name, telemetry.DerEV, 0, nil, blob)
	}
	if len(revoked) > 0 {
		h.tel.Arrived()
	}
	// A charger that was split or joined publishes under its new names now,
	// not at its next message.
	for _, id := range refresh {
		if s := h.existing(id); s != nil {
			h.pushReading(id, s)
		}
	}
}

// IsApproved reports whether a name — a charger id or an outlet address — is
// on the site allowlist and may therefore feed telemetry and accept commands.
// Pending connectors stay visible in Snapshot but are not adopted.
func (h *Handler) IsApproved(name string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.approved[name]
}

// isApproved reports whether a charger is adopted, as a whole or through any
// of its outlets, and therefore allowed to feed the site model.
func (h *Handler) isApproved(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.adoptedLocked(id)
}

// adoptedLocked: a charger is part of the site when config names it or one of
// its outlets. The caller holds h.mu.
func (h *Handler) adoptedLocked(id string) bool {
	return h.approved[id] || len(h.split[id]) > 0
}

// namesLocked is every telemetry name a charger publishes under: its plain
// id, or on a split charger each named outlet plus the plain id while it
// carries the outlets no loadpoint names. Empty for a pending charger. The
// caller holds h.mu.
func (h *Handler) namesLocked(id string) []string {
	split := h.split[id]
	if len(split) == 0 {
		if h.approved[id] {
			return []string{id}
		}
		return nil
	}
	out := make([]string, 0, len(split)+1)
	for _, n := range sortedConnectors(split) {
		out = append(out, ConnectorAddress(id, n))
	}
	if s := h.chargers[id]; h.approved[id] || (s != nil && s.remainderPublished) {
		out = append(out, id)
	}
	return out
}

// outletNameLocked is the telemetry name outlet n of charger id reports
// under, or "" for a pending charger. The caller holds h.mu.
func (h *Handler) outletNameLocked(id string, n int) string {
	split := h.split[id]
	if split[n] {
		return ConnectorAddress(id, n)
	}
	if len(split) > 0 || h.approved[id] {
		return id
	}
	return ""
}

func sortedConnectors(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// The tel* wrappers are the quarantine choke points: every telemetry write
// for a charger goes through one of them, so a pending charger is dropped
// here once rather than gated at each call site.
// telSuccess records a message from the charger. While an outlet is
// Available, any message also confirms its 0 W.
func (h *Handler) telSuccess(id string) {
	h.telHealth(id)
	h.confirmAvailable(id)
}

// telHealth records a message without confirming the connector status: a
// new socket or a boot says nothing about it until the charger reports.
func (h *Handler) telHealth(id string) {
	h.mu.Lock()
	names := h.namesLocked(id)
	h.mu.Unlock()
	for _, name := range names {
		h.tel.RecordDriverSuccess(name)
	}
}

// telOutletError records an error that belongs to one outlet.
func (h *Handler) telOutletError(id string, n int, msg string) {
	h.mu.Lock()
	name := h.outletNameLocked(id, n)
	h.mu.Unlock()
	if name != "" {
		h.tel.RecordDriverError(name, msg)
	}
}

// telOutletMetric records a metric that belongs to one outlet.
func (h *Handler) telOutletMetric(id string, n int, metric string, v float64, unit string) {
	h.mu.Lock()
	name := h.outletNameLocked(id, n)
	h.mu.Unlock()
	if name != "" {
		h.tel.EmitMetric(name, metric, v, unit, "", "")
	}
}

// SetVehicleIdentified registers the callback fired when a transaction on an
// approved charger presents a new vehicle identity (RFID idTag on 1.6, any
// idToken on 2.0.1). Fired outside the handler lock, with the name the
// outlet's loadpoint uses.
func (h *Handler) SetVehicleIdentified(fn func(name, vehicleID, source string)) {
	h.mu.Lock()
	h.vehicleIdentified = fn
	h.mu.Unlock()
}

// setControlCapability records a capability-probe answer and the verdict
// derived from it. A telemetry-only verdict is worth a warning: the operator
// may be about to bind a charger the planner can never steer.
func (h *Handler) setControlCapability(id, raw string, steerable bool) {
	h.mu.Lock()
	s := h.chargersLocked(id)
	s.featureProfiles = raw
	b := steerable
	s.steerable = &b
	h.mu.Unlock()
	if steerable {
		slog.Info("ocpp: charger supports smart charging", "charger", id, "profiles", raw)
	} else {
		slog.Warn("ocpp: charger declares no smart-charging support — telemetry only, FTW cannot steer it",
			"charger", id, "profiles", raw)
	}
}

// maybeProbeCapability fires the capability probe unless the charger has
// already answered one, or one is in flight. Called from OnConnect and boot
// notifications so a charger that ignores the probe pre-boot gets asked again
// post-boot, and again on every reconnect, until an answer sticks.
func (h *Handler) maybeProbeCapability(id string) {
	h.mu.Lock()
	fn := h.capabilityProbe
	skip := h.chargersLocked(id).steerable != nil || h.probing[id]
	if fn != nil && !skip {
		h.probing[id] = true
	}
	h.mu.Unlock()
	if fn != nil && !skip {
		go fn(id)
	}
}

// probeFinished releases the in-flight marker, whatever the outcome. A probe
// that failed leaves steerable nil, so the next connect asks again.
func (h *Handler) probeFinished(id string) {
	h.mu.Lock()
	delete(h.probing, id)
	h.mu.Unlock()
}

// noteVehicleID records the identity a transaction on outlet n presented and
// fires the vehicleIdentified callback when it is new for that outlet, and at
// the start of every transaction: the same card on the next plug-in names the
// car of that plug-in (docs/cars.md). Quarantine applies: a pending charger's
// identity is stored (the UI shows it so the operator can build a profile
// from it) but never fires the callback.
func (h *Handler) noteVehicleID(id string, n int, vehicleID, source string, started bool) {
	if vehicleID == "" {
		return
	}
	h.mu.Lock()
	s := h.chargersLocked(id)
	o := s.outletLocked(n)
	changed := o.vehicleID != vehicleID
	o.vehicleID = vehicleID
	o.vehicleIDSource = source
	s.vehicleID = vehicleID
	s.vehicleIDSource = source
	fn := h.vehicleIdentified
	name := h.outletNameLocked(id, n)
	h.mu.Unlock()
	if (changed || started) && name != "" && fn != nil {
		h.callback(id, func() { fn(name, vehicleID, source) })
	}
}

// state returns the per-charger state, creating it lazily on first sight.
func (h *Handler) state(id string) *chargerState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.chargersLocked(id)
}

// existing returns the charger's state, or nil when it was never seen.
func (h *Handler) existing(id string) *chargerState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.chargers[id]
}

// Snapshot returns a copy of all charger states for /api/status etc.
func (h *Handler) Snapshot() map[string]ChargerView {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]ChargerView, len(h.chargers))
	for id, s := range h.chargers {
		agg := s.aggregate()
		v := ChargerView{
			Online:          s.online,
			Connected:       agg.connected,
			Charging:        agg.charging,
			PowerW:          agg.lastPowerW,
			SessionWh:       agg.sessionMeterWh,
			TxID:            agg.transactionID,
			Version:         string(s.version),
			LastAmps:        s.lastAmps,
			Vendor:          s.vendor,
			Model:           s.model,
			Serial:          s.serial,
			Firmware:        s.firmware,
			Pending:         !h.adoptedLocked(id),
			VehicleID:       s.vehicleID,
			VehicleIDSource: s.vehicleIDSource,
			FeatureProfiles: s.featureProfiles,
		}
		if s.steerable != nil {
			b := *s.steerable
			v.Steerable = &b
		}
		if s.needs != nil {
			n := *s.needs
			v.ChargingNeeds = &n
		}
		for _, n := range s.outletNumbers() {
			o := s.outlets[n]
			v.Connectors = append(v.Connectors, ConnectorView{
				Connector:       n,
				Address:         ConnectorAddress(id, n),
				Connected:       o.connected,
				Charging:        o.charging,
				PowerW:          o.lastPowerW,
				SessionWh:       o.sessionMeterWh,
				TxID:            o.transactionID,
				LastAmps:        o.lastAmps,
				VehicleID:       o.vehicleID,
				VehicleIDSource: o.vehicleIDSource,
				Adopted:         h.split[id][n],
			})
		}
		out[id] = v
	}
	return out
}

// ChargerView is the public snapshot of a charger's state. The top-level
// readings are the whole charger: the sum of its outlets.
type ChargerView struct {
	// Online is the WebSocket session; Connected is a vehicle on any
	// connector. A charger is usually online long before it is connected.
	Online    bool    `json:"online"`
	Connected bool    `json:"connected"`
	Charging  bool    `json:"charging"`
	PowerW    float64 `json:"power_w"`
	SessionWh float64 `json:"session_wh"`
	TxID      int     `json:"tx_id"`
	// Version is the OCPP dialect ("1.6" or "2.0.1"); empty until known.
	Version string `json:"version,omitempty"`
	// LastAmps is the last non-zero charge-point-wide per-phase limit the
	// charger accepted — what a resume would restore, not necessarily what
	// is flowing now.
	LastAmps float64 `json:"last_amps,omitempty"`
	Vendor   string  `json:"vendor,omitempty"`
	Model    string  `json:"model,omitempty"`
	// Serial is the hardware-stable half of the charger's identity, and
	// what its /api/devices row is keyed on. Empty when the charger
	// reports none — plenty do not.
	Serial   string `json:"serial,omitempty"`
	Firmware string `json:"firmware,omitempty"`
	// Pending is set when no charger entry (loadpoint) names this id or
	// one of its outlets. A pending charger is visible here but quarantined
	// from the site: its telemetry is withheld from dispatch until an
	// operator adopts it.
	Pending bool `json:"pending,omitempty"`
	// VehicleID is the identity the current/last transaction presented —
	// an RFID idTag on 1.6 (names the card), a MacAddress/eMAID idToken on
	// 2.0.1 (names the car). VehicleIDSource says which kind.
	VehicleID       string `json:"vehicle_id,omitempty"`
	VehicleIDSource string `json:"vehicle_id_source,omitempty"`
	// FeatureProfiles is the charger's raw capability answer (see
	// capabilities.go); Steerable the verdict: absent = charger never
	// answered the probe, false = telemetry only, true = accepts charging
	// profiles.
	FeatureProfiles string `json:"feature_profiles,omitempty"`
	Steerable       *bool  `json:"steerable,omitempty"`
	// ChargingNeeds is the last thing the car itself asked for, when it
	// said (2.0.1 NotifyEVChargingNeeds). Absent on 1.6, which has no such
	// message, and on any session the EV did not negotiate.
	ChargingNeeds *ChargingNeeds `json:"charging_needs,omitempty"`
	// Connectors is each outlet the charger has reported, in order.
	Connectors []ConnectorView `json:"connectors,omitempty"`
}

// OnConnect / OnDisconnect are wired by the Server to the OCPP library's
// connection callbacks, not part of CoreHandler.
func (h *Handler) OnConnect(id string) {
	if h.isApproved(id) {
		slog.Info("OCPP charger connected", "charger", id)
	} else {
		slog.Info("OCPP charger connected as pending — no charger entry names it, telemetry withheld",
			"charger", id)
	}
	s := h.state(id)
	h.mu.Lock()
	s.online = true
	s.powerConnectedAt = time.Now().Truncate(time.Second)
	s.connectionGeneration++
	for _, o := range s.outlets {
		o.connectedKnown = false
		o.charging = false
		o.clearMeasuredPower()
	}
	s.identityCurrent = false
	s.bootLimitPending = false
	s.featureProfiles = ""
	s.steerable = nil
	h.cancelIdentityProbeLocked(s)
	s.identityProbeAttempts = 0
	h.scheduleIdentityProbeLocked(id, s)
	h.mu.Unlock()
	h.pushReading(id, s)
	h.telHealth(id)
	h.maybeProbeCapability(id)
}

func (h *Handler) OnDisconnect(id string) {
	slog.Info("OCPP charger disconnected", "charger", id)
	s := h.state(id)
	h.mu.Lock()
	// A probe in flight when the socket dropped may never get its callback,
	// which would leave the marker set and block every future probe. The
	// reconnect is exactly when we want to ask again, so clear it here.
	delete(h.probing, id)
	s.online = false
	s.identityCurrent = false
	s.bootLimitPending = false
	h.cancelIdentityProbeLocked(s)
	for _, o := range s.outlets {
		o.connectedKnown = false
		o.charging = false
		o.clearMeasuredPower()
	}
	h.mu.Unlock()
	// Push a zero so the dispatch clamp releases — otherwise the last known
	// non-zero w would survive until staleness kicks in.
	h.pushReading(id, s)
}

// ---- core.CentralSystemHandler ----

func (h *Handler) OnBootNotification(id string, req *core.BootNotificationRequest) (*core.BootNotificationConfirmation, error) {
	// 1.6 has two serial fields. chargePointSerialNumber is the current
	// one; chargeBoxSerialNumber is deprecated in the spec and still what
	// a good deal of shipped firmware fills in, so fall back to it rather
	// than lose the only hardware-stable identity a charger will give us.
	serial := req.ChargePointSerialNumber
	if serial == "" {
		serial = req.ChargeBoxSerialNumber
	}
	slog.Info("OCPP boot",
		"charger", id,
		"vendor", req.ChargePointVendor,
		"model", req.ChargePointModel,
		"serial", serial,
		"fw", req.FirmwareVersion)
	s := h.state(id)
	h.mu.Lock()
	s.vendor = req.ChargePointVendor
	s.model = req.ChargePointModel
	s.serial = serial
	s.identityCurrent = true
	h.cancelIdentityProbeLocked(s)
	s.firmware = req.FirmwareVersion
	h.mu.Unlock()
	h.noteIdentity(id)
	h.telHealth(id)
	h.maybeProbeCapability(id)
	h.maybeSendBootLimit(id)
	return core.NewBootNotificationConfirmation(
		types.NewDateTime(time.Now()),
		h.heartbeatIntervalS,
		core.RegistrationStatusAccepted,
	), nil
}

func (h *Handler) OnHeartbeat(id string, _ *core.HeartbeatRequest) (*core.HeartbeatConfirmation, error) {
	h.telSuccess(id)
	return core.NewHeartbeatConfirmation(types.NewDateTime(time.Now())), nil
}

// confirmAvailable publishes the 0 W of each Available outlet again at the
// time of a message from the charger. telSuccess calls it for both dialects.
func (h *Handler) confirmAvailable(id string) {
	s := h.state(id)
	h.mu.Lock()
	now := time.Now()
	confirmed := false
	for _, n := range s.outletNumbers() {
		if s.outlets[n].confirmAvailablePower(now, s.online) {
			confirmed = true
		}
	}
	h.mu.Unlock()
	if confirmed {
		h.pushReading(id, s)
	}
}

func (h *Handler) OnAuthorize(id string, req *core.AuthorizeRequest) (*core.AuthorizeConfirmation, error) {
	// Phase 1: auto-authorize every tag. RFID gating is a Phase 2 feature
	// alongside RemoteStartTransaction.
	slog.Debug("OCPP authorize", "charger", id, "tag", req.IdTag)
	h.confirmAvailable(id)
	return core.NewAuthorizationConfirmation(
		types.NewIdTagInfo(types.AuthorizationStatusAccepted),
	), nil
}

func (h *Handler) OnDataTransfer(id string, req *core.DataTransferRequest) (*core.DataTransferConfirmation, error) {
	// Vendor-specific extensions — accept gracefully but do nothing.
	slog.Debug("OCPP DataTransfer ignored", "charger", id, "vendor", req.VendorId)
	h.confirmAvailable(id)
	return core.NewDataTransferConfirmation(core.DataTransferStatusUnknownVendorId), nil
}

// statusTargetsLocked picks the outlets a status for connector n applies to.
// Connector 0 is the charge point itself: Unavailable and Faulted there cover
// every outlet; any other status there is an outlet's only on a single-socket
// charger, where the two cannot be told apart. The caller holds h.mu.
func (h *Handler) statusTargetsLocked(id string, s *chargerState, n int, wholeCharger bool) []int {
	if n > 0 {
		return []int{n}
	}
	if wholeCharger {
		known := map[int]bool{}
		for _, k := range s.outletNumbers() {
			known[k] = true
		}
		for k := range h.split[id] {
			known[k] = true
		}
		if len(known) == 0 {
			known[1] = true
		}
		return sortedConnectors(known)
	}
	if k, o := h.soleOutletLocked(id, s); o != nil {
		return []int{k}
	}
	return nil
}

func (h *Handler) OnStatusNotification(id string, req *core.StatusNotificationRequest) (*core.StatusNotificationConfirmation, error) {
	// Connector 0 is the charge point itself. Its Available, sent at boot and
	// on reconnect, says the controller is up, not that a cable is out.
	// Unavailable and Faulted there cover every connector.
	if req.ConnectorId == 0 && req.Status == core.ChargePointStatusAvailable {
		slog.Info("OCPP status", "charger", id, "connector", req.ConnectorId, "status", req.Status)
		h.telSuccess(id)
		return core.NewStatusNotificationConfirmation(), nil
	}
	s := h.state(id)
	wholeCharger := req.Status == core.ChargePointStatusUnavailable || req.Status == core.ChargePointStatusFaulted
	h.mu.Lock()
	targets := h.statusTargetsLocked(id, s, req.ConnectorId, wholeCharger)
	now := time.Now()
	for _, n := range targets {
		s.outletLocked(n).applyStatus16(req.Status, now, statusTime(req.Timestamp))
	}
	h.mu.Unlock()

	if len(targets) == 0 {
		slog.Info("OCPP status for the whole charger not applied to an outlet",
			"charger", id, "connector", req.ConnectorId, "status", req.Status)
	}
	if req.Status == core.ChargePointStatusFaulted {
		for _, n := range targets {
			h.telOutletMetric(id, n, "ev_fault", 1, "")
		}
		slog.Warn("OCPP charger faulted", "charger", id, "connector", req.ConnectorId, "errorCode", req.ErrorCode, "info", req.Info)
	}
	slog.Info("OCPP status",
		"charger", id, "connector", req.ConnectorId, "status", req.Status)

	h.pushReading(id, s)
	h.telSuccess(id)
	h.resolveBootLimit(id)
	return core.NewStatusNotificationConfirmation(), nil
}

// applyStatus16 applies one 1.6 connector status. The caller holds h.mu.
func (o *outletState) applyStatus16(status core.ChargePointStatus, now, at time.Time) {
	o.connectedKnown = true
	if status != core.ChargePointStatusAvailable {
		o.leaveAvailable()
	}
	switch status {
	case core.ChargePointStatusAvailable:
		o.connected = false
		o.charging = false
		o.holdAvailablePower(now, at)
	case core.ChargePointStatusUnavailable:
		// Out of service, maybe broken: no evidence that nothing flows.
		o.connected = false
		o.charging = false
		o.clearMeasuredPower()
	case core.ChargePointStatusPreparing,
		core.ChargePointStatusFinishing,
		core.ChargePointStatusSuspendedEV,
		core.ChargePointStatusSuspendedEVSE,
		core.ChargePointStatusReserved:
		o.connected = true
		o.charging = false
		o.holdIdlePower(now, at)
	case core.ChargePointStatusCharging:
		o.connected = true
		o.startDrawing()
	case core.ChargePointStatusFaulted:
		o.connected = true
		o.charging = false
		o.clearMeasuredPower()
	}
}

// meterTargetLocked picks the outlet a meter value belongs to: the one running
// the transaction it names, else its connector. Connector 0 is the charge
// point total: a single-socket charger's one outlet, else kept on its own
// (station is true then) and never attributed to an outlet. The caller holds
// h.mu.
func (h *Handler) meterTargetLocked(id string, s *chargerState, connector int, txID *int) (n int, o *outletState, station bool) {
	if txID != nil {
		if n, o := s.outletForTxLocked(*txID); o != nil {
			return n, o, false
		}
	}
	if connector > 0 {
		return connector, s.outletLocked(connector), false
	}
	if n, o := h.soleOutletLocked(id, s); o != nil {
		return n, o, false
	}
	return stationConnector, s.outletLocked(stationConnector), true
}

func (h *Handler) OnMeterValues(id string, req *core.MeterValuesRequest) (*core.MeterValuesConfirmation, error) {
	s := h.state(id)
	h.mu.Lock()
	_, o, station := h.meterTargetLocked(id, s, req.ConnectorId, req.TransactionId)
	received := time.Now()
	for _, mv := range req.MeterValue {
		measured := received
		if mv.Timestamp != nil {
			measured = mv.Timestamp.Time
		}
		var samples []powerSample
		for _, sv := range mv.SampledValue {
			measurand := sv.Measurand
			// OCPP 1.6 default measurand if unspecified.
			if measurand == "" {
				measurand = types.MeasurandEnergyActiveImportRegister
			}
			val, err := strconv.ParseFloat(sv.Value, 64)
			// ParseFloat accepts "NaN" and "Inf". Taken up as a start
			// reading, one would spoil every later session value.
			if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
				continue
			}
			switch measurand {
			case types.MeasurandPowerActiveImport:
				if sv.Unit != "" && sv.Unit != types.UnitOfMeasureW && sv.Unit != types.UnitOfMeasureKW {
					continue
				}
				if sv.Unit == types.UnitOfMeasureKW {
					val *= 1000
				}
				samples = append(samples, powerSample{w: val, phase: string(sv.Phase)})
			case types.MeasurandEnergyActiveImportRegister:
				// A per-phase register is one phase's share, not the total.
				if sv.Phase != "" {
					continue
				}
				if sv.Unit == types.UnitOfMeasureKWh {
					val *= 1000
				}
				if !station && o.transactionID < 0 && req.TransactionId != nil {
					h.takeUpTransactionLocked(id, s, o, *req.TransactionId, val)
				}
				if o.transactionID >= 0 {
					o.meterSession(val)
				}
			}
		}
		if w, ok := meterPowerW(samples); ok {
			o.recordPower(w, measured, received, s.powerConnectedAt)
			s.meterCancelsBootLimitLocked(nil, w)
		}
	}
	s.meterCancelsBootLimitLocked(req.TransactionId, 0)
	h.mu.Unlock()

	h.pushReading(id, s)
	h.telSuccess(id)
	return core.NewMeterValuesConfirmation(), nil
}

// takeUpTransactionLocked adopts a transaction that started before this run:
// the charger kept it, and its meter values name it, while Core restarted.
// The start meter reading went with the old process, so session energy
// counts from this first reading. The caller holds h.mu.
func (h *Handler) takeUpTransactionLocked(id string, s *chargerState, o *outletState, txID int, meterWh float64) {
	if txID <= 0 || s.wasStoppedLocked(txID) {
		return
	}
	o.transactionID = txID
	o.sessionStartMeterWh = meterWh
	o.sessionStartKnown = true
	o.sessionMeterWh = 0
	h.nextTxID = max(h.nextTxID, txID+1)
	slog.Info("OCPP running transaction taken up", "charger", id, "txid", txID, "meter_wh", meterWh)
}

// meterSession counts session energy from an energy register reading. When
// the start register is unknown, this reading becomes it. The caller holds
// h.mu.
func (o *outletState) meterSession(wh float64) {
	if !o.sessionStartKnown {
		o.sessionStartMeterWh = wh
		o.sessionStartKnown = true
	}
	o.sessionMeterWh = wh - o.sessionStartMeterWh
}

func (h *Handler) OnStartTransaction(id string, req *core.StartTransactionRequest) (*core.StartTransactionConfirmation, error) {
	h.mu.Lock()
	txID := h.nextTxID
	h.nextTxID++
	s := h.chargersLocked(id)
	n := req.ConnectorId
	if n <= 0 {
		// A transaction runs on an outlet; connector 0 here is a firmware
		// quirk, and only a single-socket charger can be read past it.
		n = 1
		if k, o := h.soleOutletLocked(id, s); o != nil {
			n = k
		}
	}
	o := s.outletLocked(n)
	o.transactionID = txID
	o.sessionStartMeterWh = float64(req.MeterStart)
	o.sessionStartKnown = true
	o.sessionMeterWh = 0
	o.connected = true
	o.connectedKnown = true
	o.leaveAvailable()
	o.startDrawing()
	h.mu.Unlock()

	slog.Info("OCPP transaction started",
		"charger", id, "connector", n, "txid", txID, "tag", req.IdTag, "meter_start_wh", req.MeterStart)
	// The 1.6 idTag names the RFID card that started the session — the
	// closest thing to a vehicle identity this dialect has.
	h.noteVehicleID(id, n, req.IdTag, "rfid", true)
	h.pushReading(id, s)
	h.telSuccess(id)
	return core.NewStartTransactionConfirmation(
		types.NewIdTagInfo(types.AuthorizationStatusAccepted),
		txID,
	), nil
}

func (h *Handler) OnStopTransaction(id string, req *core.StopTransactionRequest) (*core.StopTransactionConfirmation, error) {
	s := h.state(id)
	h.mu.Lock()
	n, o := s.outletForTxLocked(req.TransactionId)
	if o == nil {
		// A stop for a transaction no outlet runs, such as a queued stop
		// from before a restart, must not end a running one.
		if s.anyTransaction() {
			h.mu.Unlock()
			slog.Warn("OCPP stop for another transaction ignored",
				"charger", id, "txid", req.TransactionId)
			h.telSuccess(id)
			return core.NewStopTransactionConfirmation(), nil
		}
		// No transaction runs at all. On a single-socket charger the stop
		// is that outlet's; on a charger with more, which outlet it ended
		// on is unknown, so only the id is remembered.
		s.stoppedTxID = req.TransactionId
		n, o = h.soleOutletLocked(id, s)
		if o == nil {
			h.mu.Unlock()
			slog.Info("OCPP stop for an unknown transaction", "charger", id, "txid", req.TransactionId)
			h.telSuccess(id)
			return core.NewStopTransactionConfirmation(), nil
		}
	}
	// With no start and no meter value seen for the transaction, MeterStop is
	// only the meter's lifetime total, not the session's energy.
	known := o.transactionID >= 0
	sessionWh := o.sessionMeterWh
	if known {
		sessionWh = float64(req.MeterStop) - o.sessionStartMeterWh
	}
	o.stoppedTxID = req.TransactionId
	o.transactionID = -1
	o.charging = false
	// A charger may report Available before the stop. The car is gone then.
	if !o.available {
		o.clearMeasuredPower()
	}
	o.sessionMeterWh = sessionWh
	h.mu.Unlock()

	slog.Info("OCPP transaction stopped",
		"charger", id, "connector", n, "txid", req.TransactionId,
		"session_wh", sessionWh, "reason", req.Reason)
	h.pushReading(id, s)
	if known {
		h.telOutletMetric(id, n, "ev_session_wh", sessionWh, "Wh")
	}
	h.telSuccess(id)
	return core.NewStopTransactionConfirmation(), nil
}

// chargersLocked is the same as state(id) but assumes h.mu is already held.
func (h *Handler) chargersLocked(id string) *chargerState {
	s, ok := h.chargers[id]
	if !ok {
		s = &chargerState{}
		h.chargers[id] = s
	}
	return s
}

// evReading is one DerEV reading for one telemetry name.
type evReading struct {
	name string
	w    float64
	data map[string]any
}

// pushReading pushes the current state as DerEV readings: one for the whole
// charger, or on a split charger one per named outlet plus the plain id for
// the rest. The dispatch clamp (control/dispatch.go) sums all DerEV readings
// into state.EVChargingW every tick — so the charger's power immediately
// suppresses home battery discharge.
func (h *Handler) pushReading(id string, s *chargerState) {
	h.mu.Lock()
	readings := h.readingsLocked(id, s)
	h.mu.Unlock()
	if len(readings) == 0 {
		// Pending charger: visible in Snapshot, absent from the site model.
		return
	}
	for _, r := range readings {
		blob, _ := json.Marshal(r.data)
		h.tel.Update(r.name, telemetry.DerEV, r.w, nil, blob)
	}
	// A charger sends its readings unpolled; this is its poll's end.
	h.tel.Arrived()
}

// readingsLocked builds the readings pushReading publishes. The caller holds
// h.mu.
func (h *Handler) readingsLocked(id string, s *chargerState) []evReading {
	split := h.split[id]
	if len(split) == 0 {
		if !h.approved[id] {
			return nil
		}
		return []evReading{readingFor(id, s, s.aggregate())}
	}
	out := make([]evReading, 0, len(split)+1)
	for _, n := range sortedConnectors(split) {
		v := *newOutlet()
		if o := s.outlets[n]; o != nil {
			v = *o
		}
		out = append(out, readingFor(ConnectorAddress(id, n), s, v))
	}
	// What the named outlets do not carry still counts against the site:
	// a car on an outlet no loadpoint names, or a total the charger meters
	// only on connector 0.
	rest := s.combine(func(n int) bool { return !split[n] })
	if h.approved[id] || rest.lastPowerW > 0 || s.remainderPublished {
		out = append(out, readingFor(id, s, rest))
		s.remainderPublished = h.approved[id] || rest.lastPowerW > 0
	}
	return out
}

// readingFor is one DerEV reading for a view of the charger.
func readingFor(name string, s *chargerState, v outletState) evReading {
	v.forecastPower.Version = 1
	data := map[string]any{
		"type":                  "ev",
		"w":                     v.lastPowerW,
		"charging":              v.charging,
		"session_wh":            v.sessionMeterWh,
		"forecast_power":        v.forecastPower,
		"connection_generation": s.connectionGeneration,
	}
	if s.online && v.connectedKnown {
		data["connected"] = v.connected
	} else {
		// A socket transition says nothing about the physical cable. Keep
		// the zero out of manual-command acknowledgements in both clients.
		data["connection_unknown"] = true
		data["is_online"] = false
		data["state_label"] = "Waiting for charger connection status"
	}
	return evReading{name: name, w: v.lastPowerW, data: data}
}

// powerSample is one Power.Active.Import after unit conversion. An empty phase
// is the charger total; anything else is one phase of that total.
type powerSample struct {
	w     float64
	phase string
}

// meterPowerW picks one watts value for a MeterValue: the unphased total when
// present, otherwise the sum of finite, non-negative phase samples.
func meterPowerW(samples []powerSample) (float64, bool) {
	var total, sum float64
	hasTotal, hasPhase := false, false
	for _, s := range samples {
		if math.IsNaN(s.w) || math.IsInf(s.w, 0) || s.w < 0 {
			continue
		}
		if s.phase == "" {
			total = s.w
			hasTotal = true
		} else {
			sum += s.w
			hasPhase = true
		}
	}
	if hasTotal {
		return total, true
	}
	if hasPhase {
		return sum, true
	}
	return 0, false
}

// meterClockAhead is how far ahead of Core's clock a charger may stamp a
// sample. A charger without good time runs a few seconds off; one far ahead
// has a wrong clock, and its stamps say nothing.
const meterClockAhead = 5 * time.Second

// meterClockBehind is how long before its socket opened a sample may be
// stamped. A charger that was offline sends the samples it kept, hours old,
// and after a restart Core holds no newer one to compare with.
const meterClockBehind = 30 * time.Second

// recordPower is the shared accept rule for forecast and dispatch lastPowerW.
// Present, unphased-or-summed, finite, >= 0, newer than the last accepted
// sample on the charger's clock, not far ahead of Core's and not from well
// before this socket (since). A sample stamped ahead counts as taken on
// arrival, so it never looks newer than it is. The caller holds h.mu.
func (o *outletState) recordPower(w float64, measured, received, since time.Time) bool {
	if math.IsNaN(w) || math.IsInf(w, 0) || w < 0 || measured.IsZero() || measured.After(received.Add(meterClockAhead)) || measured.Before(since.Add(-meterClockBehind)) || measured.UnixMilli() <= o.meterAtMS {
		return false
	}
	o.lastPowerW = w
	o.metered = true
	o.meterAtMS = measured.UnixMilli()
	measuredAtMS := min(measured.UnixMilli(), received.UnixMilli())
	o.forecastPower = telemetry.ForecastPowerSample{Version: 1, Known: true, Watts: w, MeasuredAtMS: measuredAtMS, ReceivedAtMS: received.UnixMilli()}
	return true
}

// statusTime is the charger's own time of a status, when it sent one.
func statusTime(t *types.DateTime) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.Time
}

// holdAvailablePower records the 0 W of an empty connector. A meter sample
// the charger took before the status cannot bring back the car's draw; a
// newer one wins. The gate uses the charger's clock, so a clock that runs
// behind Core's does not reject the next session's samples. The status may be
// as far ahead as a sample may. Without a status time the gate stays where it
// was. The caller holds h.mu.
func (o *outletState) holdAvailablePower(now, at time.Time) {
	ms := now.UnixMilli()
	o.available = true
	o.lastPowerW = 0
	if !at.IsZero() {
		o.meterAtMS = max(o.meterAtMS, min(at.UnixMilli(), now.Add(meterClockAhead).UnixMilli()))
	}
	o.forecastPower = telemetry.ForecastPowerSample{Version: 1, Known: true, Watts: 0, MeasuredAtMS: ms, ReceivedAtMS: ms}
}

// holdIdlePower records the 0 W of a connector whose status says no energy
// flows: OCPP 1.6 defines Preparing, SuspendedEV, SuspendedEVSE, Finishing
// and Reserved so. A charger sends its status when it changes, but its
// meter values only every sample interval, often 10 s: without this, the
// car's last draw stood until then, while the site meter already showed it
// gone, and Home use went below zero. A meter sample taken before the
// status cannot bring the draw back; a newer one wins. Unlike Available,
// a later message does not confirm the zero: it ages out unless the meter
// reports. The caller holds h.mu.
func (o *outletState) holdIdlePower(now, at time.Time) {
	o.lastPowerW = 0
	if !at.IsZero() {
		o.meterAtMS = max(o.meterAtMS, min(at.UnixMilli(), now.Add(meterClockAhead).UnixMilli()))
	}
	ms := now.UnixMilli()
	o.forecastPower = telemetry.ForecastPowerSample{Version: 1, Known: true, Watts: 0, MeasuredAtMS: ms, ReceivedAtMS: ms}
}

// startDrawing marks the outlet charging. Coming from a status that said no
// energy flows, the 0 W is no longer evidence: the car's draw is unknown
// until the meter reports. The caller holds h.mu.
func (o *outletState) startDrawing() {
	if !o.charging && o.forecastPower.Watts == 0 {
		o.forecastPower.Known = false
	}
	o.charging = true
}

// confirmAvailablePower moves a 0 W reading to now while the connector stays
// Available on a live socket. A meter that read more than 0 W is not
// confirmed; it ages out. At most once a second. The caller holds h.mu.
func (o *outletState) confirmAvailablePower(now time.Time, online bool) bool {
	ms := now.UnixMilli()
	if !o.available || !online || !o.connectedKnown || !o.forecastPower.Known || o.forecastPower.Watts != 0 || ms-o.forecastPower.MeasuredAtMS < 1000 {
		return false
	}
	o.forecastPower.MeasuredAtMS, o.forecastPower.ReceivedAtMS = ms, ms
	return true
}

// leaveAvailable ends the hold when a car may be there. A 0 W reading is no
// longer evidence then; power is unknown until the meter reports. The caller
// holds h.mu.
func (o *outletState) leaveAvailable() {
	if !o.available {
		return
	}
	o.available = false
	if o.forecastPower.Watts == 0 {
		o.forecastPower.Known = false
	}
}

// clearMeasuredPower zeros dispatch watts without recording a measured sample.
func (o *outletState) clearMeasuredPower() {
	o.lastPowerW = 0
	o.forecastPower.Known = false
	o.available = false
}
