package communitycase

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/srcfl/ftw/go/protocol"
)

const DefaultService = "https://cloud.ftw.energy"
const responseLimit = 12 << 10

// Signer signs a submission with the box's FTW Cloud key. It returns the
// 65-byte public point and the 64-byte signature, or ErrNotLinked.
type Signer func(message []byte) (publicKey, signature []byte, err error)

// ErrNotLinked means the box has no FTW Cloud key to sign with.
var ErrNotLinked = errors.New("turn on FTW Cloud to send a case")

type Service struct {
	URL  string
	http *http.Client
}

type serviceError struct {
	status int
}

func (e *serviceError) Error() string { return "FTW did not accept this case" }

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
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

// Submit sends one case, signed by the box, under its random token.
func (s *Service) Submit(ctx context.Context, token string, report protocol.CommunityCaseReport, sign Signer) (protocol.CommunityCaseReceipt, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(report); err != nil {
		return protocol.CommunityCaseReceipt{}, err
	}
	if sign == nil {
		return protocol.CommunityCaseReceipt{}, ErrNotLinked
	}
	key, signature, err := sign(protocol.CommunityCaseSigned(caseID(token), encoded.Bytes()))
	if err != nil {
		return protocol.CommunityCaseReceipt{}, ErrNotLinked
	}
	headers := http.Header{}
	headers.Set(protocol.CommunityBoxKeyHeader, base64.RawURLEncoding.EncodeToString(key))
	headers.Set(protocol.CommunityBoxSignatureHeader, base64.RawURLEncoding.EncodeToString(signature))
	var reply protocol.CommunityCaseReceipt
	if err := s.request(ctx, http.MethodPost, "/v1/community/cases", token, headers, encoded.Bytes(), &reply); err != nil {
		return reply, err
	}
	return bindReceipt(token, reply)
}

func (s *Service) Status(ctx context.Context, token string) (protocol.CommunityCaseReceipt, error) {
	var reply protocol.CommunityCaseReceipt
	if err := s.request(ctx, http.MethodGet, "/v1/community/cases/"+caseID(token), token, nil, nil, &reply); err != nil {
		return reply, err
	}
	return bindReceipt(token, reply)
}

func (s *Service) Withdraw(ctx context.Context, token string) error {
	return s.request(ctx, http.MethodDelete, "/v1/community/cases/"+caseID(token), token, nil, nil, nil)
}

func (s *Service) request(ctx context.Context, method, path, token string, headers http.Header, body []byte, reply any) error {
	r, err := http.NewRequestWithContext(ctx, method, s.URL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for name, values := range headers {
		r.Header[name] = values
	}
	r.Header.Set("Authorization", "Bearer "+token)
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
	if receipt.ID != caseID(token) || receipt.Status == "" || len(receipt.Status) > 32 ||
		!protocol.CommunityIssueURLValid(receipt.IssueURL) {
		return protocol.CommunityCaseReceipt{}, errors.New("invalid FTW case receipt")
	}
	return receipt, nil
}

// statusOf is the HTTP status FTW answered, or 0 for no answer.
func statusOf(err error) int {
	var answered *serviceError
	if errors.As(err, &answered) {
		return answered.status
	}
	return 0
}
