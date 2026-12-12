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
	// CommunityCase stages, reads or sends a fix or report within setup.edit.
	CommunityCase *SetupCommunityCase `cbor:"community_case,omitempty"`
	// CoreFix tries a CI-built Core fix on this box within setup.edit.
	CoreFix []byte `cbor:"core_fix,omitempty"`
	// PhoneLink asks for a link that pairs the box's first phone as an
	// owner, within setup.edit. It carries nothing else.
	PhoneLink bool `cbor:"phone_link,omitempty"`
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
	if call.CoreFix != nil && (len(call.JSON) != 0 || call.DriverLab != nil || call.CommunityCase != nil ||
		len(call.CoreFix) > SetupRequestBytes || !json.Valid(call.CoreFix)) {
		return call, errors.New("invalid core fix request")
	}
	if call.PhoneLink && (len(call.JSON) != 0 || call.DriverLab != nil || call.CommunityCase != nil || call.CoreFix != nil) {
		return call, errors.New("invalid phone link request")
	}
	if c := call.CommunityCase; c != nil {
		if len(raw) > SetupRequestBytes || len(call.JSON) != 0 || call.DriverLab != nil || !c.valid() {
			return call, errors.New("invalid community case request")
		}
	}
	return call, nil
}

func (c SetupCommunityCase) valid() bool {
	switch c.Action {
	case "stage":
		f := c.Fix
		if f == nil || c.ID != "" || c.Confirmed || !CommunityCaseTextValid(c.Title, c.Summary, c.Evidence) {
			return false
		}
		switch f.Kind {
		case CommunityFixDriver:
			return communityLine(f.Device, 120) && f.BaseCommit == "" && f.Patch == "" && f.Candidate == ""
		case CommunityFixCore:
			return f.Device == "" && f.BaseCommit != "" && communityHex(f.BaseCommit, 40) &&
				communityBody(f.Patch, SetupRequestBytes) && CommunityCandidateValid(f.Candidate)
		case CommunityFixReport:
			return (f.Device == "" || communityLine(f.Device, 120)) && f.BaseCommit == "" && f.Patch == "" && f.Candidate == ""
		}
		return false
	case "status":
		return c == SetupCommunityCase{Action: "status"}
	case "send":
		return len(c.ID) == 32 && communityHex(c.ID, 32) && c.Title == "" && c.Summary == "" && c.Evidence == "" && c.Fix == nil
	}
	return false
}
