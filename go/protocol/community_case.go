package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const CommunityCaseSchema = "ftw.community.case/1"
const CommunityCaseMaxBytes = 16 << 10

// SetupCommunityCase lets an assistant prepare a private report for local
// review. It does not carry an upload token, recipient or approval.
type SetupCommunityCase struct {
	Action            string   `cbor:"action"`
	Category          string   `cbor:"category,omitempty"`
	Title             string   `cbor:"title,omitempty"`
	Expected          string   `cbor:"expected,omitempty"`
	Observed          string   `cbor:"observed,omitempty"`
	ReproductionSteps []string `cbor:"reproduction_steps,omitempty"`
}

type CommunityCaseReport struct {
	Schema            string                `json:"schema"`
	Category          string                `json:"category"`
	Title             string                `json:"title"`
	Expected          string                `json:"expected,omitempty"`
	Observed          string                `json:"observed,omitempty"`
	ReproductionSteps []string              `json:"reproduction_steps,omitempty"`
	Evidence          CommunityCaseEvidence `json:"evidence,omitempty"`
	// PublicSummary lets FTW link a reviewed group to a public issue
	// using typed facts only. The report's prose stays private.
	PublicSummary bool `json:"public_summary,omitempty"`
}

type CommunityCaseEvidence struct {
	CoreVersion     string                `json:"core_version,omitempty"`
	CoreCommit      string                `json:"core_commit,omitempty"`
	Channel         string                `json:"channel,omitempty"`
	Runtime         string                `json:"runtime,omitempty"`
	Arch            string                `json:"arch,omitempty"`
	DriverID        string                `json:"driver_id,omitempty"`
	DriverVersion   string                `json:"driver_version,omitempty"`
	DeviceModel     string                `json:"device_model,omitempty"`
	Firmware        string                `json:"firmware,omitempty"`
	Transport       string                `json:"transport,omitempty"`
	FaultCode       string                `json:"fault_code,omitempty"`
	Outcome         string                `json:"outcome,omitempty"`
	TestKind        string                `json:"test_kind,omitempty"`
	OccurredAt      string                `json:"occurred_at,omitempty"`
	Suite           string                `json:"suite,omitempty"`
	PatchSHA256     string                `json:"patch_sha256,omitempty"`
	CandidateSHA256 string                `json:"candidate_sha256,omitempty"`
	Measurement     *CommunityMeasurement `json:"measurement,omitempty"`
}

type CommunityMeasurement struct {
	Metric   string `json:"metric"`
	Value    int64  `json:"value"`
	Samples  int    `json:"samples"`
	Baseline *int64 `json:"baseline,omitempty"`
}

type CommunityCaseReceipt struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	ExpiresAt string `json:"expires_at"`
}

var communityID = regexp.MustCompile(`^[a-zA-Z0-9._+/-]*$`)
var communityLabel = regexp.MustCompile(`^[a-zA-Z0-9 ._+()/:-]*$`)

func communityText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) < 0
}

func (r CommunityCaseReport) Validate() error {
	switch r.Category {
	case "crash", "configuration", "performance", "hardware", "other":
	default:
		return errors.New("choose a community case category")
	}
	if r.Schema != CommunityCaseSchema || strings.TrimSpace(r.Title) == "" ||
		!communityText(r.Title, 140) || !communityText(r.Expected, 900) || !communityText(r.Observed, 2000) ||
		len(r.ReproductionSteps) > 8 {
		return errors.New("invalid or oversized report")
	}
	for _, step := range r.ReproductionSteps {
		if !communityText(step, 360) || strings.TrimSpace(step) == "" {
			return errors.New("invalid reproduction step")
		}
	}
	e := r.Evidence
	for _, id := range []string{e.CoreVersion, e.DriverID, e.DriverVersion} {
		if len(id) > 80 || !communityID.MatchString(id) {
			return errors.New("invalid evidence identifier")
		}
	}
	for _, label := range []string{e.DeviceModel, e.Firmware} {
		if len(label) > 80 || !communityLabel.MatchString(label) {
			return errors.New("invalid equipment label")
		}
	}
	if !communityHex(e.CoreCommit, 40) || !communityHex(e.PatchSHA256, 64) || !communityHex(e.CandidateSHA256, 64) {
		return errors.New("invalid evidence hash")
	}
	if !communityEnum(e.Channel, "stable", "beta", "dev") ||
		!communityEnum(e.Runtime, "native", "home_assistant", "simulator", "container", "unknown") ||
		!communityEnum(e.Arch, "arm64", "amd64") ||
		!communityEnum(e.Transport, "mqtt", "modbus", "http", "ocpp", "serial", "other") ||
		!communityEnum(e.Outcome, "pass", "fail", "observed", "unknown") ||
		!communityEnum(e.TestKind, "physical", "simulation", "isolated", "benchmark", "observation") ||
		!communityEnum(e.Suite, "core", "api", "drivers", "control") {
		return errors.New("invalid evidence classification")
	}
	if e.FaultCode != "" && CommunityCaseComponent(r.Category, e.FaultCode) == "" {
		return errors.New("fault code does not match the case category")
	}
	if e.OccurredAt != "" {
		if _, err := time.Parse(time.RFC3339, e.OccurredAt); err != nil {
			return errors.New("invalid observation time")
		}
	}
	if m := e.Measurement; m != nil {
		if m.Metric == "" || !communityEnum(m.Metric, "boot_ms", "planner_ms", "dispatch_ms", "rss_bytes", "observed_w") ||
			m.Samples < 1 || m.Samples > 1_000_000 || !communityMeasurement(m.Value) ||
			m.Baseline != nil && !communityMeasurement(*m.Baseline) {
			return errors.New("invalid measurement evidence")
		}
	}
	return nil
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

func communityMeasurement(value int64) bool {
	const limit = 1 << 50
	return value >= -limit && value <= limit
}

func CommunityCaseComponent(category, code string) string {
	switch category {
	case "crash":
		switch code {
		case "panic", "unclean_restart", "oom_kill", "process_exit", "process_signal", "trial_interrupted":
			return "core"
		}
	case "configuration":
		switch code {
		case "invalid_config", "config_reload", "missing_binding", "startup_config", "selection_failed", "exec_failed", "probation_recovery":
			return "setup"
		}
	case "performance":
		switch code {
		case "planner_timeout", "slow_planner", "planner_fallback", "slow_boot", "slow_dispatch":
			return "planner"
		}
	case "hardware":
		switch code {
		case "driver_offline", "driver_timeout", "driver_decode", "missing_measurement", "driver_observed":
			return "driver"
		}
	}
	return ""
}

// KnowledgeKey carries only an allowlisted fault and its diagnostic context.
// A field observation may suggest a match; the service decides what is proven.
func (r CommunityCaseReport) KnowledgeKey() string {
	e := r.Evidence
	component := CommunityCaseComponent(r.Category, e.FaultCode)
	if component == "" || component == "driver" && e.DriverID == "" {
		return ""
	}
	var driver string
	if component == "driver" {
		driver = strings.ToLower(e.DriverID)
	}
	key := strings.Join([]string{"ftw.community.group/1", component, r.Category, e.FaultCode, driver}, "\n")
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
