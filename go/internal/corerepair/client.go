// Package corerepair connects Core to the operator-configured, isolated build
// host. The assistant cannot set a runner address or send a command.
package corerepair

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"
)

const Timeout = 45 * time.Minute
const receiptLimit = 8 << 10

type Job struct {
	ID         string `json:"id"`
	BaseCommit string `json:"base_commit"`
	Suite      string `json:"suite"`
	SHA256     string `json:"sha256"`
	Patch      string `json:"patch"`
}

// Receipt whitelists proof fields. Runner logs, paths and other data are
// never returned to the assistant.
type Receipt struct {
	Schema             int    `json:"schema"`
	BaseCommit         string `json:"base_commit"`
	BaseArchiveSHA256  string `json:"base_archive_sha256,omitempty"`
	PatchSHA256        string `json:"patch_sha256"`
	CandidateSHA256    string `json:"candidate_sha256,omitempty"`
	Suite              string `json:"suite"`
	BinaryStartupCheck string `json:"binary_startup_check,omitempty"`
	ImageID            string `json:"image_id,omitempty"`
	Status             string `json:"status"`
	Stage              string `json:"stage"`
	ExitCode           *int   `json:"exit_code"`
}

type Runner interface {
	Test(context.Context, Job) (Receipt, error)
}

type Client struct {
	http     *http.Client
	endpoint string
	token    string
}

func IsHex(value string, length int) bool {
	_, err := hex.DecodeString(value)
	return len(value) == length && err == nil && value == strings.ToLower(value)
}

func CleanBuildCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var revision, modified string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value
		}
	}
	if modified != "false" || !IsHex(revision, 40) {
		return ""
	}
	return revision
}

func NewClient(endpoint, token, certificateSHA256 string) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		!IsHex(token, 64) || !IsHex(certificateSHA256, 64) {
		return nil, errors.New("invalid Core repair worker settings")
	}
	pin, _ := hex.DecodeString(certificateSHA256)
	httpClient := &http.Client{
		Timeout: Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			TLSHandshakeTimeout: 5 * time.Second,
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS13,
				// Worker certificates are signed locally. Only the exact
				// leaf the owner pinned can authenticate the runner.
				InsecureSkipVerify: true,
				VerifyConnection: func(state tls.ConnectionState) error {
					if len(state.PeerCertificates) != 0 {
						cert := state.PeerCertificates[0]
						got := sha256.Sum256(cert.Raw)
						if subtle.ConstantTimeCompare(pin, got[:]) == 1 &&
							!time.Now().Before(cert.NotBefore) && time.Now().Before(cert.NotAfter) {
							return nil
						}
					}
					return errors.New("Core repair worker certificate does not match")
				},
			},
		},
	}
	u.Path = ""
	return &Client{http: httpClient, endpoint: u.String(), token: token}, nil
}

func (c *Client) Test(ctx context.Context, job Job) (Receipt, error) {
	var ready struct {
		BaseCommit string `json:"base_commit"`
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := c.request(probe, http.MethodGet, "/v1/ready", nil, &ready)
	cancel()
	if err != nil || ready.BaseCommit != job.BaseCommit {
		return Receipt{}, errors.New("the repair worker has not prepared this exact Core source")
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(job); err != nil {
		return Receipt{}, err
	}
	var result struct {
		ID      string  `json:"id"`
		Receipt Receipt `json:"receipt"`
	}
	if err := c.request(ctx, http.MethodPost, "/v1/test", body.Bytes(), &result); err != nil {
		return Receipt{}, err
	}
	if result.ID != job.ID || !result.Receipt.Matches(job) {
		return Receipt{}, errors.New("the repair worker returned a result for a different job or without test proof")
	}
	return result.Receipt, nil
}

func (c *Client) request(ctx context.Context, method, path string, body []byte, reply any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("could not reach the configured repair worker")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("the repair worker could not accept this job")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, receiptLimit+1))
	if err != nil || len(raw) > receiptLimit || json.Unmarshal(raw, reply) != nil {
		return errors.New("the repair worker returned an invalid response")
	}
	return nil
}

func (r Receipt) Matches(job Job) bool {
	if r.Schema != 1 || r.BaseCommit != job.BaseCommit || r.PatchSHA256 != job.SHA256 || r.Suite != job.Suite {
		return false
	}
	if r.BaseArchiveSHA256 != "" && !IsHex(r.BaseArchiveSHA256, 64) ||
		r.CandidateSHA256 != "" && !IsHex(r.CandidateSHA256, 64) ||
		r.ImageID != "" && (!strings.HasPrefix(r.ImageID, "sha256:") || !IsHex(strings.TrimPrefix(r.ImageID, "sha256:"), 64)) {
		return false
	}
	switch r.BinaryStartupCheck {
	case "", "passed", "failed":
	default:
		return false
	}
	switch r.Status {
	case "passed":
		return r.Stage == "complete" && r.ExitCode != nil && *r.ExitCode == 0 &&
			r.BinaryStartupCheck == "passed" && r.CandidateSHA256 != "" && r.ImageID != "" && r.BaseArchiveSHA256 != ""
	case "failed", "stopped":
		switch r.Stage {
		case "prepare", "apply", "build", "startup", "test":
			return true
		}
	}
	return false
}
