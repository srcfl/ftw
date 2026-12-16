package ocpp

// OCPP 2.0.1 CSMS handlers.
//
// These translate 2.0.1 messages into the same charger state and DerEV
// telemetry the 1.6 handlers produce, so everything downstream — dispatch, the
// loadpoint controller, control commands — is unaware of which dialect a
// charger speaks.
//
// The shapes differ more than the names suggest:
//
//   - Start/StopTransaction collapse into a single TransactionEvent with a
//     Started / Updated / Ended trigger, and the transaction id is a string
//     rather than an int.
//   - StatusNotification reports per-EVSE connector status with a different
//     enum, and no longer carries the "charging" meaning — that now comes from
//     the transaction event.
//   - Meter samples arrive inside TransactionEvent as well as in MeterValues.
//
// Everything not needed to meter and steer a charger is acknowledged and
// dropped. Accepting a message we ignore is correct here: refusing it would
// make the charger retry forever.

import (
	"log/slog"
	"math"
	"time"

	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/authorization"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/availability"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/meter"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/provisioning"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/transactions"
	types201 "github.com/lorenzodonini/ocpp-go/ocpp2.0.1/types"
)

// handlerV201 adapts a Handler to the 2.0.1 CSMS interfaces. It owns no state
// of its own — everything lands in the shared Handler.
type handlerV201 struct {
	*Handler
}

// ---- provisioning.CSMSHandler ----

func (h *handlerV201) OnBootNotification(id string, req *provisioning.BootNotificationRequest) (*provisioning.BootNotificationResponse, error) {
	vendor, model, serial := "", "", ""
	if req != nil {
		vendor = req.ChargingStation.VendorName
		model = req.ChargingStation.Model
		serial = req.ChargingStation.SerialNumber
	}
	slog.Info("OCPP boot",
		"charger", id, "version", Version201,
		"vendor", vendor, "model", model, "serial", serial)

	s := h.state(id)
	h.mu.Lock()
	s.vendor = vendor
	s.model = model
	s.serial = serial
	s.identityCurrent = true
	h.cancelIdentityProbeLocked(s)
	if req != nil && req.ChargingStation.FirmwareVersion != "" {
		s.firmware = req.ChargingStation.FirmwareVersion
	}
	h.mu.Unlock()
	h.setVersion(id, Version201)
	h.noteIdentity(id)
	h.telHealth(id)
	h.maybeSendBootLimit(id)

	return provisioning.NewBootNotificationResponse(
		types201.NewDateTime(time.Now()),
		h.heartbeatIntervalS,
		provisioning.RegistrationStatusAccepted,
	), nil
}

// OnNotifyReport carries variable inventory. FTW does not model charger
// configuration, so this is acknowledged and dropped.
func (h *handlerV201) OnNotifyReport(id string, _ *provisioning.NotifyReportRequest) (*provisioning.NotifyReportResponse, error) {
	h.telSuccess(id)
	return provisioning.NewNotifyReportResponse(), nil
}

// ---- availability.CSMSHandler ----

func (h *handlerV201) OnHeartbeat(id string, _ *availability.HeartbeatRequest) (*availability.HeartbeatResponse, error) {
	h.telSuccess(id)
	return availability.NewHeartbeatResponse(*types201.NewDateTime(time.Now())), nil
}

// OnStatusNotification maps 2.0.1 connector status onto the same
// connected/charging pair the 1.6 path produces.
//
// Unlike 1.6 there is no Charging status here — occupancy is all this tells us,
// and whether energy is actually flowing comes from the transaction event.
//
// The outlet is the EVSE. EVSE 0 is the station: Unavailable and Faulted there
// cover every EVSE, as connector 0 does on 1.6.
func (h *handlerV201) OnStatusNotification(id string, req *availability.StatusNotificationRequest) (*availability.StatusNotificationResponse, error) {
	s := h.state(id)
	wholeCharger := req.ConnectorStatus == availability.ConnectorStatusUnavailable ||
		req.ConnectorStatus == availability.ConnectorStatusFaulted
	var at time.Time
	if req.Timestamp != nil {
		at = req.Timestamp.Time
	}
	h.mu.Lock()
	targets := h.statusTargetsLocked(id, s, req.EvseID, wholeCharger)
	now := time.Now()
	for _, n := range targets {
		s.outletLocked(n).applyStatusV201(req.ConnectorStatus, now, at)
	}
	faulted := req.ConnectorStatus == availability.ConnectorStatusFaulted
	h.mu.Unlock()

	slog.Info("OCPP status",
		"charger", id, "version", Version201,
		"evse", req.EvseID, "connector", req.ConnectorID, "status", req.ConnectorStatus)

	if faulted {
		for _, n := range targets {
			h.telOutletError(id, n, "ocpp: connector faulted")
		}
	} else {
		h.telSuccess(id)
	}
	h.pushReading(id, s)
	h.resolveBootLimit(id)
	return availability.NewStatusNotificationResponse(), nil
}

// applyStatusV201 applies one 2.0.1 connector status. The caller holds h.mu.
func (o *outletState) applyStatusV201(status availability.ConnectorStatus, now, at time.Time) {
	o.connectedKnown = true
	if status != availability.ConnectorStatusAvailable {
		o.leaveAvailable()
	}
	switch status {
	case availability.ConnectorStatusAvailable:
		o.connected = false
		o.charging = false
		o.holdAvailablePower(now, at)
	case availability.ConnectorStatusUnavailable:
		o.connected = false
		o.charging = false
		o.clearMeasuredPower()
	case availability.ConnectorStatusOccupied, availability.ConnectorStatusReserved:
		o.connected = true
	case availability.ConnectorStatusFaulted:
		// Matches the 1.6 path: a faulted connector still has a cable in it,
		// so it stays connected while charging stops.
		o.connected = true
		o.charging = false
		o.clearMeasuredPower()
	}
}

// ---- transactions.CSMSHandler ----

// OnTransactionEvent replaces 1.6's StartTransaction, StopTransaction and much
// of MeterValues. The trigger says which of those it stands in for.
func (h *handlerV201) OnTransactionEvent(id string, req *transactions.TransactionEventRequest) (*transactions.TransactionEventResponse, error) {
	s := h.state(id)

	// Meter samples ride along with every event type.
	energyWh, hasEnergy := sampledEnergyV201(req.MeterValue)

	h.mu.Lock()
	n, o := h.transactionOutletLocked(id, s, req)
	if o == nil {
		h.mu.Unlock()
		slog.Warn("OCPP transaction event names no EVSE on a charger with several; not applied",
			"charger", id, "version", Version201, "event", req.EventType,
			"transaction", req.TransactionInfo.TransactionID)
		h.telSuccess(id)
		return transactions.NewTransactionEventResponse(), nil
	}
	ref := req.TransactionInfo.TransactionID
	known := o.transactionID >= 0
	ended := req.EventType == transactions.TransactionEventEnded
	if ended && known && o.transactionRef != ref {
		// An end for another transaction, such as a queued one from before a
		// restart, must not end the running one.
		h.mu.Unlock()
		slog.Warn("OCPP end of another transaction ignored",
			"charger", id, "version", Version201, "evse", n, "transaction", ref)
		h.telSuccess(id)
		return transactions.NewTransactionEventResponse(), nil
	}
	if req.EventType == transactions.TransactionEventUpdated && !known && ref != "" && ref == o.endedRef {
		// A late update must not open a transaction that has ended.
		h.mu.Unlock()
		slog.Warn("OCPP update of an ended transaction ignored",
			"charger", id, "version", Version201, "evse", n, "transaction", ref)
		h.telSuccess(id)
		return transactions.NewTransactionEventResponse(), nil
	}
	acceptedPower := false
	if !ended {
		// A live transaction may mean a car, unless it says none is there.
		if req.TransactionInfo.ChargingState != transactions.ChargingStateIdle {
			o.leaveAvailable()
		}
		acceptedPower = o.recordPowerV201(req.MeterValue, time.Now(), s.powerConnectedAt)
	}
	switch req.EventType {
	case transactions.TransactionEventStarted:
		h.beginTransactionLocked(o, ref)
		o.connected = true
		o.connectedKnown = true
		o.charging = true

	case transactions.TransactionEventUpdated:
		// The charger kept a transaction while Core restarted.
		if !known && ref != "" {
			h.beginTransactionLocked(o, ref)
			slog.Info("OCPP running transaction taken up",
				"charger", id, "version", Version201, "evse", n, "transaction", ref)
		}
		o.connected = true
		o.connectedKnown = true
		// A zero power sample during a live transaction is a genuine pause,
		// not a missing reading. Energy/current without power keeps last watts.
		if acceptedPower {
			o.charging = o.lastPowerW > 0
		}
	}
	if hasEnergy && o.transactionID >= 0 {
		o.meterSession(energyWh)
	}
	if ended {
		o.transactionID = -1
		o.transactionRef = ""
		o.endedRef = ref
		o.charging = false
		// Available may come first; the car has gone then.
		if !o.available {
			o.clearMeasuredPower()
		}
	}

	powerW := o.lastPowerW
	sessionWh := o.sessionMeterWh
	h.mu.Unlock()

	slog.Info("OCPP transaction event",
		"charger", id, "version", Version201, "evse", n,
		"event", req.EventType, "seq", req.SequenceNo, "w", powerW)

	// 2.0.1 idTokens can name the actual vehicle: MacAddress is autocharge,
	// eMAID is ISO 15118 Plug & Charge. Cards (ISO14443/ISO15693) still
	// only name the card. The token may ride on any event type.
	if req.IDToken != nil {
		h.noteVehicleID(id, n, req.IDToken.IdToken, string(req.IDToken.Type),
			req.EventType == transactions.TransactionEventStarted)
	}
	h.pushReading(id, s)
	// An end for a transaction Core never saw carries only the meter's
	// lifetime register.
	if ended && known {
		h.telOutletMetric(id, n, "ev_session_wh", sessionWh, "Wh")
	}
	h.telSuccess(id)

	return transactions.NewTransactionEventResponse(), nil
}

// transactionOutletLocked picks the EVSE a transaction event belongs to: the
// one already running that transaction, else the EVSE the event names (the
// first event of a transaction must name it). A single-socket charger that
// names none gets its one outlet. nil when the charger has several and the
// event says which neither way. The caller holds h.mu.
func (h *handlerV201) transactionOutletLocked(id string, s *chargerState, req *transactions.TransactionEventRequest) (int, *outletState) {
	if n, o := s.outletForRefLocked(req.TransactionInfo.TransactionID); o != nil {
		return n, o
	}
	if req.Evse != nil && req.Evse.ID > 0 {
		return req.Evse.ID, s.outletLocked(req.Evse.ID)
	}
	return h.soleOutletLocked(id, s)
}

// beginTransactionLocked gives outlet o the 2.0.1 transaction ref. Its start
// register is unknown until the first energy reading. The caller holds h.mu.
func (h *handlerV201) beginTransactionLocked(o *outletState, ref string) {
	// The shared state keeps an int id for the 1.6 path, so record presence
	// that way and keep the real string id alongside.
	h.nextTxID++
	o.transactionID = h.nextTxID
	o.transactionRef = ref
	o.sessionStartKnown = false
	o.sessionMeterWh = 0
}

// ---- meter.CSMSHandler ----

// OnMeterValues outside a transaction. EVSE 0 is the station's main meter:
// on a station with several EVSEs it is not attributed to one.
func (h *handlerV201) OnMeterValues(id string, req *meter.MeterValuesRequest) (*meter.MeterValuesResponse, error) {
	s := h.state(id)
	energyWh, hasEnergy := sampledEnergyV201(req.MeterValue)

	h.mu.Lock()
	_, o, _ := h.meterTargetLocked(id, s, req.EvseID, nil)
	o.recordPowerV201(req.MeterValue, time.Now(), s.powerConnectedAt)
	if hasEnergy && o.transactionID >= 0 {
		o.meterSession(energyWh)
	}
	h.mu.Unlock()

	h.pushReading(id, s)
	h.telSuccess(id)
	return meter.NewMeterValuesResponse(), nil
}

// ---- authorization.CSMSHandler ----

// OnAuthorize accepts every token. FTW is a home energy manager, not an access
// control system: the charger is behind the operator's own front door, and
// refusing here would only stop them charging. Matches the 1.6 path.
func (h *handlerV201) OnAuthorize(id string, _ *authorization.AuthorizeRequest) (*authorization.AuthorizeResponse, error) {
	h.telSuccess(id)
	return authorization.NewAuthorizationResponse(types201.IdTokenInfo{
		Status: types201.AuthorizationStatusAccepted,
	}), nil
}

// sampledEnergyV201 pulls the active-import energy register out of a 2.0.1
// meter value set, in Wh. Power goes through recordPowerV201 so a missing
// measurand cannot write 0 W.
//
// 2.0.1 always states the measurand, so unlike 1.6 there is no default to
// assume. hasEnergy distinguishes "no energy sample in this batch" from a
// genuine zero reading, which matters because session energy is a difference
// against the transaction's starting register. A per-phase register is one
// phase's share, not the total.
func sampledEnergyV201(values []types201.MeterValue) (energyWh float64, hasEnergy bool) {
	for _, mv := range values {
		for _, sv := range mv.SampledValue {
			if sv.Measurand != types201.MeasurandEnergyActiveImportRegister || sv.Phase != "" {
				continue
			}
			energyWh = scaledV201(sv)
			hasEnergy = true
		}
	}
	return energyWh, hasEnergy
}

// scaledV201 is a 2.0.1 sample in W or Wh: kW and kWh count 1000, and the
// unit's multiplier is a power of ten. An absent unit means W or Wh.
func scaledV201(sv types201.SampledValue) float64 {
	v := sv.Value
	u := sv.UnitOfMeasure
	if u == nil {
		return v
	}
	if u.Unit == "kW" || u.Unit == "kWh" {
		v *= 1000
	}
	if u.Multiplier != nil {
		v *= math.Pow10(*u.Multiplier)
	}
	return v
}

func (o *outletState) recordPowerV201(values []types201.MeterValue, received, since time.Time) bool {
	accepted := false
	for _, mv := range values {
		var samples []powerSample
		for _, sv := range mv.SampledValue {
			if sv.Measurand != types201.MeasurandPowerActiveImport {
				continue
			}
			if u := sv.UnitOfMeasure; u != nil && u.Unit != "" && u.Unit != "W" && u.Unit != "kW" {
				continue
			}
			samples = append(samples, powerSample{w: scaledV201(sv), phase: string(sv.Phase)})
		}
		w, ok := meterPowerW(samples)
		if !ok {
			continue
		}
		measured := mv.Timestamp.Time
		if measured.IsZero() {
			measured = received
		}
		if o.recordPower(w, measured, received, since) {
			accepted = true
		}
	}
	return accepted
}
