package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestHealthShowsRejectedPrimaryHistory(t *testing.T) {
	srv, st := newSeriesTestServer(t)
	srv.deps.Tel = telemetry.NewStore()
	if err := st.EnqueueTelemetryTick(nil, []state.Sample{{Driver: "meter", Metric: "power", Value: math.NaN()}}, nil); err == nil {
		t.Fatal("invalid tick accepted")
	}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	var body struct {
		Status  string `json:"status"`
		History struct {
			Engine  string                    `json:"engine"`
			Archive string                    `json:"archive"`
			Writer  state.HistoryWriterStatus `json:"writer"`
		} `json:"history_storage"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rr.Code != 200 || body.Status != "degraded" || body.History.Engine != "sqlite" || body.History.Archive != "sqlite" || body.History.Writer.Rejected != 1 || body.History.Writer.Committed != 0 {
		t.Fatalf("health hid a collection error: %s", rr.Body.String())
	}
}

func TestHealthShowsFailedArchiveAndRecovery(t *testing.T) {
	srv, st := newSeriesTestServer(t)
	srv.deps.Tel = telemetry.NewStore()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.MaintainPlainHistory(ctx, time.Now()); err == nil {
		t.Fatal("cancelled maintenance succeeded")
	}
	check := func(want string) {
		t.Helper()
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		var body struct {
			Status  string `json:"status"`
			History struct {
				Maintenance state.HistoryMaintenanceStatus `json:"maintenance"`
			} `json:"history_storage"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Status != want || body.History.Maintenance.Failures != 1 || body.History.Maintenance.LastFailureMS == 0 {
			t.Fatalf("maintenance status missing: %s", rr.Body.String())
		}
	}
	check("degraded")
	if err := st.MaintainPlainHistory(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	check("ok")
	status := st.HistoryMaintenanceStatus()
	if status.State != "complete" || status.LastError != "" || status.LastFailureError == "" || status.LastSuccessMS == 0 {
		t.Fatalf("recovery status=%+v", status)
	}
}

// The import of old history is gone. Older readers of /api/health still look
// for its status, so it stays and says the history is whole.
func TestHealthKeepsTheMigrationFields(t *testing.T) {
	srv, _ := newSeriesTestServer(t)
	srv.deps.Tel = telemetry.NewStore()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	var body struct {
		History struct {
			Migration map[string]any `json:"migration"`
			Series    map[string]any `json:"series_hour"`
		} `json:"history_storage"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"state": "complete", "phase": "complete", "history_complete": true, "bytes_estimated": false,
		"files_done": 0.0, "files_total": 0.0, "rows_done": 0.0, "current_source_rows_done": 0.0,
		"started_at_ms": 0.0, "updated_at_ms": 0.0, "elapsed_ms": 0.0,
	}
	if !reflect.DeepEqual(body.History.Migration, want) {
		t.Errorf("migration = %v, want %v", body.History.Migration, want)
	}
	if body.History.Series["state"] != "complete" || body.History.Series["ready"] != true {
		t.Errorf("series_hour = %v", body.History.Series)
	}
}
