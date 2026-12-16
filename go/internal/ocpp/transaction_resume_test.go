package ocpp

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/lorenzodonini/ocpp-go/ocpp1.6/core"
	"github.com/lorenzodonini/ocpp-go/ocpp1.6/types"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/availability"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/transactions"
	types201 "github.com/lorenzodonini/ocpp-go/ocpp2.0.1/types"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// restartedHandler is Core just after a restart: a fresh handler and an
// adopted charger that reconnected while its car kept charging.
func restartedHandler(t *testing.T, tel *telemetry.Store, ids ...string) *Handler {
	t.Helper()
	h := NewHandler(tel, 60)
	h.SetApprovedIDs(ids)
	for _, id := range ids {
		h.OnConnect(id)
		h.OnStatusNotification(id, &core.StatusNotificationRequest{ConnectorId: 1, Status: core.ChargePointStatusCharging})
	}
	return h
}

func meterRegister(h *Handler, id string, tx int, wh string) {
	h.OnMeterValues(id, &core.MeterValuesRequest{ConnectorId: 1, TransactionId: &tx, MeterValue: []types.MeterValue{{
		Timestamp:    types.NewDateTime(time.Now()),
		SampledValue: []types.SampledValue{{Value: wh, Measurand: types.MeasurandEnergyActiveImportRegister, Unit: types.UnitOfMeasureWh}},
	}}})
}

func readingSessionWh(t *testing.T, tel *telemetry.Store, id string) float64 {
	t.Helper()
	r := tel.Get(id, telemetry.DerEV)
	if r == nil {
		t.Fatalf("no EV reading for %s", id)
	}
	var d struct {
		SessionWh float64 `json:"session_wh"`
	}
	if err := json.Unmarshal(r.Data, &d); err != nil {
		t.Fatal(err)
	}
	return d.SessionWh
}

// The charger keeps its transaction while Core restarts and goes on sending
// meter values for it. Core takes the transaction up from the first of them,
// so session energy counts again instead of staying at 0 until unplug.
func TestOCPP16PicksUpRunningTransactionAfterRestart(t *testing.T) {
	tel := telemetry.NewStore()
	h := restartedHandler(t, tel, "charger")

	meterRegister(h, "charger", 41, "15200")
	meterRegister(h, "charger", 41, "15700")

	if v := h.Snapshot()["charger"]; v.TxID != 41 || v.SessionWh != 500 {
		t.Fatalf("after restart: tx %d, session %.0f Wh; want tx 41, 500 Wh", v.TxID, v.SessionWh)
	}
	if got := readingSessionWh(t, tel, "charger"); got != 500 {
		t.Fatalf("reading session_wh = %.0f, want 500", got)
	}

	h.OnStopTransaction("charger", &core.StopTransactionRequest{TransactionId: 41, MeterStop: 15900})
	if v := h.Snapshot()["charger"]; v.TxID != -1 || v.SessionWh != 700 {
		t.Fatalf("after stop: tx %d, session %.0f Wh; want tx -1, 700 Wh", v.TxID, v.SessionWh)
	}
}

// A stop for a transaction Core never saw start carries only the meter's
// lifetime total. That is not the session's energy.
func TestOCPP16StopOfUnseenTransactionKeepsLifetimeMeterOut(t *testing.T) {
	tel := telemetry.NewStore()
	h := restartedHandler(t, tel, "charger")

	h.OnStopTransaction("charger", &core.StopTransactionRequest{TransactionId: 41, MeterStop: 1234567})

	if v := h.Snapshot()["charger"]; v.SessionWh != 0 {
		t.Fatalf("session_wh = %.0f, want 0: MeterStop is the lifetime register", v.SessionWh)
	}
}

// A late meter value for a transaction that has stopped must not start it
// again: session energy would fall to 0 while the car is still plugged in.
func TestOCPP16StoppedTransactionIsNotTakenUpAgain(t *testing.T) {
	tel := telemetry.NewStore()
	h := restartedHandler(t, tel, "charger")
	conf, err := h.OnStartTransaction("charger", &core.StartTransactionRequest{ConnectorId: 1, IdTag: "tag", MeterStart: 1000})
	if err != nil {
		t.Fatal(err)
	}
	h.OnStopTransaction("charger", &core.StopTransactionRequest{TransactionId: conf.TransactionId, MeterStop: 8500})

	meterRegister(h, "charger", conf.TransactionId, "8500")

	if v := h.Snapshot()["charger"]; v.TxID != -1 || v.SessionWh != 7500 {
		t.Fatalf("tx %d, session %.0f Wh; want tx -1, 7500 Wh", v.TxID, v.SessionWh)
	}
}

// Every transaction id goes to one transaction, across restarts too.
func TestOCPP16TransactionIDsDoNotRepeatAfterRestart(t *testing.T) {
	tel := telemetry.NewStore()
	before := restartedHandler(t, tel, "a", "b")
	old, err := before.OnStartTransaction("a", &core.StartTransactionRequest{ConnectorId: 1, IdTag: "tag", MeterStart: 100})
	if err != nil {
		t.Fatal(err)
	}
	if old.TransactionId == 1 {
		t.Fatalf("first id after a start is 1, which every earlier run also handed out")
	}

	// Core restarts within the same second. Charger a reports its running
	// transaction; then b starts one.
	after := restartedHandler(t, tel, "a", "b")
	meterRegister(after, "a", old.TransactionId, "400")
	next, err := after.OnStartTransaction("b", &core.StartTransactionRequest{ConnectorId: 1, IdTag: "tag", MeterStart: 0})
	if err != nil {
		t.Fatal(err)
	}
	if next.TransactionId == old.TransactionId {
		t.Fatalf("b got transaction id %d, which a still holds", next.TransactionId)
	}
}

// A run starts its ids at the seconds since txIDEpoch, so a later run starts
// above the ids an earlier one used unless it started more transactions than
// it ran seconds.
func TestOCPP16FirstTransactionID(t *testing.T) {
	t0 := time.Date(2026, 10, 21, 13, 1, 49, 0, time.UTC)
	if firstTxID(t0.Add(20*time.Second))-firstTxID(t0) != 20 {
		t.Fatalf("ids do not move on one per second")
	}
	if got := firstTxID(time.Unix(0, 0)); got != 1 {
		t.Fatalf("clock before the epoch: first id %d, want 1", got)
	}
	if got := firstTxID(time.Date(2090, 1, 1, 0, 0, 0, 0, time.UTC)); got >= math.MaxInt32 {
		t.Fatalf("first id %d in 2090 does not fit the 32 bits chargers store it in", got)
	}
}

// Core restarts while the charger is in transaction 42. The car finishes
// while still plugged in. The stop carries the meter's lifetime register, so
// the session must count from the reading the transaction was taken up at.
func TestOCPP16StopAfterRestartReportsSessionNotLifetimeRegister(t *testing.T) {
	tel := telemetry.NewStore()
	h := restartedHandler(t, tel, "charger")

	meterRegister(h, "charger", 42, "12345000")
	h.OnStatusNotification("charger", &core.StatusNotificationRequest{ConnectorId: 1, Status: core.ChargePointStatusSuspendedEV})
	h.OnStopTransaction("charger", &core.StopTransactionRequest{TransactionId: 42, MeterStop: 12345678, Reason: core.ReasonEVDisconnected})
	h.OnStatusNotification("charger", &core.StatusNotificationRequest{ConnectorId: 1, Status: core.ChargePointStatusFinishing})

	if got := readingSessionWh(t, tel, "charger"); got != 678 {
		t.Fatalf("reading session_wh = %.0f, want 678", got)
	}
	if m, _, ok := tel.LatestMetric("charger", "ev_session_wh"); !ok || m != 678 {
		t.Fatalf("ev_session_wh metric = %v (ok %v), want 678", m, ok)
	}
}

// A stop that names another transaction than the running one leaves the
// running one alone.
func TestOCPP16StopForAnotherTransactionKeepsTheRunningOne(t *testing.T) {
	tel := telemetry.NewStore()
	h := restartedHandler(t, tel, "charger")
	conf, err := h.OnStartTransaction("charger", &core.StartTransactionRequest{ConnectorId: 1, IdTag: "card", MeterStart: 1000})
	if err != nil {
		t.Fatal(err)
	}
	meterRegister(h, "charger", conf.TransactionId, "3000")

	if _, err := h.OnStopTransaction("charger", &core.StopTransactionRequest{TransactionId: 999, MeterStop: 9_000_000}); err != nil {
		t.Fatal(err)
	}

	v := h.Snapshot()["charger"]
	if v.TxID != conf.TransactionId || v.SessionWh != 2000 || !v.Charging {
		t.Fatalf("tx %d, session %.0f Wh, charging %v; want tx %d, 2000 Wh, charging",
			v.TxID, v.SessionWh, v.Charging, conf.TransactionId)
	}
	if _, _, ok := tel.LatestMetric("charger", "ev_session_wh"); ok {
		t.Fatal("ev_session_wh recorded for a stop of another transaction")
	}
}

// A NaN or Inf register must not become the start reading of a taken-up
// transaction. The next finite reading starts the session instead.
func TestOCPP16NonFiniteRegisterIsNotTakenUp(t *testing.T) {
	for _, bad := range []string{"NaN", "Inf", "-Inf"} {
		t.Run(bad, func(t *testing.T) {
			tel := telemetry.NewStore()
			h := restartedHandler(t, tel, "charger")

			meterRegister(h, "charger", 41, bad)
			if v := h.Snapshot()["charger"]; v.TxID != -1 {
				t.Fatalf("tx %d taken up from a %s register", v.TxID, bad)
			}
			meterRegister(h, "charger", 41, "15200")
			meterRegister(h, "charger", 41, "15700")

			if got := readingSessionWh(t, tel, "charger"); got != 500 {
				t.Fatalf("reading session_wh = %.0f, want 500", got)
			}
		})
	}
}

// restartedHandlerV201 is restartedHandler for a 2.0.1 charger with a car on
// EVSE 1.
func restartedHandlerV201(t *testing.T, tel *telemetry.Store, id string) *handlerV201 {
	t.Helper()
	h := NewHandler(tel, 60)
	h.SetApprovedIDs([]string{id})
	h.OnConnect(id)
	h.setVersion(id, Version201)
	v := &handlerV201{h}
	v.OnStatusNotification(id, &availability.StatusNotificationRequest{EvseID: 1, ConnectorID: 1, ConnectorStatus: availability.ConnectorStatusOccupied})
	return v
}

// transactionEvent sends a 2.0.1 TransactionEvent for transaction ref on EVSE
// 1, with an energy register reading when wh is not negative.
func transactionEvent(v *handlerV201, id string, event transactions.TransactionEvent, ref string, wh float64) {
	req := &transactions.TransactionEventRequest{EventType: event, Evse: &types201.EVSE{ID: 1},
		TransactionInfo: transactions.Transaction{TransactionID: ref, ChargingState: transactions.ChargingStateCharging}}
	if wh >= 0 {
		req.MeterValue = []types201.MeterValue{{Timestamp: *types201.NewDateTime(time.Now()), SampledValue: []types201.SampledValue{
			{Value: wh, Measurand: types201.MeasurandEnergyActiveImportRegister},
		}}}
	}
	v.OnTransactionEvent(id, req)
}

// The meter value on Started is optional in 2.0.1. Without it the start
// register is unknown, and the first register sent becomes the start.
func TestOCPP201StartedWithoutRegisterCountsFromFirstSample(t *testing.T) {
	tel := telemetry.NewStore()
	v := restartedHandlerV201(t, tel, "charger")

	transactionEvent(v, "charger", transactions.TransactionEventStarted, "A", -1)
	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "A", 12345000)
	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "A", 12345400)
	if got := readingSessionWh(t, tel, "charger"); got != 400 {
		t.Fatalf("reading session_wh = %.0f, want 400", got)
	}

	transactionEvent(v, "charger", transactions.TransactionEventEnded, "A", 12345900)
	if m, _, ok := tel.LatestMetric("charger", "ev_session_wh"); !ok || m != 900 {
		t.Fatalf("ev_session_wh metric = %v (ok %v), want 900", m, ok)
	}
}

// Core restarts while the charger is in transaction A. Core takes A up from
// the first event that names it and counts energy from that reading, so the
// end reports the session, not the lifetime register.
func TestOCPP201PicksUpRunningTransactionAfterRestart(t *testing.T) {
	tel := telemetry.NewStore()
	v := restartedHandlerV201(t, tel, "charger")

	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "A", 15200)
	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "A", 15700)
	if s := v.Snapshot()["charger"]; s.TxID < 0 || s.SessionWh != 500 {
		t.Fatalf("after restart: tx %d, session %.0f Wh; want a transaction, 500 Wh", s.TxID, s.SessionWh)
	}

	transactionEvent(v, "charger", transactions.TransactionEventEnded, "A", 15900)
	if s := v.Snapshot()["charger"]; s.TxID != -1 || s.SessionWh != 700 {
		t.Fatalf("after end: tx %d, session %.0f Wh; want tx -1, 700 Wh", s.TxID, s.SessionWh)
	}
	if m, _, ok := tel.LatestMetric("charger", "ev_session_wh"); !ok || m != 700 {
		t.Fatalf("ev_session_wh metric = %v (ok %v), want 700", m, ok)
	}
}

// A charger that was offline can send an update after the end. It must not
// open the ended transaction again. The next transaction counts as usual.
func TestOCPP201EndedTransactionIsNotTakenUpAgain(t *testing.T) {
	tel := telemetry.NewStore()
	v := restartedHandlerV201(t, tel, "charger")
	transactionEvent(v, "charger", transactions.TransactionEventStarted, "A", 1000)
	transactionEvent(v, "charger", transactions.TransactionEventEnded, "A", 3000)

	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "A", 2500)
	if s := v.Snapshot()["charger"]; s.TxID != -1 || s.SessionWh != 2000 || s.Charging {
		t.Fatalf("after a late update: tx %d, session %.0f Wh, charging %v; want tx -1, 2000 Wh, not charging", s.TxID, s.SessionWh, s.Charging)
	}

	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "B", 3000)
	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "B", 3400)
	if s := v.Snapshot()["charger"]; s.TxID < 0 || s.SessionWh != 400 {
		t.Fatalf("next transaction: tx %d, session %.0f Wh; want a transaction, 400 Wh", s.TxID, s.SessionWh)
	}
}

// An end for a transaction Core never saw carries only the meter's lifetime
// total. That is not the session's energy.
func TestOCPP201EndOfUnseenTransactionKeepsLifetimeMeterOut(t *testing.T) {
	tel := telemetry.NewStore()
	v := restartedHandlerV201(t, tel, "charger")

	transactionEvent(v, "charger", transactions.TransactionEventEnded, "A", 1234567)

	if s := v.Snapshot()["charger"]; s.SessionWh != 0 {
		t.Fatalf("session_wh = %.0f, want 0: the register is the lifetime total", s.SessionWh)
	}
	if _, _, ok := tel.LatestMetric("charger", "ev_session_wh"); ok {
		t.Fatal("ev_session_wh recorded for a transaction Core never saw")
	}
}

// An end that names another transaction than the running one leaves the
// running one alone.
func TestOCPP201EndForAnotherTransactionKeepsTheRunningOne(t *testing.T) {
	tel := telemetry.NewStore()
	v := restartedHandlerV201(t, tel, "charger")
	transactionEvent(v, "charger", transactions.TransactionEventStarted, "A", 1000)
	transactionEvent(v, "charger", transactions.TransactionEventUpdated, "A", 3000)

	transactionEvent(v, "charger", transactions.TransactionEventEnded, "Z", 9_000_000)

	s := v.Snapshot()["charger"]
	if s.TxID < 0 || s.SessionWh != 2000 || !s.Charging {
		t.Fatalf("tx %d, session %.0f Wh, charging %v; want A running, 2000 Wh, charging", s.TxID, s.SessionWh, s.Charging)
	}
	if _, _, ok := tel.LatestMetric("charger", "ev_session_wh"); ok {
		t.Fatal("ev_session_wh recorded for an end of another transaction")
	}
}

// A per-phase energy register is one phase's share, not the meter total. Only
// the unphased register counts, and with none in a batch the session holds.
func TestOCPP16PhaseEnergyRegisterIsNotTheTotal(t *testing.T) {
	tel := telemetry.NewStore()
	h := restartedHandler(t, tel, "charger")
	conf, err := h.OnStartTransaction("charger", &core.StartTransactionRequest{ConnectorId: 1, IdTag: "card", MeterStart: 1000})
	if err != nil {
		t.Fatal(err)
	}
	register := func(samples ...types.SampledValue) {
		h.OnMeterValues("charger", &core.MeterValuesRequest{ConnectorId: 1, TransactionId: &conf.TransactionId,
			MeterValue: []types.MeterValue{{Timestamp: types.NewDateTime(time.Now()), SampledValue: samples}}})
	}
	phase := func(wh string, p types.Phase) types.SampledValue {
		return types.SampledValue{Value: wh, Measurand: types.MeasurandEnergyActiveImportRegister, Unit: types.UnitOfMeasureWh, Phase: p}
	}

	register(phase("4000", ""), phase("1300", types.PhaseL1), phase("1300", types.PhaseL2), phase("1400", types.PhaseL3))
	if got := readingSessionWh(t, tel, "charger"); got != 3000 {
		t.Fatalf("session_wh = %.0f, want 3000 from the total register", got)
	}
	register(phase("1500", types.PhaseL1))
	if got := readingSessionWh(t, tel, "charger"); got != 3000 {
		t.Fatalf("session_wh = %.0f after a phase register alone, want 3000", got)
	}
}

// 2.0.1 energy follows the same unit rules as power: kWh and the unit's
// multiplier scale the value, and a per-phase register is not the total.
func TestOCPP201EnergyRegisterUnitsAndPhase(t *testing.T) {
	tel := telemetry.NewStore()
	v := restartedHandlerV201(t, tel, "charger")
	kilo := 3
	event := func(event transactions.TransactionEvent, samples ...types201.SampledValue) {
		v.OnTransactionEvent("charger", &transactions.TransactionEventRequest{EventType: event, Evse: &types201.EVSE{ID: 1},
			TransactionInfo: transactions.Transaction{TransactionID: "A", ChargingState: transactions.ChargingStateCharging},
			MeterValue:      []types201.MeterValue{{Timestamp: *types201.NewDateTime(time.Now()), SampledValue: samples}}})
	}
	register := func(value float64, unit string, multiplier *int, phase types201.Phase) types201.SampledValue {
		return types201.SampledValue{Value: value, Measurand: types201.MeasurandEnergyActiveImportRegister, Phase: phase,
			UnitOfMeasure: &types201.UnitOfMeasure{Unit: unit, Multiplier: multiplier}}
	}

	event(transactions.TransactionEventStarted, register(1.0, "Wh", &kilo, ""))
	event(transactions.TransactionEventUpdated, register(4.5, "Wh", &kilo, ""), register(1.2, "Wh", &kilo, types201.PhaseL1))
	if got := readingSessionWh(t, tel, "charger"); got != 3500 {
		t.Fatalf("session_wh = %.0f, want 3500", got)
	}
	event(transactions.TransactionEventUpdated, register(5.0, "kWh", nil, ""))
	if got := readingSessionWh(t, tel, "charger"); got != 4000 {
		t.Fatalf("session_wh = %.0f after a kWh register, want 4000", got)
	}
}
