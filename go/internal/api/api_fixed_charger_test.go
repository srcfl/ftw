package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/loadpoint"
)

func TestFixedChargeSetupAndLiveStatus(t *testing.T) {
	cfg := &config.Config{Drivers: []config.Driver{
		{Name: "adjustable", Lua: "home_assistant_charger.lua", Config: map[string]any{"max_a": 16}},
		{Name: "garage", Lua: "/data/driver-repository/effective/home_assistant_charger.lua", Config: map[string]any{"on_off": true, "max_a": 16}},
	}}
	mgr := loadpoint.NewManager()
	mgr.Load([]loadpoint.Config{{ID: "Zappi", DriverName: "garage", MinChargeW: 4140, MaxChargeW: 11000}, {ID: "Second", DriverName: "adjustable", MaxChargeW: 11000}})
	srv := New(&Deps{Cfg: cfg, CfgMu: &sync.RWMutex{}, Loadpoints: mgr})
	get := func(path string, dst any) {
		t.Helper()
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != 200 {
			t.Fatal(rr.Code, rr.Body.String())
		}
		if err := json.Unmarshal(rr.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
	var setup struct {
		Fixed map[string]config.FixedCharger `json:"fixed_chargers"`
	}
	get("/api/config", &setup)
	if len(setup.Fixed) != 1 || setup.Fixed["garage"].StepW != 11520 {
		t.Fatal(setup)
	}
	var live struct {
		Loadpoints []loadpointFeedbackView `json:"loadpoints"`
	}
	get("/api/loadpoints", &live)
	if len(live.Loadpoints) != 2 {
		t.Fatal(live)
	}
	for _, lp := range live.Loadpoints {
		if lp.DriverName == "garage" {
			if lp.FixedCharge == nil || *lp.FixedCharge != setup.Fixed["garage"] || lp.MaxChargeW != 11000 {
				t.Fatal(lp)
			}
		} else if lp.FixedCharge != nil {
			t.Fatal(lp)
		}
	}
}
