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
	// API runs one of the box's own settings routes within setup.edit. It
	// carries nothing else.
	API *SetupAPIWrite `cbor:"api,omitempty"`
	// Standby moves control of the home to a standby box or holds it
	// again, within setup.edit. It carries nothing else.
	Standby *SetupStandby `cbor:"standby,omitempty"`
}

// SetupStandby is standby.set from an assistant. Active true takes control
// of the home and needs Confirmed: the user said yes to it in the chat.
// Holding again needs no yes.
type SetupStandby struct {
	Active    bool `cbor:"active"`
	Confirmed bool `cbor:"confirmed,omitempty"`
}

// SetupAPIWrite names one route of the box's own API that changes something,
// as the box's page calls it. The box's router decides which routes an
// assistant may run and lists them in the diagnostic catalogue, so a new
// setting needs no new message. Confirmed says the user agreed to this exact
// change in the chat.
type SetupAPIWrite struct {
	Method    string `cbor:"method"`
	Path      string `cbor:"path"`
	Body      []byte `cbor:"body,omitempty"`
	Confirmed bool   `cbor:"confirmed,omitempty"`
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
	if w := call.API; w != nil && (len(call.JSON) != 0 || call.DriverLab != nil || call.CommunityCase != nil || call.CoreFix != nil || call.PhoneLink || !w.valid()) {
		return call, errors.New("invalid settings request")
	}
	if call.Standby != nil && (len(call.JSON) != 0 || call.DriverLab != nil || call.CommunityCase != nil || call.CoreFix != nil || call.PhoneLink || call.API != nil) {
		return call, errors.New("invalid standby request")
	}
	if c := call.CommunityCase; c != nil {
		if len(raw) > SetupRequestBytes || len(call.JSON) != 0 || call.DriverLab != nil || !c.valid() {
			return call, errors.New("invalid community case request")
		}
	}
	return call, nil
}

func (w SetupAPIWrite) valid() bool {
	switch w.Method {
	case "POST", "PUT", "PATCH", "DELETE":
	default:
		return false
	}
	return len(w.Path) <= 1024 && ValidAgentAPIPath(w.Path) && len(w.Body) <= SetupRequestBytes && (len(w.Body) == 0 || json.Valid(w.Body))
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
