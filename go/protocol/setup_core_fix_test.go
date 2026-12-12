package protocol

import (
	"bytes"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

func TestSetupCallKeepsCoreFixSeparate(t *testing.T) {
	json := []byte(`{"action":"status"}`)
	for _, tc := range []struct {
		name string
		call SetupCall
		ok   bool
	}{
		{name: "core fix", call: SetupCall{CoreFix: json}, ok: true},
		{name: "with setup JSON", call: SetupCall{JSON: json, CoreFix: json}},
		{name: "with driver lab", call: SetupCall{DriverLab: json, CoreFix: json}},
		{name: "with community case", call: SetupCall{CoreFix: json, CommunityCase: &SetupCommunityCase{Action: "status"}}},
		{name: "not JSON", call: SetupCall{CoreFix: []byte("patch")}},
		{name: "oversized", call: SetupCall{CoreFix: bytes.Repeat([]byte(" "), SetupRequestBytes+1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := cbor.Marshal(tc.call)
			if err != nil {
				t.Fatal(err)
			}
			result, err := DecodeSetupCall(body)
			if (err == nil) != tc.ok || tc.ok && !bytes.Equal(result.CoreFix, tc.call.CoreFix) {
				t.Fatalf("setup call: %+v, %v", result, err)
			}
		})
	}
}
