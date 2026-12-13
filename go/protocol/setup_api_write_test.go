package protocol

import (
	"bytes"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

func TestSetupCallKeepsASettingsWriteAlone(t *testing.T) {
	write := func(w SetupAPIWrite) *SetupAPIWrite { return &w }
	good := SetupAPIWrite{Method: "PATCH", Path: "/api/cars/car-1", Body: []byte(`{"max_w":7360}`), Confirmed: true}
	json := []byte(`{}`)
	for _, tc := range []struct {
		name string
		call SetupCall
		ok   bool
	}{
		{name: "settings write", call: SetupCall{API: &good}, ok: true},
		{name: "no body", call: SetupCall{API: write(SetupAPIWrite{Method: "DELETE", Path: "/api/cars/car-1"})}, ok: true},
		{name: "with setup JSON", call: SetupCall{JSON: json, API: &good}},
		{name: "with driver lab", call: SetupCall{DriverLab: json, API: &good}},
		{name: "with core fix", call: SetupCall{CoreFix: json, API: &good}},
		{name: "with phone link", call: SetupCall{PhoneLink: true, API: &good}},
		{name: "with community case", call: SetupCall{API: &good, CommunityCase: &SetupCommunityCase{Action: "status"}}},
		{name: "a read", call: SetupCall{API: write(SetupAPIWrite{Method: "GET", Path: "/api/cars"})}},
		{name: "outside the API", call: SetupCall{API: write(SetupAPIWrite{Method: "POST", Path: "/settings"})}},
		{name: "with a query", call: SetupCall{API: write(SetupAPIWrite{Method: "POST", Path: "/api/restart?now=1"})}},
		{name: "climbing path", call: SetupCall{API: write(SetupAPIWrite{Method: "POST", Path: "/api/cars/../agents"})}},
		{name: "escaped climbing path", call: SetupCall{API: write(SetupAPIWrite{Method: "POST", Path: "/api/cars/%2e%2e/agents"})}},
		{name: "body is not JSON", call: SetupCall{API: write(SetupAPIWrite{Method: "POST", Path: "/api/cars", Body: []byte("name")})}},
		{name: "oversized", call: SetupCall{API: write(SetupAPIWrite{Method: "POST", Path: "/api/cars", Body: bytes.Repeat([]byte(" "), SetupRequestBytes+1)})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := cbor.Marshal(tc.call)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeSetupCall(raw)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v", err)
			}
			if tc.ok && (got.API == nil || got.API.Path != tc.call.API.Path || !bytes.Equal(got.API.Body, tc.call.API.Body)) {
				t.Fatalf("got %+v", got.API)
			}
		})
	}
}
