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
	// CoreRepair carries a proposed patch for the local owner's repair lab.
	CoreRepair *SetupCoreRepair `cbor:"core_repair,omitempty"`
	// CommunityCase prepares an owner-reviewed report within setup.edit.
	CommunityCase *SetupCommunityCase `cbor:"community_case,omitempty"`
}

// SetupCoreRepair is a fixed operation within setup.edit. It carries no
// runner address, command, credential or authority to start a build.
type SetupCoreRepair struct {
	Action     string `cbor:"action"`
	ID         string `cbor:"id,omitempty"`
	BaseCommit string `cbor:"base_commit,omitempty"`
	Suite      string `cbor:"suite,omitempty"`
	SHA256     string `cbor:"sha256,omitempty"`
	SizeBytes  int    `cbor:"size_bytes,omitempty"`
	Offset     int    `cbor:"offset,omitempty"`
	PatchChunk string `cbor:"patch_chunk,omitempty"`
}

const (
	CoreRepairPatchBytes = 48 << 10
	CoreRepairChunkBytes = 4 << 10
)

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
	if repair := call.CoreRepair; repair != nil {
		if len(call.JSON) != 0 || call.DriverLab != nil || call.CommunityCase != nil || len(repair.Action) > 16 ||
			len(repair.ID) > 64 || len(repair.BaseCommit) > 40 || len(repair.Suite) > 16 ||
			len(repair.SHA256) > 64 || len(repair.PatchChunk) > CoreRepairChunkBytes {
			return call, errors.New("invalid Core repair request")
		}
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
