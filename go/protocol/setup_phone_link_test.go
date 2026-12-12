package protocol

import (
	"testing"

	"github.com/fxamacker/cbor/v2"
)

func TestSetupCallKeepsPhoneLinkAlone(t *testing.T) {
	json := []byte(`{"action":"status"}`)
	for _, tc := range []struct {
		name string
		call SetupCall
		ok   bool
	}{
		{name: "phone link", call: SetupCall{PhoneLink: true}, ok: true},
		{name: "with setup JSON", call: SetupCall{JSON: json, PhoneLink: true}},
		{name: "with driver lab", call: SetupCall{DriverLab: json, PhoneLink: true}},
		{name: "with core fix", call: SetupCall{CoreFix: json, PhoneLink: true}},
		{name: "with community case", call: SetupCall{PhoneLink: true, CommunityCase: &SetupCommunityCase{Action: "status"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := cbor.Marshal(tc.call)
			if err != nil {
				t.Fatal(err)
			}
			result, err := DecodeSetupCall(body)
			if (err == nil) != tc.ok || tc.ok && !result.PhoneLink {
				t.Fatalf("setup call: %+v, %v", result, err)
			}
		})
	}
}

// The field's name on the wire is what an older box refuses as unknown,
// so FTW Cloud can tell the owner to update.
func TestPhoneLinkWireName(t *testing.T) {
	body, err := cbor.Marshal(SetupCall{PhoneLink: true})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := cbor.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields["phone_link"] != true {
		t.Fatalf("wire fields %v", fields)
	}
}
