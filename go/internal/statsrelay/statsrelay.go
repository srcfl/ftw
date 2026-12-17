// Package statsrelay posts the box's daily energy report (package
// energyreport) straight to FTW Cloud's POST /v1/energy, as one padded
// request. FTW Cloud sees the box's address while the request is open, the
// way any website does, and keeps neither the address nor the report.
package statsrelay

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/srcfl/ftw/go/protocol/reportwire"
)

// DirectURL is FTW Cloud's route for the energy report. It is fixed at
// compile time, as in cloudlink: an address a household could change is one a
// support call could point at an attacker's. A local test build may set it
// with -ldflags -X.
var DirectURL = "https://cloud.ftw.energy/v1/energy"

// DirectType is the request's media type: a Binary HTTP message (RFC 9292).
const DirectType = "message/bhttp"

const (
	sendTimeout      = 30 * time.Second
	maxResponseBytes = 1 << 10
)

// Client posts reports to one endpoint.
type Client struct {
	url  string
	http *http.Client
	now  func() time.Time
}

// NewDirect is a client that posts each report to endpoint. Tests point it at
// a fake FTW Cloud.
func NewDirect(endpoint string, client *http.Client) *Client {
	if client == nil {
		client = &http.Client{Timeout: sendTimeout}
	} else {
		c := *client
		client = &c
	}
	// A redirect would resend the report to an address nobody chose.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{url: endpoint, http: client, now: time.Now}
}

// WithClock makes c stamp reports with the day now reads. Tests pin it to
// the fake FTW Cloud's clock, so a fixed test date stays fresh.
func (c *Client) WithClock(now func() time.Time) *Client {
	c.now = now
	return c
}

// Endpoint is where c posts, for Settings.
func (c *Client) Endpoint() string { return c.url }

// Send posts one report body. Only a 204 counts as delivered; the answer
// carries nothing else the box would read.
//
// Each call is one report: it draws a fresh id, which FTW Cloud counts once.
// Nothing retries; a retry of the same report would have to reuse its id, or
// FTW Cloud would count it twice.
func (c *Client) Send(ctx context.Context, body []byte) error {
	id := make([]byte, reportwire.IDBytes)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	msg, ok := reportwire.Request(reportwire.Report{ID: id, Day: c.now().UTC().Format(time.DateOnly), Body: body})
	if !ok {
		return errors.New("statsrelay: the report does not fit the padded request")
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(msg))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", DirectType)
	// Pinned, because Go's default names the runtime's version.
	req.Header.Set("User-Agent", "ftw-report")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("statsrelay: FTW Cloud answered %d", resp.StatusCode)
	}
	return nil
}
