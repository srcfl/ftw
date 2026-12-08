package protocol

import (
	"encoding/json"
	"errors"
)

// SetupCall carries a bounded JSON request to a named setup operation. It
// cannot choose an HTTP route, method, headers or another user's identity.
type SetupCall struct {
	JSON []byte `cbor:"json,omitempty"`
	// DriverLab is the isolated driver draft service within setup.edit.
	// Older boxes refuse it instead of treating its body as a settings edit.
	DriverLab []byte `cbor:"driver_lab,omitempty"`
	// CommunityCase prepares an owner-reviewed report within setup.edit.
	CommunityCase *SetupCommunityCase `cbor:"community_case,omitempty"`
}

// A patch fits one padded bulk envelope. JSON Patch operations edit a list
// entry without resending siblings; the box holds the complete draft.
const SetupRequestBytes = 10 << 10

func DecodeSetupCall(raw []byte) (SetupCall, error) {
	var call SetupCall
	if err := strictDec.Unmarshal(raw, &call); err != nil {
		return call, err
	}
	if len(call.JSON) > SetupRequestBytes || len(call.JSON) > 0 && !json.Valid(call.JSON) {
		return call, errors.New("invalid setup request")
	}
	if call.DriverLab != nil && (len(call.JSON) != 0 || len(call.DriverLab) > SetupRequestBytes || !json.Valid(call.DriverLab)) {
		return call, errors.New("invalid driver lab request")
	}
	if c := call.CommunityCase; c != nil {
		report := CommunityCaseReport{
			Schema: CommunityCaseSchema, Category: c.Category, Title: c.Title,
			Expected: c.Expected, Observed: c.Observed, ReproductionSteps: c.ReproductionSteps,
		}
		if len(call.JSON) != 0 || call.DriverLab != nil ||
			(c.Action != "stage" && c.Action != "status" && c.Action != "lookup") ||
			(c.Action == "stage" && report.Validate() != nil) ||
			(c.Action != "stage" && (c.Category != "" || c.Title != "" || c.Expected != "" || c.Observed != "" || len(c.ReproductionSteps) != 0)) {
			return call, errors.New("invalid community case request")
		}
	}
	return call, nil
}
