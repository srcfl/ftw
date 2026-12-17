package protocol

import (
	"bytes"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

func TestSetupCallKeepsDriverDraftSeparate(t *testing.T) {
	json := []byte(`{"action":"status"}`)
	for _, tc := range []struct {
		name string
		call SetupCall
		ok   bool
	}{
		{name: "regular setup", call: SetupCall{JSON: json}, ok: true},
		{name: "driver draft", call: SetupCall{DriverLab: json}, ok: true},
		{name: "ambiguous setup", call: SetupCall{JSON: json, DriverLab: json}},
		{name: "non JSON driver draft", call: SetupCall{DriverLab: []byte("lua")}},
		{name: "oversized driver draft", call: SetupCall{DriverLab: bytes.Repeat([]byte(" "), SetupRequestBytes+1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := cbor.Marshal(tc.call)
			if err != nil {
				t.Fatal(err)
			}
			result, err := DecodeSetupCall(body)
			if (err == nil) != tc.ok || tc.ok && (!bytes.Equal(result.JSON, tc.call.JSON) || !bytes.Equal(result.DriverLab, tc.call.DriverLab)) {
				t.Fatalf("setup call: %+v, %v", result, err)
			}
		})
	}
}
