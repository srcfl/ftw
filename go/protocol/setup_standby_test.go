package protocol

import (
	"testing"

	"github.com/fxamacker/cbor/v2"
)

func TestSetupCallKeepsStandbyAlone(t *testing.T) {
	json := []byte(`{"action":"status"}`)
	sb := &SetupStandby{Active: true, Confirmed: true}
	for _, tc := range []struct {
		name string
		call SetupCall
		ok   bool
	}{
		{name: "standby", call: SetupCall{Standby: sb}, ok: true},
		{name: "with setup JSON", call: SetupCall{JSON: json, Standby: sb}},
		{name: "with phone link", call: SetupCall{PhoneLink: true, Standby: sb}},
		{name: "with a settings call", call: SetupCall{API: &SetupAPIWrite{Method: "POST", Path: "/api/standby"}, Standby: sb}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := cbor.Marshal(tc.call)
			if err != nil {
				t.Fatal(err)
			}
			result, err := DecodeSetupCall(body)
			if (err == nil) != tc.ok || tc.ok && (result.Standby == nil || !result.Standby.Active || !result.Standby.Confirmed) {
				t.Fatalf("setup call: %+v, %v", result, err)
			}
		})
	}
}

// An older box refuses the unknown field, so FTW Cloud can tell the owner
// to update.
func TestStandbyWireName(t *testing.T) {
	body, err := cbor.Marshal(SetupCall{Standby: &SetupStandby{Active: true}})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := cbor.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	inner, _ := fields["standby"].(map[any]any)
	if len(fields) != 1 || inner["active"] != true {
		t.Fatalf("wire fields %v", fields)
	}
}
