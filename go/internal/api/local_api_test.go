package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/prices"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// docs/local-api.md promises these fields to programs FTW does not ship. A
// failure here means such a program breaks: keep the field, or ask the owner
// before changing the promise. The values also hold sign and unit.
func localAPIPromise(start time.Time) map[string]map[string]any {
	return map[string]map[string]any{
		"/api/status": {
			"grid_w": 1500.0, "pv_w": -2000.0, "bat_w": 500.0, "bat_soc": 0.4,
			"ev_w": 1400.0, "load_w": 1600.0, "load_quality": "measured",
			"energy.today.import_wh": 20.0, "energy.today.export_wh": 0.0, "energy.today.pv_wh": 10.0,
			"energy.today.bat_charged_wh": 5.0, "energy.today.bat_discharged_wh": 0.0, "energy.today.load_wh": 25.0,
		},
		"/api/prices": {
			"currency": "SEK", "items[].slot_ts_ms": float64(start.UnixMilli()), "items[].slot_len_min": 15.0,
			"items[].spot_ore_kwh": 80.0, "items[].total_ore_kwh": 150.0,
		},
		"/api/mpc/plan": {
			"plan.actions[].slot_start_ms": float64(start.UnixMilli()), "plan.actions[].slot_len_min": 15.0,
			"plan.actions[].grid_w": 2500.0, "plan.actions[].battery_w": 2000.0, "plan.actions[].pv_w": -100.0,
			"plan.actions[].load_w": 600.0, "plan.actions[].soc": 0.55,
		},
		"/api/energy/daily": {
			"days[].day": start.Format("2006-01-02"), "days[].import_wh": 20.0, "days[].export_wh": 0.0, "days[].pv_wh": 10.0,
			"days[].bat_charged_wh": 5.0, "days[].bat_discharged_wh": 0.0, "days[].load_wh": 25.0,
		},
		"/api/loadpoints": {
			"loadpoints[].id": "garage", "loadpoints[].charger.available": true, "loadpoints[].plugged_in": true,
			"loadpoints[].current_power_w": 1400.0, "loadpoints[].delivered_wh_session": 300.0,
		},
	}
}

func TestLocalAPISendsWhatItsPagePromises(t *testing.T) {
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if now.Sub(midnight) < 2*time.Minute {
		t.Skip("need two elapsed minutes in the current day")
	}
	start := now.Add(-time.Minute)
	srv, _ := newLocalAPIServer(t, midnight, start)
	for path, fields := range localAPIPromise(start) {
		query := ""
		if path == "/api/energy/daily" {
			query = "?days=1"
		}
		body := readLocalAPI(t, srv, path+query)
		for field, want := range fields {
			got, ok := localAPIField(body, field)
			if w, number := want.(float64); number && ok {
				g, isNumber := got.(float64)
				ok = isNumber && math.Abs(g-w) < 1e-6
			} else {
				ok = ok && got == want
			}
			if !ok {
				t.Errorf("%s: %s = %v, want %v", path, field, got, want)
			}
		}
	}
}

// The page says null means unknown. A zero would read as a home at rest.
func TestLocalAPISendsNullForWhatItCannotRead(t *testing.T) {
	now := time.Now()
	srv, tel := newLocalAPIServer(t, now.Add(-2*time.Minute), now)
	for _, name := range []string{"meter", "solar", "battery", "easee"} {
		tel.DriverHealthMut(name).SetOffline()
	}
	body := readLocalAPI(t, srv, "/api/status")
	for _, field := range []string{"grid_w", "pv_w", "bat_w", "bat_soc", "ev_w", "load_w"} {
		if got, ok := localAPIField(body, field); !ok || got != nil {
			t.Errorf("%s = %v (present %v), want null", field, got, ok)
		}
	}
	if got, _ := localAPIField(body, "load_quality"); got != "unknown" {
		t.Errorf("load_quality = %v, want unknown", got)
	}
}

func TestLocalAPINeedsNoSignInAtHome(t *testing.T) {
	resetLANGuesses(t)
	for path := range localAPIPromise(time.Now()) {
		req := lanAuthRequest(http.MethodGet, "http://ftw.local:8080"+path, "192.168.1.10:43210", "")
		if rr := serveLANAuth(lanAuthPolicy(testHousePassword), req, nil); rr.Code != http.StatusNoContent {
			t.Errorf("%s asks for a sign-in: %d", path, rr.Code)
		}
	}
}

// The page and the promise above name the same fields.
func TestLocalAPIPageListsThePromisedFields(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "local-api.md"))
	if err != nil {
		t.Fatal(err)
	}
	promise := localAPIPromise(time.Now())
	listed := map[string]bool{}
	path := ""
	for _, line := range strings.Split(string(page), "\n") {
		if strings.HasPrefix(line, "## ") {
			path = strings.Trim(strings.TrimPrefix(line, "## "), "`")
		}
		rest, row := strings.CutPrefix(line, "| `")
		if !row {
			continue
		}
		field, _, _ := strings.Cut(rest, "`")
		listed[path+" "+field] = true
		if _, ok := promise[path][field]; !ok {
			t.Errorf("the page lists %s %s, but no test holds it", path, field)
		}
	}
	for path, fields := range promise {
		for field := range fields {
			if !listed[path+" "+field] {
				t.Errorf("the page does not list %s %s", path, field)
			}
		}
	}
}

// newLocalAPIServer is a home with a meter, solar, a battery and a charging
// car, two minutes of history from since, and one price and plan slot at start.
func newLocalAPIServer(t *testing.T, since, start time.Time) (*Server, *telemetry.Store) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for i := range 2 {
		if err := st.RecordHistory(state.HistoryPoint{TsMs: since.Add(time.Duration(i) * time.Minute).UnixMilli(),
			GridW: 1200, PVW: -600, BatW: 300, LoadW: 1500, JSON: `{}`}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SavePrices([]state.PricePoint{{Zone: "SE3", SlotTsMs: start.UnixMilli(), SlotLenMin: 15,
		SpotOreKwh: 80, TotalOreKwh: 150, Source: "test"}}); err != nil {
		t.Fatal(err)
	}

	tel := telemetry.NewStore()
	soc := 0.4
	tel.Update("meter", telemetry.DerMeter, 1500, nil, nil)
	tel.Update("solar", telemetry.DerPV, -2000, nil, nil)
	tel.Update("battery", telemetry.DerBattery, 500, &soc, nil)
	tel.Update("easee", telemetry.DerEV, 1400, nil, json.RawMessage(`{"is_online":true,"connected":true,"charging":true}`))
	for _, name := range []string{"meter", "solar", "battery", "easee"} {
		tel.RecordDriverSuccess(name)
	}

	plan := &mpc.Service{}
	plan.InstallPlan(mpc.Plan{GeneratedAtMs: start.UnixMilli(), Actions: []mpc.Action{{SlotStartMs: start.UnixMilli(),
		SlotLenMin: 15, GridW: 2500, BatteryW: 2000, PVW: -100, LoadW: 600, SoC: 0.55}}},
		mpc.Params{Mode: mpc.ModeArbitrage, CapacityWh: 10000, ChargeEfficiency: 1}, "")

	chargers := loadpoint.NewManager()
	chargers.Load([]loadpoint.Config{{ID: "garage", DriverName: "easee"}})
	chargers.Observe("garage", true, 1400, 300, true)

	return New(&Deps{
		State: st, Tel: tel, MPC: plan, Loadpoints: chargers,
		Prices: &prices.Service{Store: st, Zone: "SE3", Currency: "SEK"},
		Ctrl:   &control.State{SiteMeterDriver: "meter"}, CtrlMu: &sync.Mutex{},
		CapMu: &sync.RWMutex{}, Capacities: map[string]float64{"battery": 10_000},
		CfgMu: &sync.RWMutex{}, Cfg: &config.Config{},
	}), tel
}

func readLocalAPI(t *testing.T, srv *Server, target string) any {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
	var body any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); rr.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d (%v): %s", target, rr.Code, err, rr.Body.String())
	}
	return body
}

// localAPIField follows a field as the page writes it: a dot goes into an
// object, [] takes a list's first row.
func localAPIField(body any, field string) (any, bool) {
	for _, part := range strings.Split(field, ".") {
		name, list := strings.CutSuffix(part, "[]")
		object, ok := body.(map[string]any)
		if !ok {
			return nil, false
		}
		if body, ok = object[name]; !ok {
			return nil, false
		}
		if list {
			rows, _ := body.([]any)
			if len(rows) == 0 {
				return nil, false
			}
			body = rows[0]
		}
	}
	return body, true
}
