package communitycase

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/protocol"
)

const DefaultService = "https://cloud.ftw.energy"
const responseLimit = 12 << 10

type Knowledge struct {
	Key            string   `json:"case_key"`
	Component      string   `json:"component"`
	Category       string   `json:"classification"`
	FaultCode      string   `json:"summary_code"`
	Versions       []string `json:"versions"`
	ResolutionCode string   `json:"resolution_code"`
	IssueURL       string   `json:"issue_url,omitempty"`
}

type Service struct {
	URL  string
	http *http.Client
}

type serviceError struct {
	status int
}

func (e *serviceError) Error() string { return "FTW could not accept this case yet" }

func NewService(endpoint string) (*Service, error) {
	if endpoint == "" {
		endpoint = DefaultService
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("invalid FTW cases service address")
	}
	u.Path = ""
	return &Service{URL: u.String(), http: &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (s *Service) Submit(ctx context.Context, token string, report protocol.CommunityCaseReport) (protocol.CommunityCaseReceipt, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(report); err != nil {
		return protocol.CommunityCaseReceipt{}, err
	}
	var reply protocol.CommunityCaseReceipt
	err := s.request(ctx, http.MethodPost, "/v1/community/cases", token, encoded.Bytes(), &reply)
	if err != nil {
		return reply, err
	}
	return bindReceipt(token, reply)
}

func (s *Service) Status(ctx context.Context, token string) (protocol.CommunityCaseReceipt, error) {
	var reply protocol.CommunityCaseReceipt
	if err := s.request(ctx, http.MethodGet, "/v1/community/cases/"+caseID(token), token, nil, &reply); err != nil {
		return reply, err
	}
	return bindReceipt(token, reply)
}

func (s *Service) Withdraw(ctx context.Context, token string) error {
	return s.request(ctx, http.MethodDelete, "/v1/community/cases/"+caseID(token), token, nil, nil)
}

func (s *Service) Lookup(ctx context.Context, signature string, evidence protocol.CommunityCaseEvidence) ([]Knowledge, error) {
	if signature == "" {
		return []Knowledge{}, nil
	}
	var reply struct {
		Schema  int         `json:"schema"`
		Entries []Knowledge `json:"entries"`
	}
	if err := s.request(ctx, http.MethodGet, "/v1/community/knowledge?signature="+url.QueryEscape(signature), "", nil, &reply); err != nil {
		return nil, err
	}
	if reply.Schema != 1 || len(reply.Entries) > 12 {
		return nil, errors.New("invalid FTW case knowledge")
	}
	known := make([]Knowledge, 0, len(reply.Entries))
	for _, entry := range reply.Entries {
		if entry.FaultCode == evidence.FaultCode && entry.applies(evidence) {
			known = append(known, entry)
		}
	}
	return known, nil
}

func (k Knowledge) applies(evidence protocol.CommunityCaseEvidence) bool {
	b, err := hex.DecodeString(k.Key)
	if err != nil || len(b) != sha256.Size || protocol.CommunityCaseComponent(k.Category, k.FaultCode) != k.Component {
		return false
	}
	switch k.ResolutionCode {
	case "update_core", "update_driver", "check_connection", "check_configuration", "monitor", "known_limitation":
	default:
		return false
	}
	if len(k.Versions) == 0 || len(k.Versions) > 12 || evidence.CoreVersion == "" ||
		!slices.ContainsFunc(k.Versions, func(v string) bool {
			return strings.TrimPrefix(v, "v") == strings.TrimPrefix(evidence.CoreVersion, "v")
		}) {
		return false
	}
	if k.IssueURL != "" {
		addr, err := url.Parse(k.IssueURL)
		if err != nil || addr.Scheme != "https" || addr.Host != "github.com" ||
			addr.User != nil || addr.RawQuery != "" || addr.Fragment != "" ||
			!strings.HasPrefix(addr.EscapedPath(), "/srcfl/ftw/issues/") {
			return false
		}
		issue := strings.TrimPrefix(addr.EscapedPath(), "/srcfl/ftw/issues/")
		if issue == "" || strings.IndexFunc(issue, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return false
		}
	}
	return true
}

func (s *Service) request(ctx context.Context, method, path, token string, body []byte, reply any) error {
	r, err := http.NewRequestWithContext(ctx, method, s.URL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.http.Do(r)
	if err != nil {
		return errors.New("FTW cases is unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent && reply == nil {
		return nil
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return &serviceError{status: resp.StatusCode}
	}
	if reply == nil {
		return errors.New("invalid FTW case response")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if err != nil || len(data) > responseLimit || json.Unmarshal(data, reply) != nil {
		return errors.New("invalid FTW case response")
	}
	return nil
}

func caseID(token string) string {
	key, _ := hex.DecodeString(token)
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:16])
}

func bindReceipt(token string, receipt protocol.CommunityCaseReceipt) (protocol.CommunityCaseReceipt, error) {
	if receipt.ID != caseID(token) || receipt.Status == "" || len(receipt.Status) > 32 {
		return protocol.CommunityCaseReceipt{}, errors.New("invalid FTW case receipt")
	}
	return receipt, nil
}
