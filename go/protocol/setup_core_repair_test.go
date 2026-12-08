package protocol

import (
	"strings"
	"testing"
)

func TestSetupCoreRepairFrame(t *testing.T) {
	repair := SetupCoreRepair{Action: "stage", BaseCommit: strings.Repeat("a", 40), Suite: "api", PatchChunk: strings.Repeat("é", CoreRepairChunkBytes/2)}
	ambiguous := []byte("{}")
	oversized := repair
	oversized.PatchChunk += "x"
	for _, tc := range []struct {
		name string
		call SetupCall
		ok   bool
	}{
		{name: "bounded repair", call: SetupCall{CoreRepair: &repair}, ok: true},
		{name: "marked as settings too", call: SetupCall{CoreRepair: &repair, JSON: ambiguous}},
		{name: "marked as driver lab too", call: SetupCall{CoreRepair: &repair, DriverLab: ambiguous}},
		{name: "oversized UTF-8 bytes", call: SetupCall{CoreRepair: &oversized}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := Marshal(tc.call)
			if err != nil {
				t.Fatal(err)
			}
			call, err := DecodeSetupCall(wire)
			if (err == nil) != tc.ok || tc.ok && (call.CoreRepair == nil || *call.CoreRepair != repair) {
				t.Fatalf("decoded %+v: %v", call, err)
			}
			// A decoder that predates the repair field must never treat
			// this request as a settings draft edit.
			var older struct {
				JSON      []byte `cbor:"json,omitempty"`
				DriverLab []byte `cbor:"driver_lab,omitempty"`
			}
			if strictDec.Unmarshal(wire, &older) == nil {
				t.Fatal("old box accepted the repair route")
			}
		})
	}
}
