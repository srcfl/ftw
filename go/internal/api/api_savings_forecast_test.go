package api

import (
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/savings"
	"github.com/srcfl/ftw/go/internal/state"
	_ "modernc.org/sqlite"
)

// forecastSite is a box at some moment today: prices for the day, the
// battery at 50 % at the midnight that began it, and a plan from now to
// midnight that serves a 1 kW load from the battery and leaves it at 30 %.
type forecastSite struct {
	now, midnight, next time.Time
	dir                 string
	st                  *state.Store
	plan                mpc.Plan
}

const (
	forecastCapacityWh = 10_000.0
	forecastPrice      = 100.0
)

func newForecastSite(t *testing.T, levelAtMidnight bool) *forecastSite {
	t.Helper()
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if now.Sub(midnight) < 2*time.Minute {
		t.Skip("too close to local midnight")
	}
	next := midnight.AddDate(0, 0, 1)
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SavePrices([]state.PricePoint{{
		Zone: "SE3", SlotTsMs: midnight.UnixMilli(), SlotLenMin: int(next.Sub(midnight) / time.Minute),
		SpotOreKwh: 80, TotalOreKwh: forecastPrice, Source: "test",
	}}); err != nil {
		t.Fatal(err)
	}
	// Hours after midnight say nothing about the level the day began with.
	samples := []state.Sample{{Driver: "bat", Metric: batterySOCMetric, TsMs: midnight.Add(time.Hour).UnixMilli(), Value: 70, Unit: "%"}}
	if levelAtMidnight {
		samples = append(samples,
			state.Sample{Driver: "bat", Metric: batterySOCMetric, TsMs: midnight.Add(-time.Minute).UnixMilli(), Value: 50, Unit: "%"},
			state.Sample{Driver: "bat", Metric: batterySOCMetric, TsMs: midnight.Add(time.Minute).UnixMilli(), Value: 50, Unit: "%"})
	}
	if err := st.RecordSamples(samples); err != nil {
		t.Fatal(err)
	}

	// Quarter-hour slots from the one now is in to midnight. The battery
	// covers the load and falls evenly from 90 % to 30 %.
	first := now.Truncate(15 * time.Minute)
	n := int(next.Sub(first) / (15 * time.Minute))
	plan := mpc.Plan{GeneratedAtMs: now.UnixMilli(), CapacityWh: forecastCapacityWh, InitialSoC: 0.9}
	for i := 0; i < n; i++ {
		plan.Actions = append(plan.Actions, mpc.Action{
			SlotStartMs: first.Add(time.Duration(i) * 15 * time.Minute).UnixMilli(), SlotLenMin: 15,
			PriceOre: forecastPrice, SpotOre: 80, LoadW: 1000, BatteryW: -1000, GridW: 0,
			SoC: 0.9 - 0.6*float64(i+1)/float64(n),
		})
	}
	return &forecastSite{now: now, midnight: midnight, next: next, dir: dir, st: st, plan: plan}
}

// ledgerDay writes every hour of today so far to the ledger. A 500 W load
// runs all day; in the first hour the battery also buys 2 kWh, so the day
// is 200 öre down so far.
func (f *forecastSite) ledgerDay(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite", state.HistoryDatabasePath(filepath.Join(f.dir, "t.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insert := `INSERT INTO energy_ledger_entries VALUES(1,'site',?,?,3600000,?,'hardware_counter','measured','counter',1,?)`
	for h := f.midnight; h.Before(f.now); h = h.Add(time.Hour) {
		flows := map[string]float64{"consumer_use": 500, "grid_import": 500}
		if h.Equal(f.midnight) {
			flows["grid_import"] = 2500
		}
		for flow, wh := range flows {
			if _, err := db.Exec(insert, flow, h.UnixMilli(), wh, h.UnixMilli()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// pointLogDay records today so far as five-minute samples on the older
// point log: the grid serves a 1 kW load, so the day is even so far.
func (f *forecastSite) pointLogDay(t *testing.T) {
	t.Helper()
	for ts := f.midnight; ts.Before(f.now); ts = ts.Add(5 * time.Minute) {
		if err := f.st.RecordHistory(state.HistoryPoint{TsMs: ts.UnixMilli(), GridW: 1000, LoadW: 1000}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.st.RecordHistory(state.HistoryPoint{TsMs: f.now.UnixMilli(), GridW: 1000, LoadW: 1000}); err != nil {
		t.Fatal(err)
	}
}

func (f *forecastSite) server(plan *mpc.Plan) *Server {
	deps := &Deps{
		State: f.st,
		Cfg: &config.Config{
			Price:   &config.Price{Zone: "SE3"},
			Drivers: []config.Driver{{Name: "bat", BatteryCapacityWh: forecastCapacityWh}},
		},
		CfgMu: &sync.RWMutex{},
	}
	if plan != nil {
		svc := &mpc.Service{}
		svc.InstallPlan(*plan, mpc.Params{Mode: mpc.ModePassiveArbitrage, CapacityWh: forecastCapacityWh}, "")
		deps.MPC = svc
	}
	return New(deps)
}

func todayRow(t *testing.T, srv *Server) map[string]any {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/savings/daily?days=2", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Days []map[string]any `json:"days"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Days) != 2 {
		t.Fatalf("days = %s", rr.Body.String())
	}
	if _, ok := body.Days[0]["forecast"]; ok {
		t.Fatalf("yesterday carries a forecast: %v", body.Days[0])
	}
	return body.Days[1]
}

// The forecast adds the plan's rest of today to the saving so far, on the
// ledger and on the older point log, and charges the day for the 2 kWh of
// yesterday's energy it spends.
func TestSavingsDailyForecastsTodayFromThePlan(t *testing.T) {
	for _, path := range []string{"ledger", "point log"} {
		t.Run(path, func(t *testing.T) {
			f := newForecastSite(t, true)
			soFar := 0.0
			if path == "ledger" {
				f.ledgerDay(t)
				soFar = -200
			} else {
				f.pointLogDay(t)
			}
			row := todayRow(t, f.server(&f.plan))
			if got := numberFromMap(row, "saved_ore"); math.Abs(got-soFar) > 0.5 {
				t.Fatalf("saved so far = %v, want %v", got, soFar)
			}
			forecast, ok := row["forecast"].(map[string]any)
			if !ok {
				t.Fatalf("no forecast on today's row: %v", row)
			}
			// The battery covers 1 kW of load from now to midnight. The 2 kWh
			// it spends below the day's starting level cost today's price.
			planSaved := f.next.Sub(f.now).Hours() * 1 * forecastPrice
			stored := (0.3 - 0.5) * forecastCapacityWh
			storedOre := stored / 1000 * forecastPrice
			for key, want := range map[string]float64{
				"plan_saved_ore":       planSaved,
				"closing_saved_ore":    soFar + planSaved,
				"stored_wh":            stored,
				"stored_ore":           storedOre,
				"stored_value_ore_kwh": forecastPrice,
				"saved_ore":            soFar + planSaved + storedOre,
				"generated_at_ms":      float64(f.plan.GeneratedAtMs),
			} {
				if got, ok := forecast[key].(float64); !ok || math.Abs(got-want) > 1 {
					t.Errorf("forecast.%s = %v, want %v", key, forecast[key], want)
				}
			}
			if forecast["basis"] != savings.ForecastBasis {
				t.Errorf("forecast.basis = %v", forecast["basis"])
			}
		})
	}
}

// No forecast field at all when it cannot be said.
func TestSavingsDailyForecastAbsentWhenUnknown(t *testing.T) {
	f := newForecastSite(t, true)
	f.ledgerDay(t)
	short := f.plan
	short.Actions = short.Actions[:len(short.Actions)-1]
	old := f.plan
	old.GeneratedAtMs = f.now.Add(-mpc.MaxPlanAge - time.Minute).UnixMilli()
	// The level at 01:00 is no stand-in for the level at midnight.
	unknown := newForecastSite(t, false)
	unknown.ledgerDay(t)
	// A day with nothing measured so far has no saving to build on.
	unmeasured := newForecastSite(t, true)
	cases := map[string]*Server{
		"nothing measured today":          unmeasured.server(&unmeasured.plan),
		"no planner":                      f.server(nil),
		"plan stops before midnight":      f.server(&short),
		"plan older than the box follows": f.server(&old),
		"no battery level at midnight":    unknown.server(&unknown.plan),
	}
	for name, srv := range cases {
		if v, ok := todayRow(t, srv)["forecast"]; ok {
			t.Errorf("%s: forecast = %v", name, v)
		}
	}
}
