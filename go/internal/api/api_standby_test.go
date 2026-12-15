package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/srcfl/ftw/go/internal/standby"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestHealthIncludesStandbyWhenEnabled(t *testing.T) {
	srv := New(&Deps{
		Tel: telemetry.NewStore(),
		StandbyStatus: func() standby.Status {
			return standby.Status{
				Enabled:        true,
				State:          standby.StateStandby,
				ActuationHeld:  true,
				PrimaryURL:     "http://primary.local:8080",
				PrimaryHealthy: true,
			}
		},
	})

	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var body struct {
		Status  string          `json:"status"`
		Standby *standby.Status `json:"standby"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /api/health: %v", err)
	}
	if body.Standby == nil {
		t.Fatal("expected standby object in /api/health")
	}
	if body.Standby.State != standby.StateStandby || !body.Standby.ActuationHeld {
		t.Fatalf("unexpected standby status: %+v", *body.Standby)
	}
}

func TestHealthOmitsStandbyWhenDisabled(t *testing.T) {
	srv := New(&Deps{
		Tel: telemetry.NewStore(),
		StandbyStatus: func() standby.Status {
			return standby.Status{Enabled: false, State: standby.StateDisabled}
		},
	})

	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode /api/health: %v", err)
	}
	if _, exists := raw["standby"]; exists {
		t.Fatalf("standby field should be omitted when disabled, got %v", raw["standby"])
	}
}
