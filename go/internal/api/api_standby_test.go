package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
				TakeoverMode:   standby.TakeoverManual,
				ActuationHeld:  true,
				PrimaryURL:     "http://primary.local:8080",
				PrimaryHealthy: true,
				OwnHealthy:     true,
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

func TestStandbyTakeoverAndReleaseEndpoints(t *testing.T) {
	g := standby.New(standby.Options{
		Enabled:      true,
		PrimaryURL:   "http://primary.local:8080",
		TakeoverMode: standby.TakeoverManual,
	})
	srv := New(&Deps{
		Tel:             telemetry.NewStore(),
		StandbyStatus:   g.Snapshot,
		StandbyTakeover: g.Takeover,
		StandbyRelease:  g.Release,
	})

	// Takeover is refused until the primary has been checked once.
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/standby/takeover", nil))
	if w.Code != http.StatusConflict || g.State() != standby.StateStandby {
		t.Fatalf("takeover before the first probe = %d in %q, want 409 in standby", w.Code, g.State())
	}

	// Takeover succeeds when primary has never been seen healthy.
	g.Observe(errors.New("connection refused"), time.Now())
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/standby/takeover", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("takeover status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if g.State() != standby.StateActive {
		t.Fatalf("state after takeover = %q, want active", g.State())
	}

	// Release returns to passive standby.
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/standby/release", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("release status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if g.State() != standby.StateStandby {
		t.Fatalf("state after release = %q, want standby", g.State())
	}

	// Disabled returns 503.
	disabledSrv := New(&Deps{Tel: telemetry.NewStore()})
	w = httptest.NewRecorder()
	disabledSrv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/standby/takeover", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled takeover status = %d, want 503", w.Code)
	}
}
