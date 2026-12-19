package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A box set up to only measure says that nothing steers the site, so its
// page does not call it manual control.
func TestStatusSaysWhenTheBoxOnlyMeasures(t *testing.T) {
	status := func(measuring bool) map[string]any {
		t.Helper()
		srv := New(&Deps{
			Ctrl: control.NewState(0, 50, "meter"), CtrlMu: &sync.Mutex{}, Tel: telemetry.NewStore(),
			CapMu: &sync.RWMutex{}, CfgMu: &sync.RWMutex{}, Cfg: &config.Config{},
			SetupRuntimeMeasurementOnly: func() bool { return measuring },
		})
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	measuring := status(true)
	if measuring["control_authority"] != "none" || measuring["control_suspended_reason"] != "measurement_only" {
		t.Fatalf("measuring: authority %v, reason %v", measuring["control_authority"], measuring["control_suspended_reason"])
	}
	controlling := status(false)
	if controlling["control_authority"] != "ftw" {
		t.Fatalf("controlling: authority %v", controlling["control_authority"])
	}
	if reason, ok := controlling["control_suspended_reason"]; ok {
		t.Fatalf("controlling: unexpected reason %v", reason)
	}
}
