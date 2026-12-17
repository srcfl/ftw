package ocpp

// Connectors of one charge point.
//
// A dual-outlet charger is one charge point: one WebSocket, one identity,
// connector 1 and 2 on 1.6 (EVSE 1 and 2 on 2.0.1). Connector 0 (EVSE 0) is
// the charge point itself. FTW keeps the state of each outlet apart, so two
// cars on one box keep their own status, transaction, meter and limit.
//
// A loadpoint names one outlet as "<charger id>:<connector>", the way a CTEK
// Modbus loadpoint names one outlet's driver instance. A loadpoint that names
// the plain charger id gets the whole charger as before: the sum of its
// outlets, steered by one charge-point-wide limit.
//
// Telemetry follows the names. A split charger publishes one reading per
// named outlet, and the plain id carries what the named outlets do not, so the
// EV readings still add up to what the box draws and dispatch never misses a
// car on an outlet no loadpoint names.

import (
	"strconv"
	"strings"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// maxConnector bounds the connector a name may address. Home chargers have one
// or two; anything past this is a typo, not an outlet.
const maxConnector = 32

// stationConnector is connector 0 (1.6) or EVSE 0 (2.0.1): the charge point.
const stationConnector = 0

// ConnectorAddress returns the name of one outlet of a charger, as a loadpoint
// names it.
func ConnectorAddress(chargerID string, connector int) string {
	return chargerID + ":" + strconv.Itoa(connector)
}

// ChargerOf returns the charger id an outlet address names, or name itself.
func ChargerOf(name string) string {
	id, _, _ := parseConnectorAddress(name)
	return id
}

// parseConnectorAddress reads "<charger id>:<connector>". ok is false for a plain
// charger id, which names the whole charger.
func parseConnectorAddress(name string) (chargerID string, connector int, ok bool) {
	i := strings.LastIndexByte(name, ':')
	if i <= 0 || i == len(name)-1 {
		return name, 0, false
	}
	n, err := strconv.Atoi(name[i+1:])
	if err != nil || n < 1 || n > maxConnector || strconv.Itoa(n) != name[i+1:] {
		return name, 0, false
	}
	return name[:i], n, true
}

// resolveLocked maps a name to its charger and connector. A charger that
// dialled in with a name that looks like an address keeps it: the exact
// charger wins. Connector 0 means the whole charger. The caller holds h.mu.
func (h *Handler) resolveLocked(name string) (chargerID string, connector int) {
	if _, ok := h.chargers[name]; ok {
		return name, 0
	}
	if id, n, ok := parseConnectorAddress(name); ok {
		return id, n
	}
	return name, 0
}

// Connector reports the connector a loadpoint name addresses, or 0 when the
// name means the whole charger.
func (h *Handler) Connector(name string) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, n := h.resolveLocked(name)
	return n
}

// outletState is one connector's share of a charger's state: what is plugged
// in, the transaction on it, its meter and the limit FTW gave it.
type outletState struct {
	connected bool
	// connectedKnown: a physical status arrived for this outlet on the
	// current socket.
	connectedKnown bool
	charging       bool
	transactionID  int
	// transactionRef is the 2.0.1 transaction id, a string; empty on 1.6.
	transactionRef string
	// stoppedTxID is the last transaction this outlet stopped. A late meter
	// value for it must not take it up again.
	stoppedTxID int
	// endedRef is the same for 2.0.1: the last transaction that ended here.
	endedRef            string
	sessionStartMeterWh float64
	sessionMeterWh      float64
	lastPowerW          float64
	forecastPower       telemetry.ForecastPowerSample
	// sessionStartKnown: sessionStartMeterWh holds the transaction's start
	// register. A 2.0.1 start may carry none.
	sessionStartKnown bool
	// meterAtMS is the newest meter sample time accepted. A heartbeat moves
	// forecastPower's time to Core's clock; this gate stays on the meter's.
	meterAtMS int64
	// metered: a power sample was ever accepted here. A charger that meters
	// its outlets is summed from them; one that meters only connector 0
	// reports its total there.
	metered bool
	// available: the outlet reported Available on this socket. With no
	// vehicle no current flows, so its power is a known 0 W. OCPP reports a
	// status change when it happens, so any later message from the charger
	// confirms the reading.
	available bool
	// lastAmps is the most recent per-phase limit this outlet accepted when
	// a loadpoint names it. A resume with no rate of its own restores it.
	lastAmps float64
	// lastPhases is the phase count lastAmps named; 0 named none.
	lastPhases int
	// vehicleID is the identity presented when the current/last transaction
	// on this outlet started.
	vehicleID       string
	vehicleIDSource string
}

func newOutlet() *outletState { return &outletState{transactionID: -1} }

// outletLocked returns connector n's state, creating it on first sight. The
// caller holds h.mu.
func (s *chargerState) outletLocked(n int) *outletState {
	if s.outlets == nil {
		s.outlets = map[int]*outletState{}
	}
	o := s.outlets[n]
	if o == nil {
		o = newOutlet()
		s.outlets[n] = o
	}
	return o
}

// outletNumbers lists the charger's outlets in order, connector 0 excluded.
func (s *chargerState) outletNumbers() []int {
	var out []int
	for n := 1; n <= maxConnector; n++ {
		if _, ok := s.outlets[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

// soleOutletLocked is where a connector-0 message goes on a charger with one
// outlet: there the charge point total is that outlet. It returns nil when
// the charger has, or a loadpoint names, more than one outlet: a total is not
// one car's. Before any outlet reports, a single-socket charger is assumed,
// as FTW always did. The caller holds h.mu.
func (h *Handler) soleOutletLocked(id string, s *chargerState) (int, *outletState) {
	known := map[int]bool{}
	for _, n := range s.outletNumbers() {
		known[n] = true
	}
	for n := range h.split[id] {
		known[n] = true
	}
	switch len(known) {
	case 0:
		return 1, s.outletLocked(1)
	case 1:
		for n := range known {
			return n, s.outletLocked(n)
		}
	}
	return 0, nil
}

// outletForTxLocked finds the outlet running 1.6 transaction txID.
func (s *chargerState) outletForTxLocked(txID int) (int, *outletState) {
	for _, n := range s.outletNumbers() {
		if o := s.outlets[n]; o.transactionID == txID {
			return n, o
		}
	}
	return 0, nil
}

// outletForRefLocked finds the outlet running 2.0.1 transaction ref.
func (s *chargerState) outletForRefLocked(ref string) (int, *outletState) {
	if ref == "" {
		return 0, nil
	}
	for _, n := range s.outletNumbers() {
		if o := s.outlets[n]; o.transactionRef == ref {
			return n, o
		}
	}
	return 0, nil
}

// anyTransaction reports whether any outlet runs a transaction.
func (s *chargerState) anyTransaction() bool {
	for _, n := range s.outletNumbers() {
		if s.outlets[n].transactionID >= 0 {
			return true
		}
	}
	return false
}

// anyConnected reports whether any outlet has a car.
func (s *chargerState) anyConnected() bool {
	for _, n := range s.outletNumbers() {
		if s.outlets[n].connected {
			return true
		}
	}
	return false
}

// wasStoppedLocked reports whether txID already stopped on this charger.
func (s *chargerState) wasStoppedLocked(txID int) bool {
	if txID == s.stoppedTxID {
		return true
	}
	for _, o := range s.outlets {
		if o.stoppedTxID == txID {
			return true
		}
	}
	return false
}

// combine folds outlets into one view: the whole charger, or the outlets no
// loadpoint names. include picks the outlets; connector 0 is included when
// include(0) is true.
//
// Power is the sum of the included outlets when the charger meters its
// outlets. A charger that meters only connector 0 reports its total there;
// that total goes to whichever view includes connector 0, and reads 0 W once
// every outlet is Available.
func (s *chargerState) combine(include func(int) bool) outletState {
	v := outletState{transactionID: -1}
	numbers := s.outletNumbers()
	outletsMetered := false
	for _, n := range numbers {
		if s.outlets[n].metered {
			outletsMetered = true
		}
	}
	var parts []*outletState
	for _, n := range numbers {
		if !include(n) {
			continue
		}
		o := s.outlets[n]
		v.connected = v.connected || o.connected
		v.connectedKnown = v.connectedKnown || o.connectedKnown
		v.charging = v.charging || o.charging
		v.available = v.available || o.available
		if v.transactionID < 0 && o.transactionID >= 0 {
			v.transactionID = o.transactionID
			v.transactionRef = o.transactionRef
		}
		v.sessionMeterWh += o.sessionMeterWh
		parts = append(parts, o)
	}

	station := s.outlets[stationConnector]
	if !outletsMetered && station != nil && station.metered && include(stationConnector) {
		allAvailable := len(numbers) > 0
		for _, n := range numbers {
			allAvailable = allAvailable && s.outlets[n].available
		}
		if allAvailable {
			// Every outlet holds a known 0 W, so the total is 0 W too.
			v.lastPowerW = 0
			v.forecastPower = s.outlets[numbers[0]].forecastPower
			for _, n := range numbers[1:] {
				v.forecastPower = joinForecast(v.forecastPower, s.outlets[n].forecastPower)
			}
			return v
		}
		v.lastPowerW = station.lastPowerW
		v.forecastPower = station.forecastPower
		return v
	}

	// An outlet with no car, no transaction and no reading adds nothing.
	// Only when every outlet is like that does the view stay unknown.
	var live []*outletState
	for _, o := range parts {
		if o.connected || o.transactionID >= 0 || o.available || o.forecastPower.Known || o.lastPowerW > 0 {
			live = append(live, o)
		}
	}
	if len(live) == 0 {
		live = parts
	}
	for i, o := range live {
		v.lastPowerW += o.lastPowerW
		if i == 0 {
			v.forecastPower = o.forecastPower
		} else {
			v.forecastPower = joinForecast(v.forecastPower, o.forecastPower)
		}
	}
	return v
}

// joinForecast adds two power samples. The sum is known only when both are,
// and as old as the older one.
func joinForecast(a, b telemetry.ForecastPowerSample) telemetry.ForecastPowerSample {
	out := telemetry.ForecastPowerSample{Version: 1, Known: a.Known && b.Known, Watts: a.Watts + b.Watts}
	out.MeasuredAtMS = min(a.MeasuredAtMS, b.MeasuredAtMS)
	out.ReceivedAtMS = min(a.ReceivedAtMS, b.ReceivedAtMS)
	return out
}

// aggregate is the whole charger as one outlet: what a plain charger id
// reports.
func (s *chargerState) aggregate() outletState {
	return s.combine(func(int) bool { return true })
}

// ConnectorView is the public snapshot of one outlet.
type ConnectorView struct {
	// Connector is the 1.6 connectorId or the 2.0.1 evseId.
	Connector int `json:"connector"`
	// Address is what a loadpoint names to steer this outlet alone.
	Address   string  `json:"address"`
	Connected bool    `json:"connected"`
	Charging  bool    `json:"charging"`
	PowerW    float64 `json:"power_w"`
	SessionWh float64 `json:"session_wh"`
	TxID      int     `json:"tx_id"`
	// LastAmps is the last non-zero limit this outlet accepted as its own.
	LastAmps        float64 `json:"last_amps,omitempty"`
	VehicleID       string  `json:"vehicle_id,omitempty"`
	VehicleIDSource string  `json:"vehicle_id_source,omitempty"`
	// Adopted is set when a loadpoint names this outlet.
	Adopted bool `json:"adopted,omitempty"`
}
