package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/prices"
	"github.com/srcfl/ftw/go/internal/state"
)

// /api/prices says when the download of today's prices failed and by when
// the box tries again, beside the (empty) list.
func TestPricesSayWhenTheDownloadFailed(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer down.Close()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := prices.FromConfig(&config.Price{Provider: "elprisetjustnu", Zone: "SE3", BaseURL: down.URL}, st, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if at, _ := svc.FetchFailure(); at > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the service never tried to download")
		}
		time.Sleep(10 * time.Millisecond)
	}
	svc.Stop()

	srv := &Server{deps: &Deps{Prices: svc}}
	rec := httptest.NewRecorder()
	srv.handlePrices(rec, httptest.NewRequest(http.MethodGet, "/api/prices", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	failed, _ := body["fetch_failed_at_ms"].(float64)
	retry, _ := body["retry_by_ms"].(float64)
	if failed <= 0 || retry <= failed {
		t.Fatalf("fetch_failed_at_ms %v, retry_by_ms %v; want a failure time and a later retry: %s", body["fetch_failed_at_ms"], body["retry_by_ms"], rec.Body.String())
	}
}
