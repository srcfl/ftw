// Package statsrelaytest is a fake FTW Cloud energy route for tests. It reads
// a report as POST /v1/energy does and keeps the reports for the test to
// read.
package statsrelaytest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/statsrelay"
	"github.com/srcfl/ftw/go/protocol/energywire"
	"github.com/srcfl/ftw/go/protocol/reportwire"
)

// Cloud is a fake FTW Cloud.
type Cloud struct {
	*httptest.Server

	mu     sync.Mutex
	now    time.Time
	energy []energywire.Report
	last   int

	headers []http.Header
	sizes   []int
}

// NewDirect starts a fake FTW Cloud whose clock reads now, and a client
// posting straight to it.
func NewDirect(t testing.TB, now time.Time) (*statsrelay.Client, *Cloud) {
	t.Helper()
	c := &Cloud{now: now}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.headers = append(c.headers, r.Header.Clone())
		c.sizes = append(c.sizes, len(body))
		c.mu.Unlock()
		if r.Header.Get("Content-Type") != statsrelay.DirectType {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		w.WriteHeader(c.add(body))
	}))
	t.Cleanup(c.Close)
	return statsrelay.NewDirect(c.URL, nil).WithClock(func() time.Time { return now }), c
}

// Headers is what came with each request, and Sizes each body's length.
func (c *Cloud) Headers() []http.Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]http.Header(nil), c.headers...)
}

func (c *Cloud) Sizes() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.sizes...)
}

func (c *Cloud) add(msg []byte) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last = http.StatusBadRequest
	report, ok := reportwire.Read(msg)
	if !ok || !reportwire.Fresh(report.Day, c.now) {
		return c.last
	}
	if r, err := energywire.Decode(report.Body, c.now); err == nil {
		c.energy, c.last = append(c.energy, r), http.StatusNoContent
	}
	return c.last
}

// Energy is every energy report FTW Cloud took.
func (c *Cloud) Energy() []energywire.Report {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]energywire.Report(nil), c.energy...)
}

// Answered is the last status FTW Cloud gave a report.
func (c *Cloud) Answered() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}
