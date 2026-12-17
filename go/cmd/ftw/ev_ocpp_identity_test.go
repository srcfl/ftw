package main

import (
	"testing"

	"github.com/lorenzodonini/ocpp-go/ocpp1.6/core"
	"github.com/srcfl/ftw/go/internal/ocpp"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestEVSampleUsesCurrentOCPPBootHardware(t *testing.T) {
	h := ocpp.NewHandler(telemetry.NewStore(), 60)
	h.SetApprovedIDs([]string{"garage"})
	h.OnConnect("garage")
	if got := currentOCPPDeviceID(h, "garage"); got != "" {
		t.Fatalf("pre-boot name became identity: %q", got)
	}
	boot := &core.BootNotificationRequest{ChargePointVendor: "Easee", ChargePointModel: "Home", ChargePointSerialNumber: "A"}
	if _, err := h.OnBootNotification("garage", boot); err != nil {
		t.Fatal(err)
	}
	if got := currentOCPPDeviceID(h, "garage"); got != "easee:A" {
		t.Fatalf("hardware not bound: %q", got)
	}
	h.OnDisconnect("garage")
	if got := currentOCPPDeviceID(h, "garage"); got != "" {
		t.Fatalf("offline identity trusted: %q", got)
	}
	h.OnConnect("garage")
	if got := currentOCPPDeviceID(h, "garage"); got != "" {
		t.Fatalf("reconnect reused previous boot identity: %q", got)
	}
	boot.ChargePointSerialNumber = "B"
	h.OnBootNotification("garage", boot)
	if got := currentOCPPDeviceID(h, "garage"); got != "easee:B" {
		t.Fatalf("replacement inherited prior identity: %q", got)
	}
	boot.ChargePointSerialNumber = ""
	h.OnBootNotification("garage", boot)
	if got := currentOCPPDeviceID(h, "garage"); got != "" {
		t.Fatalf("missing serial reused prior identity: %q", got)
	}
	h.OnConnect("pending")
	boot.ChargePointSerialNumber = "C"
	h.OnBootNotification("pending", boot)
	if got := currentOCPPDeviceID(h, "pending"); got != "" {
		t.Fatalf("unadopted hardware trusted: %q", got)
	}
}

// Two outlets of one box are two loadpoints. Each keeps state of its own,
// keyed by the box's hardware plus its connector; the whole box keeps the
// id it always had.
func TestOCPPOutletsGetTheirOwnDeviceIdentity(t *testing.T) {
	h := ocpp.NewHandler(telemetry.NewStore(), 60)
	h.SetApprovedIDs([]string{"box:1", "box:2"})
	h.OnConnect("box")
	boot := &core.BootNotificationRequest{ChargePointVendor: "CTEK", ChargePointModel: "Chargestorm", ChargePointSerialNumber: "S1"}
	if _, err := h.OnBootNotification("box", boot); err != nil {
		t.Fatal(err)
	}
	if got := currentOCPPDeviceID(h, "box:1"); got != "ctek:S1#connector-1" {
		t.Fatalf("outlet 1: %q", got)
	}
	if got := currentOCPPDeviceID(h, "box:2"); got != "ctek:S1#connector-2" {
		t.Fatalf("outlet 2: %q", got)
	}
	if got := currentOCPPDeviceID(h, "box:3"); got != "" {
		t.Fatalf("an outlet no loadpoint names was trusted: %q", got)
	}
	ident, ok := h.CurrentIdentity("box:2")
	if !ok {
		t.Fatal("no identity for box:2")
	}
	ident.Serial = ""
	if dev := ocppDevice("box:2", ident); dev.Endpoint != "ocpp://box#connector-2" {
		t.Fatalf("serial-less outlet endpoint: %q", dev.Endpoint)
	}
}
