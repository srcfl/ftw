package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CommunityCaseSchema names a case the box sends so a maintainer can act on
// it in a public issue: a fix a user and their assistant tested, or a report
// with the box's evidence and no fix.
const CommunityCaseSchema = "ftw.community.case/2"

// CommunityFixSourceMax bounds a driver's Lua source or a Core patch.
const CommunityFixSourceMax = 128 << 10

// CommunityCaseMaxBytes bounds one case as JSON. Escaping can double the
// source; the rest is a few KiB of text.
const CommunityCaseMaxBytes = 2*CommunityFixSourceMax + 16<<10

// CommunityCaseSignTag is the message type a box signs a case under with
// cloud.key (cloudwire.SignedInput). No uplink message uses it.
const CommunityCaseSignTag = "community.case/1"

// Fix kinds. A driver fix goes to srcfl/device-drivers, a Core fix to
// srcfl/ftw. A report carries no code; it goes to srcfl/device-drivers when
// it names a driver, otherwise to srcfl/ftw.
const (
	CommunityFixDriver = "driver"
	CommunityFixCore   = "core"
	CommunityFixReport = "report"
)

// SetupCommunityCase is an assistant's call within setup.edit. Stage names
// the device; the box reads the driver source and its versions itself, and
// for a report only the versions. Send needs the user's confirmation in the
// chat, as setup commit does.
type SetupCommunityCase struct {
	Action    string             `cbor:"action"`
	Title     string             `cbor:"title,omitempty"`
	Summary   string             `cbor:"summary,omitempty"`
	Evidence  string             `cbor:"evidence,omitempty"`
	Fix       *SetupCommunityFix `cbor:"fix,omitempty"`
	ID        string             `cbor:"id,omitempty"`
	Confirmed bool               `cbor:"confirmed,omitempty"`
}

// SetupCommunityFix is what only the assistant knows about a fix. A Core
// patch rides in the stage call, so it must fit one setup request.
type SetupCommunityFix struct {
	Kind       string `cbor:"kind"`
	Device     string `cbor:"device,omitempty"`
	BaseCommit string `cbor:"base_commit,omitempty"`
	Patch      string `cbor:"patch,omitempty"`
	Candidate  string `cbor:"candidate,omitempty"`
}

// CommunityCaseReport is the exact case the user confirms and the box sends.
type CommunityCaseReport struct {
	Schema   string            `json:"schema"`
	Title    string            `json:"title"`
	Summary  string            `json:"summary"`
	Evidence string            `json:"evidence"`
	Fix      CommunityFix      `json:"fix"`
	Box      CommunityBoxFacts `json:"box"`
}

// CommunityFix carries the code. Driver fields come from the box's own
// files; Core fields from the assistant. A report carries no code, only the
// driver id and version when it names a device.
type CommunityFix struct {
	Kind          string `json:"kind"`
	DriverID      string `json:"driver_id,omitempty"`
	DriverVersion string `json:"driver_version,omitempty"`
	BaseVersion   string `json:"base_version,omitempty"`
	BaseSHA256    string `json:"base_sha256,omitempty"`
	SourceSHA256  string `json:"source_sha256,omitempty"`
	Source        string `json:"source,omitempty"`
	BaseCommit    string `json:"base_commit,omitempty"`
	Patch         string `json:"patch,omitempty"`
	PatchSHA256   string `json:"patch_sha256,omitempty"`
	Candidate     string `json:"candidate,omitempty"`
}

// CommunityBoxFacts are what the box knows about itself.
type CommunityBoxFacts struct {
	CoreVersion string `json:"core_version"`
	CoreCommit  string `json:"core_commit,omitempty"`
	Arch        string `json:"arch,omitempty"`
	Runtime     string `json:"runtime,omitempty"`
}

// CommunityCaseReceipt is FTW's answer about one case. IssueURL is set once
// FTW has opened the public issue.
type CommunityCaseReceipt struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	ExpiresAt string `json:"expires_at"`
	IssueURL  string `json:"issue_url,omitempty"`
}

var (
	communityID        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)
	communityVersion   = regexp.MustCompile(`^v?[0-9A-Za-z][0-9A-Za-z.+-]{0,39}$`)
	communityCandidate = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+/:#?=&%~-]{0,199}$`)
	communityIssue     = regexp.MustCompile(`^https://github\.com/srcfl/(ftw|device-drivers)/issues/[1-9][0-9]{0,9}$`)
)

func communityText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) < 0
}

func communityLine(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && communityText(value, limit) && !strings.ContainsAny(value, "\r\n")
}

func communityBody(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && communityText(value, limit)
}

// CommunityCaseTextValid checks the assistant's three texts.
func CommunityCaseTextValid(title, summary, evidence string) bool {
	return communityLine(title, 140) && communityBody(summary, 1000) && communityBody(evidence, 2048)
}

// Validate checks a complete case. Every limit here is also the intake's.
func (r CommunityCaseReport) Validate() error {
	if r.Schema != CommunityCaseSchema || !CommunityCaseTextValid(r.Title, r.Summary, r.Evidence) {
		return errors.New("invalid or oversized case text")
	}
	b := r.Box
	if !communityVersion.MatchString(b.CoreVersion) || !communityHex(b.CoreCommit, 40) ||
		!communityEnum(b.Arch, "arm64", "amd64") ||
		!communityEnum(b.Runtime, "native", "home_assistant", "container", "unknown") {
		return errors.New("invalid box facts")
	}
	f := r.Fix
	switch f.Kind {
	case CommunityFixDriver:
		if !communityID.MatchString(f.DriverID) || !communityVersion.MatchString(f.DriverVersion) ||
			f.BaseVersion != "" && !communityVersion.MatchString(f.BaseVersion) ||
			!communityHex(f.BaseSHA256, 64) || f.BaseSHA256 == f.SourceSHA256 ||
			!communityBody(f.Source, CommunityFixSourceMax) || f.SourceSHA256 != CommunityDigest(f.Source) ||
			f.BaseCommit != "" || f.Patch != "" || f.PatchSHA256 != "" || f.Candidate != "" {
			return errors.New("invalid driver fix")
		}
	case CommunityFixCore:
		if f.BaseCommit == "" || !communityHex(f.BaseCommit, 40) ||
			!communityBody(f.Patch, CommunityFixSourceMax) || f.PatchSHA256 != CommunityDigest(f.Patch) ||
			f.Candidate != "" && !communityCandidate.MatchString(f.Candidate) ||
			f.DriverID != "" || f.DriverVersion != "" || f.BaseVersion != "" || f.BaseSHA256 != "" ||
			f.Source != "" || f.SourceSHA256 != "" {
			return errors.New("invalid Core fix")
		}
	case CommunityFixReport:
		if (f.DriverID == "") != (f.DriverVersion == "") ||
			f.DriverID != "" && (!communityID.MatchString(f.DriverID) || !communityVersion.MatchString(f.DriverVersion)) ||
			f.BaseVersion != "" || f.BaseSHA256 != "" || f.Source != "" || f.SourceSHA256 != "" ||
			f.BaseCommit != "" || f.Patch != "" || f.PatchSHA256 != "" || f.Candidate != "" {
			return errors.New("invalid report")
		}
	default:
		return errors.New("a case carries a driver fix, a Core fix or a report")
	}
	return nil
}

// CommunityRepository is the GitHub repository a case's issue belongs in.
func CommunityRepository(fix CommunityFix) string {
	switch {
	case fix.Kind == CommunityFixDriver, fix.Kind == CommunityFixReport && fix.DriverID != "":
		return "srcfl/device-drivers"
	case fix.Kind == CommunityFixCore, fix.Kind == CommunityFixReport:
		return "srcfl/ftw"
	}
	return ""
}

// CommunityIssueURLValid accepts only an issue in one of the two
// repositories a case can reach.
func CommunityIssueURLValid(url string) bool { return url == "" || communityIssue.MatchString(url) }

// CommunityDigest is the lowercase hex SHA-256 of a text.
func CommunityDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// CommunityCandidateValid checks the optional CI build reference.
func CommunityCandidateValid(value string) bool {
	return value == "" || communityCandidate.MatchString(value)
}

func communityEnum(value string, allowed ...string) bool {
	if value == "" {
		return true
	}
	for _, choice := range allowed {
		if value == choice {
			return true
		}
	}
	return false
}

func communityHex(value string, length int) bool {
	if value == "" {
		return true
	}
	_, err := hex.DecodeString(value)
	return len(value) == length && err == nil && value == strings.ToLower(value)
}

// Headers on a case submission. The box key is base64url of the 65-byte
// cloud.key point; the signature is base64url of r ‖ s.
const (
	CommunityBoxKeyHeader       = "Ftw-Box-Key"
	CommunityBoxSignatureHeader = "Ftw-Box-Signature"
)

// CommunityCaseSigned is what a box signs for a submission: the case id,
// a newline and the exact JSON body. The id binds the body to the random
// token that later reads or withdraws the case.
func CommunityCaseSigned(caseID string, body []byte) []byte {
	return append([]byte(caseID+"\n"), body...)
}
