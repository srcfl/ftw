package statsrelay_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/statsrelay"
	"github.com/srcfl/ftw/go/internal/statsrelay/statsrelaytest"
	"github.com/srcfl/ftw/go/protocol/energywire"
	"github.com/srcfl/ftw/go/protocol/reportwire"
)

var now = time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)

// The client posts one padded request straight to FTW Cloud and believes
// only a 204.
func TestADirectReportGoesStraightToFTWCloud(t *testing.T) {
	if c := statsrelay.NewDirect(statsrelay.DirectURL, nil); c.Endpoint() != "https://cloud.ftw.energy/v1/energy" {
		t.Fatalf("direct goes to %q", c.Endpoint())
	}
	client, cloud := statsrelaytest.NewDirect(t, now)
	body, _ := json.Marshal(energywire.Report{Schema: energywire.Schema, Date: "2026-10-23", PVGeneration: 31})
	if err := client.Send(context.Background(), body); err != nil {
		t.Fatal(err)
	}
	if got := cloud.Energy(); len(got) != 1 || got[0].PVGeneration != 31 {
		t.Fatalf("FTW Cloud got %+v", got)
	}
	h := cloud.Headers()[0]
	if h.Get("Content-Type") != statsrelay.DirectType || h.Get("User-Agent") != "ftw-report" || cloud.Sizes()[0] != reportwire.RequestSize {
		t.Fatalf("headers %v, %d bytes", h, cloud.Sizes()[0])
	}
	if client.Endpoint() != cloud.URL {
		t.Fatalf("endpoint %q", client.Endpoint())
	}
	if err := client.Send(context.Background(), make([]byte, reportwire.RequestSize)); err == nil || len(cloud.Sizes()) != 1 {
		t.Fatal("a report too large for the padding went out")
	}
	for name, h := range map[string]http.HandlerFunc{
		"error":    func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) },
		"plain ok": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusTemporaryRedirect)
		},
	} {
		srv := httptest.NewServer(h)
		if err := statsrelay.NewDirect(srv.URL, nil).Send(context.Background(), body); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		srv.Close()
	}
}
