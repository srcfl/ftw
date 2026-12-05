package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The field report: a CTEK hybrid reads Modbus fine while its MQTT broker
// refuses FTW, and nothing said so. /api/status now names the broker and its
// reason, and src_state still says the readings are live.
func TestHandleStatusNamesADeadBrokerAndKeepsTheReadingsLive(t *testing.T) {
	tel := telemetry.NewStore()
	tel.Update("ctek", telemetry.DerEV, 0, nil, nil)
	tel.RecordDriverSuccess("ctek")
	tel.SetDriverLink("ctek", true, time.Now().Add(-time.Minute), "MQTT broker 192.168.1.50:1883: not authorised")
	tel.Update("meter", telemetry.DerMeter, 300, nil, nil)
	tel.RecordDriverSuccess("meter")
	// A broker restart, still within the grace.
	tel.SetDriverLink("meter", true, time.Now(), "MQTT broker 192.168.1.60:1883: connection lost")

	srv := New(&Deps{
		Tel:        tel,
		Ctrl:       &control.State{SiteMeterDriver: "meter"},
		CtrlMu:     &sync.Mutex{},
		CapMu:      &sync.RWMutex{},
		Capacities: map[string]float64{},
		CfgMu:      &sync.RWMutex{},
		Cfg:        &config.Config{Drivers: []config.Driver{{Name: "ctek"}, {Name: "meter"}}},
	})

	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Drivers map[string]map[string]any `json:"drivers"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	ctek := resp.Drivers["ctek"]
	if ctek["status"] != "degraded" || ctek["last_error"] != "MQTT broker 192.168.1.50:1883: not authorised" {
		t.Errorf("ctek = %v, want degraded with the broker's reason", ctek)
	}
	if ctek["src_state"] != "live" {
		t.Errorf("ctek src_state = %v; the broker must not change freshness", ctek["src_state"])
	}
	if meter := resp.Drivers["meter"]; meter["status"] != "ok" || meter["last_error"] != nil {
		t.Errorf("meter = %v, want ok with no error inside the grace", meter)
	}

	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	var health map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health["drivers_degraded"] != float64(1) || health["drivers_ok"] != float64(1) {
		t.Errorf("health = %v, want one degraded and one ok", health)
	}
}

// Support reads the help report, not the overview: it carries the broker too.
func TestSupportReportNamesADeadBroker(t *testing.T) {
	srv, _, tel := reportTestServer(t)
	tel.EnsureDriverHealth("ctek")
	tel.RecordDriverSuccess("ctek")
	tel.SetDriverLink("ctek", true, time.Now().Add(-time.Minute), "MQTT broker 192.168.1.50:1883: not authorised")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/support/report", nil))
	if want := "| ctek | degraded |"; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("report is missing %q", want)
	}
	if want := "MQTT broker 192.168.1.50:1883: not authorised |"; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("report is missing %q", want)
	}
}
