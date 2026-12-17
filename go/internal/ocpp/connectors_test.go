package ocpp

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/lorenzodonini/ocpp-go/ocpp1.6/core"
	"github.com/lorenzodonini/ocpp-go/ocpp1.6/smartcharging"
	"github.com/lorenzodonini/ocpp-go/ocpp1.6/types"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/availability"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/transactions"
	types201 "github.com/lorenzodonini/ocpp-go/ocpp2.0.1/types"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// dualOutletHandler is a connected two-outlet charger "box", adopted under
// the given names: "box" for the whole charger, "box:1"/"box:2" per outlet.
func dualOutletHandler(t *testing.T, names ...string) (*Handler, *telemetry.Store) {
	t.Helper()
	tel := telemetry.NewStore()
	h := NewHandler(tel, 60)
	h.SetApprovedIDs(names)
	h.OnConnect("box")
	return h, tel
}

func status16(h *Handler, connector int, st core.ChargePointStatus) {
	h.OnStatusNotification("box", &core.StatusNotificationRequest{ConnectorId: connector, Status: st, ErrorCode: core.NoError})
}

func power16(h *Handler, connector int, w float64, tx *int) {
	h.OnMeterValues("box", &core.MeterValuesRequest{ConnectorId: connector, TransactionId: tx, MeterValue: []types.MeterValue{{
		Timestamp:    types.NewDateTime(time.Now()),
		SampledValue: []types.SampledValue{{Value: strconv.FormatFloat(w, 'f', -1, 64), Measurand: types.MeasurandPowerActiveImport, Unit: types.UnitOfMeasureW}},
	}}})
	// Meter samples are gated on a strictly newer timestamp.
	time.Sleep(2 * time.Millisecond)
}

type evData struct {
	W         float64 `json:"w"`
	Charging  bool    `json:"charging"`
	Connected *bool   `json:"connected"`
	SessionWh float64 `json:"session_wh"`
}

func evReadingOf(t *testing.T, tel *telemetry.Store, name string) (evData, *telemetry.DerReading) {
	t.Helper()
	r := tel.Get(name, telemetry.DerEV)
	if r == nil {
		t.Fatalf("no EV reading under %q", name)
	}
	var d evData
	if err := json.Unmarshal(r.Data, &d); err != nil {
		t.Fatal(err)
	}
	return d, r
}

func connectorView(t *testing.T, h *Handler, n int) ConnectorView {
	t.Helper()
	for _, c := range h.Snapshot()["box"].Connectors {
		if c.Connector == n {
			return c
		}
	}
	t.Fatalf("snapshot has no connector %d", n)
	return ConnectorView{}
}

func TestParseConnectorAddress(t *testing.T) {
	cases := []struct {
		in   string
		id   string
		n    int
		addr bool
	}{
		{"box:2", "box", 2, true},
		{"garage:left:1", "garage:left", 1, true},
		{"box", "box", 0, false},
		{"box:", "box:", 0, false},
		{":1", ":1", 0, false},
		{"box:0", "box:0", 0, false},
		{"box:01", "box:01", 0, false},
		{"box:x", "box:x", 0, false},
		{"box:33", "box:33", 0, false},
	}
	for _, c := range cases {
		id, n, ok := parseConnectorAddress(c.in)
		if id != c.id || n != c.n || ok != c.addr {
			t.Errorf("parseConnectorAddress(%q) = %q, %d, %v; want %q, %d, %v", c.in, id, n, ok, c.id, c.n, c.addr)
		}
	}
}

// A charger that dialled in with a name that looks like an address keeps it.
func TestExactChargerNameWinsOverAddress(t *testing.T) {
	h := NewHandler(telemetry.NewStore(), 60)
	h.OnConnect("garage:2")
	if got := h.Connector("garage:2"); got != 0 {
		t.Fatalf("Connector(garage:2) = %d for a charger with that name, want 0", got)
	}
	if !h.IsOnline("garage:2") {
		t.Fatal("charger named garage:2 is not online")
	}
}

// The bug this file exists for: an Available on one outlet claimed the whole
// charger, so the car charging on the other one vanished.
func TestAvailableOnOneOutletLeavesTheOtherCharging(t *testing.T) {
	for _, names := range [][]string{{"box"}, {"box:1", "box:2"}} {
		h, tel := dualOutletHandler(t, names...)
		status16(h, 1, core.ChargePointStatusCharging)
		status16(h, 2, core.ChargePointStatusAvailable)

		if c := connectorView(t, h, 1); !c.Charging || !c.Connected {
			t.Fatalf("%v: connector 1 after connector 2 Available: %+v; want charging and connected", names, c)
		}
		if c := connectorView(t, h, 2); c.Charging || c.Connected {
			t.Fatalf("%v: connector 2: %+v; want free", names, c)
		}
		if v := h.Snapshot()["box"]; !v.Charging || !v.Connected {
			t.Fatalf("%v: whole charger %+v; want charging and connected", names, v)
		}
		if len(names) == 2 {
			if d, _ := evReadingOf(t, tel, "box:1"); !d.Charging || d.Connected == nil || !*d.Connected {
				t.Fatalf("box:1 reading %+v; want charging and connected", d)
			}
			if d, _ := evReadingOf(t, tel, "box:2"); d.Charging || d.Connected == nil || *d.Connected {
				t.Fatalf("box:2 reading %+v; want free", d)
			}
		} else if d, _ := evReadingOf(t, tel, "box"); !d.Charging {
			t.Fatalf("box reading %+v; want charging", d)
		}
	}
}

// Two cars, sessions interleaved: each stop closes its own transaction with
// its own energy, and none is dropped as "another transaction".
func TestInterleavedTransactionsOnTwoOutletsBothClose(t *testing.T) {
	h, _ := dualOutletHandler(t, "box:1", "box:2")
	status16(h, 1, core.ChargePointStatusPreparing)
	status16(h, 2, core.ChargePointStatusPreparing)

	start1, _ := h.OnStartTransaction("box", &core.StartTransactionRequest{ConnectorId: 1, IdTag: "card-a", MeterStart: 1000})
	start2, _ := h.OnStartTransaction("box", &core.StartTransactionRequest{ConnectorId: 2, IdTag: "card-b", MeterStart: 50000})
	tx1, tx2 := start1.TransactionId, start2.TransactionId
	if tx1 == tx2 {
		t.Fatalf("both transactions got id %d", tx1)
	}
	if a, b := connectorView(t, h, 1), connectorView(t, h, 2); a.TxID != tx1 || b.TxID != tx2 {
		t.Fatalf("transactions %d/%d, want %d on 1 and %d on 2", a.TxID, b.TxID, tx1, tx2)
	}
	if a, b := connectorView(t, h, 1), connectorView(t, h, 2); a.VehicleID != "card-a" || b.VehicleID != "card-b" {
		t.Fatalf("vehicles %q/%q, want card-a on 1 and card-b on 2", a.VehicleID, b.VehicleID)
	}

	h.OnStopTransaction("box", &core.StopTransactionRequest{TransactionId: tx1, MeterStop: 3000})
	if c := connectorView(t, h, 2); c.TxID != tx2 || !c.Charging {
		t.Fatalf("stop of tx %d touched connector 2: %+v", tx1, c)
	}
	h.OnStopTransaction("box", &core.StopTransactionRequest{TransactionId: tx2, MeterStop: 53500})

	a, b := connectorView(t, h, 1), connectorView(t, h, 2)
	if a.TxID != -1 || a.SessionWh != 2000 {
		t.Fatalf("connector 1 after both stops: tx %d, %.0f Wh; want -1, 2000 Wh", a.TxID, a.SessionWh)
	}
	if b.TxID != -1 || b.SessionWh != 3500 {
		t.Fatalf("connector 2 after both stops: tx %d, %.0f Wh; want -1, 3500 Wh", b.TxID, b.SessionWh)
	}
}

// Each outlet's meter is its own, and a charge point total on connector 0 is
// no outlet's.
func TestMeterValuesStayOnTheirOutlet(t *testing.T) {
	h, tel := dualOutletHandler(t, "box:1", "box:2")
	status16(h, 1, core.ChargePointStatusCharging)
	status16(h, 2, core.ChargePointStatusCharging)
	power16(h, 1, 7000, nil)
	power16(h, 2, 3500, nil)
	power16(h, 0, 9999, nil)

	if d, _ := evReadingOf(t, tel, "box:1"); d.W != 7000 {
		t.Fatalf("box:1 = %.0f W, want 7000", d.W)
	}
	if d, _ := evReadingOf(t, tel, "box:2"); d.W != 3500 {
		t.Fatalf("box:2 = %.0f W, want 3500", d.W)
	}
	if v := h.Snapshot()["box"]; v.PowerW != 10500 {
		t.Fatalf("whole charger = %.0f W, want the outlets' 10500", v.PowerW)
	}
	if r := tel.Get("box", telemetry.DerEV); r != nil && r.RawW != 0 {
		t.Fatalf("connector-0 total published under box as %.0f W on top of the outlets", r.RawW)
	}
}

// A single-socket charger that meters on connector 0 keeps working: there the
// charge point total is the one outlet's.
func TestSingleSocketConnectorZeroMeterIsTheOutlet(t *testing.T) {
	h, tel := dualOutletHandler(t, "box")
	status16(h, 1, core.ChargePointStatusCharging)
	power16(h, 0, 6900, nil)
	if d, _ := evReadingOf(t, tel, "box"); d.W != 6900 {
		t.Fatalf("box = %.0f W, want 6900", d.W)
	}
}

// A dual-outlet charger that meters only its total keeps the total, and an
// Available on every outlet still proves 0 W.
func TestDualChargerMeteringOnlyItsTotal(t *testing.T) {
	h, tel := dualOutletHandler(t, "box")
	status16(h, 1, core.ChargePointStatusCharging)
	status16(h, 2, core.ChargePointStatusAvailable)
	power16(h, 0, 7200, nil)
	if d, _ := evReadingOf(t, tel, "box"); d.W != 7200 {
		t.Fatalf("box = %.0f W, want the total 7200", d.W)
	}
	status16(h, 1, core.ChargePointStatusAvailable)
	if d, _ := evReadingOf(t, tel, "box"); d.W != 0 {
		t.Fatalf("box with both outlets Available = %.0f W, want 0", d.W)
	}
}

// A car on an outlet no loadpoint names still counts against the site, under
// the charger's plain id, so dispatch never misses it.
func TestUnnamedOutletIsPublishedUnderThePlainID(t *testing.T) {
	h, tel := dualOutletHandler(t, "box:1")
	status16(h, 1, core.ChargePointStatusCharging)
	status16(h, 2, core.ChargePointStatusCharging)
	power16(h, 1, 7000, nil)
	power16(h, 2, 3500, nil)

	if d, _ := evReadingOf(t, tel, "box:1"); d.W != 7000 {
		t.Fatalf("box:1 = %.0f W, want 7000", d.W)
	}
	if d, _ := evReadingOf(t, tel, "box"); d.W != 3500 {
		t.Fatalf("box (unnamed outlet 2) = %.0f W, want 3500", d.W)
	}

	// The car leaves: the plain id goes to 0 W rather than holding 3500 W.
	status16(h, 2, core.ChargePointStatusAvailable)
	if d, _ := evReadingOf(t, tel, "box"); d.W != 0 {
		t.Fatalf("box after outlet 2 emptied = %.0f W, want 0", d.W)
	}
}

// Splitting an adopted charger into outlets zeroes its old whole-charger
// reading, so the same car is not counted twice.
func TestSplittingAChargerZeroesItsWholeReading(t *testing.T) {
	h, tel := dualOutletHandler(t, "box")
	status16(h, 1, core.ChargePointStatusCharging)
	power16(h, 1, 7000, nil)
	if d, _ := evReadingOf(t, tel, "box"); d.W != 7000 {
		t.Fatalf("box = %.0f W, want 7000", d.W)
	}

	h.SetApprovedIDs([]string{"box:1", "box:2"})
	if d, _ := evReadingOf(t, tel, "box"); d.W != 0 {
		t.Fatalf("box after the split = %.0f W, want 0", d.W)
	}
	if d, _ := evReadingOf(t, tel, "box:1"); d.W != 7000 {
		t.Fatalf("box:1 after the split = %.0f W, want 7000", d.W)
	}
	if h.IsApproved("box") || !h.IsApproved("box:1") || !h.isApproved("box") {
		t.Fatal("after the split only the outlet names are approved, and the charger is adopted through them")
	}
}

// Connector 0 Unavailable/Faulted is the whole charge point: every outlet.
func TestConnectorZeroFaultReachesEveryOutlet(t *testing.T) {
	h, _ := dualOutletHandler(t, "box:1", "box:2")
	status16(h, 1, core.ChargePointStatusCharging)
	status16(h, 2, core.ChargePointStatusCharging)
	status16(h, 0, core.ChargePointStatusFaulted)
	for _, n := range []int{1, 2} {
		if c := connectorView(t, h, n); c.Charging {
			t.Fatalf("connector %d still charging after connector 0 Faulted", n)
		}
	}

	// Connector 0 Available is the controller coming up, not a cable out.
	status16(h, 1, core.ChargePointStatusCharging)
	status16(h, 0, core.ChargePointStatusAvailable)
	if c := connectorView(t, h, 1); !c.Charging {
		t.Fatal("connector 0 Available ended the charge on connector 1")
	}
}

// The 2.0.1 equivalents: the outlet is the EVSE, and a transaction stays on
// the EVSE its first event named.
func TestV201EVSEsKeepTheirOwnState(t *testing.T) {
	h, tel := dualOutletHandler(t, "box:1", "box:2")
	v := &handlerV201{h}
	h.setVersion("box", Version201)
	evse := func(n int) *types201.EVSE { return &types201.EVSE{ID: n} }
	powerAt := func(w float64) []types201.MeterValue {
		defer time.Sleep(2 * time.Millisecond)
		return []types201.MeterValue{{Timestamp: *types201.NewDateTime(time.Now()), SampledValue: []types201.SampledValue{
			{Value: w, Measurand: types201.MeasurandPowerActiveImport},
		}}}
	}

	v.OnStatusNotification("box", &availability.StatusNotificationRequest{EvseID: 1, ConnectorID: 1, ConnectorStatus: availability.ConnectorStatusOccupied})
	v.OnStatusNotification("box", &availability.StatusNotificationRequest{EvseID: 2, ConnectorID: 1, ConnectorStatus: availability.ConnectorStatusOccupied})
	v.OnTransactionEvent("box", &transactions.TransactionEventRequest{EventType: transactions.TransactionEventStarted, Evse: evse(1),
		TransactionInfo: transactions.Transaction{TransactionID: "A", ChargingState: transactions.ChargingStateCharging}})
	v.OnTransactionEvent("box", &transactions.TransactionEventRequest{EventType: transactions.TransactionEventStarted, Evse: evse(2),
		TransactionInfo: transactions.Transaction{TransactionID: "B", ChargingState: transactions.ChargingStateCharging}})
	// Later events name only the transaction.
	v.OnTransactionEvent("box", &transactions.TransactionEventRequest{EventType: transactions.TransactionEventUpdated,
		TransactionInfo: transactions.Transaction{TransactionID: "A"}, MeterValue: powerAt(7000)})
	v.OnTransactionEvent("box", &transactions.TransactionEventRequest{EventType: transactions.TransactionEventUpdated,
		TransactionInfo: transactions.Transaction{TransactionID: "B"}, MeterValue: powerAt(3500)})

	if d, _ := evReadingOf(t, tel, "box:1"); d.W != 7000 || !d.Charging {
		t.Fatalf("box:1 %+v; want 7000 W charging", d)
	}
	if d, _ := evReadingOf(t, tel, "box:2"); d.W != 3500 || !d.Charging {
		t.Fatalf("box:2 %+v; want 3500 W charging", d)
	}

	v.OnTransactionEvent("box", &transactions.TransactionEventRequest{EventType: transactions.TransactionEventEnded,
		TransactionInfo: transactions.Transaction{TransactionID: "A"}})
	v.OnStatusNotification("box", &availability.StatusNotificationRequest{EvseID: 1, ConnectorID: 1, ConnectorStatus: availability.ConnectorStatusAvailable})
	if c := connectorView(t, h, 2); !c.Charging || !c.Connected || c.TxID < 0 {
		t.Fatalf("EVSE 2 after EVSE 1 ended: %+v; want its transaction running", c)
	}
	if d, _ := evReadingOf(t, tel, "box:1"); d.W != 0 || d.Charging {
		t.Fatalf("box:1 after its end %+v; want 0 W idle", d)
	}
}

// The start limit goes to the outlets FTW orders, not to connector 0.
func TestBootLimitConnectors(t *testing.T) {
	h := NewHandler(telemetry.NewStore(), 60)
	h.SetApprovedIDs([]string{"box"})
	h.SetManagedIDs([]string{"box"})
	if got := h.bootLimitConnectorsLocked("box"); !reflect.DeepEqual(got, []int{0}) {
		t.Fatalf("whole charger: %v, want [0]", got)
	}
	h.SetApprovedIDs([]string{"box:1", "box:2"})
	h.SetManagedIDs([]string{"box:2"})
	if got := h.bootLimitConnectorsLocked("box"); !reflect.DeepEqual(got, []int{2}) {
		t.Fatalf("named outlets: %v, want [2]", got)
	}
}

// A loadpoint naming one outlet steers that outlet alone: its profile goes to
// its connector, with an id of its own so the other outlet's stays, and one
// stack level above a charger-wide profile left from before.
func TestOutletLimitGoesToItsConnector(t *testing.T) {
	port, srv := startServer(t, telemetry.NewStore())
	_, fake, _ := connectCharger(t, srv, port, "garage")

	set := func(name string, watts float64) {
		t.Helper()
		if err := srv.Command(context.Background(), name, mustPayload(t, map[string]any{
			"action": "ev_set_current", "power_w": watts, "voltage": 230.0, "site_phases": 3,
		})); err != nil {
			t.Fatalf("set %s: %v", name, err)
		}
	}
	set("garage:2", 6900)  // 10 A
	set("garage:1", 11040) // 16 A
	set("garage", 8280)    // 12 A, the whole charger as before

	fake.mu.Lock()
	got := make([]*smartcharging.SetChargingProfileRequest, len(fake.profiles))
	copy(got, fake.profiles)
	fake.mu.Unlock()
	want := []struct{ connector, id, stack int }{{2, 3, 1}, {1, 2, 1}, {0, 1, 0}}
	if len(got) != len(want) {
		t.Fatalf("charger received %d profiles, want %d", len(got), len(want))
	}
	for i, w := range want {
		p := got[i]
		if p.ConnectorId != w.connector || p.ChargingProfile.ChargingProfileId != w.id || p.ChargingProfile.StackLevel != w.stack {
			t.Errorf("profile %d: connector %d, id %d, stack %d; want %d, %d, %d", i,
				p.ConnectorId, p.ChargingProfile.ChargingProfileId, p.ChargingProfile.StackLevel, w.connector, w.id, w.stack)
		}
	}

	// A resume restores each outlet's own last rate.
	if a, _ := srv.Handler().LastLimit("garage:2", 0); a != 10 {
		t.Errorf("garage:2 last amps %.1f, want 10", a)
	}
	if a, _ := srv.Handler().LastLimit("garage:1", 0); a != 16 {
		t.Errorf("garage:1 last amps %.1f, want 16", a)
	}
	if a, _ := srv.Handler().LastLimit("garage", 0); a != 12 {
		t.Errorf("garage last amps %.1f, want 12", a)
	}
}

// An outlet's profile names its connector already: a refusal is an error,
// not a retry somewhere else.
func TestRefusedOutletLimitIsNotRetried(t *testing.T) {
	port, srv := startServer(t, telemetry.NewStore())
	_, fake, _ := connectCharger(t, srv, port, "garage")
	fake.setStatus(smartcharging.ChargingProfileStatusRejected)

	if err := srv.Command(context.Background(), "garage:2", mustPayload(t, map[string]any{"action": "ev_pause"})); err == nil {
		t.Fatal("a refused outlet limit was not an error")
	}
	if n := fake.count(); n != 1 {
		t.Fatalf("charger received %d profiles, want 1", n)
	}
}

func TestV201OutletLimitGoesToItsEVSE(t *testing.T) {
	_, portV201, srv := startDualServer(t, telemetry.NewStore())
	fake, _ := connectStationV201(t, srv, portV201, "garage-v201")

	if err := srv.Command(context.Background(), "garage-v201:2", mustPayload(t, map[string]any{
		"action": "ev_set_current", "power_w": 6900.0, "voltage": 230.0, "site_phases": 3,
	})); err != nil {
		t.Fatalf("set current: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	p := fake.profiles[len(fake.profiles)-1]
	if p.EvseID != 2 || p.ChargingProfile.ID != 3 || p.ChargingProfile.StackLevel != 1 {
		t.Fatalf("profile went to EVSE %d with id %d, stack %d; want EVSE 2, id 3, stack 1",
			p.EvseID, p.ChargingProfile.ID, p.ChargingProfile.StackLevel)
	}
	if got := p.ChargingProfile.ChargingSchedule[0].ID; got != 3 {
		t.Fatalf("schedule id %d, want 3", got)
	}
}
