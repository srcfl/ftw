package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/state"
)

func readSavings(t *testing.T, srv *Server, path string) (days []map[string]any, totals map[string]any) {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Days   []map[string]any `json:"days"`
		Totals map[string]any   `json:"totals"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Days, body.Totals
}

func wantSavingsFields(t *testing.T, name string, row map[string]any, want map[string]float64) {
	t.Helper()
	for key, v := range want {
		if got := numberFromMap(row, key); !approxEqAPI(got, v, 1e-6) {
			t.Errorf("%s %s = %v, want %v", name, key, got, v)
		}
	}
}

// A box whose vehicle power went unknown, read through the source-interval
// path. The bill stays whole; the saving compares only intervals with a
// baseline, and so do the totals.
func TestSavingsDailyComparesOnlyKnownHomeUse(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	// Four minutes from 10:00 on a day, priced 100, 300, 300 and 50 öre/kWh.
	// evMissing marks the minutes whose charger power is unknown.
	day := func(start time.Time, chargerOn bool, evMissing [4]bool) {
		t.Helper()
		at := start.Add(10 * time.Hour).UnixMilli()
		var prices []state.PricePoint
		for m, total := range []float64{100, 300, 300, 50} {
			prices = append(prices, state.PricePoint{Zone: "SE3", SlotTsMs: at + int64(m)*60000, SlotLenMin: 1, SpotOreKwh: total / 2, TotalOreKwh: total, Source: "test"})
		}
		if err := st.SavePrices(prices); err != nil {
			t.Fatal(err)
		}
		for i := int64(0); i <= 24; i++ {
			m := min(int(i/6), 3)
			src := state.HistorySources{AtMS: at + i*10000, Topology: "grid+charger", GridW: 1000}
			if m == 0 && chargerOn {
				src.GridW, src.EVW = 5000, 4000
			}
			if evMissing[m] {
				src.EVW, src.Missing = 0, state.MissingEV
			}
			p := state.HistoryPoint{TsMs: src.AtMS, Missing: state.MissingLoad, JSON: `{}`, Sources: &src}
			if err := st.RecordTickWithEnergy(p, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Two days ago no Home use was known. Yesterday the charger stopped while
	// its power was unknown, and the grid kept importing.
	day(today.AddDate(0, 0, -2), false, [4]bool{true, true, true, true})
	day(today.AddDate(0, 0, -1), true, [4]bool{false, true, true, false})

	srv := New(&Deps{State: st, Cfg: &config.Config{Price: &config.Price{Zone: "SE3"}}, CfgMu: &sync.RWMutex{}})
	days, totals := readSavings(t, srv, "/api/savings/daily?days=3")
	if len(days) != 3 {
		t.Fatalf("days = %d, want 3", len(days))
	}
	const minute = 1000.0 / 60 // Wh in one minute at 1 kW
	none := minute * (.1 + .3 + .3 + .05)
	wantSavingsFields(t, "no Home use", days[0], map[string]float64{
		"import_wh": 4 * minute, "actual_cost_ore": none, "import_cost_ore": none,
		"compared_actual_cost_ore": 0, "baseline_cost_ore": 0, "saved_ore": 0,
		"history_coverage_pct": 0, "priced_coverage_pct": 0,
	})
	bill := 5*minute*.1 + minute*(.3+.3+.05)
	compared := 5*minute*.1 + minute*.05
	baseline := minute*(.1+.05) + 4*minute*.1875 // house, then the vehicle at the mean price
	wantSavingsFields(t, "unknown stretch", days[1], map[string]float64{
		"import_wh": 8 * minute, "actual_cost_ore": bill,
		"compared_actual_cost_ore": compared, "baseline_cost_ore": baseline,
		"saved_ore": baseline - compared, "history_covered_ms": 120000, "priced_covered_ms": 120000,
	})
	wantSavingsFields(t, "totals", totals, map[string]float64{
		"actual_cost_ore": none + bill, "compared_actual_cost_ore": compared,
		"baseline_cost_ore": baseline, "saved_ore": baseline - compared,
		"history_covered_ms": 120000, "priced_covered_ms": 120000,
	})
}

// The same rule on the older energy-ledger path, where unknown Home use
// shows as a bucket without an observed-consumer record.
func TestSavingsDailyLedgerComparesOnlyKnownHomeUse(t *testing.T) {
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var prices []state.PricePoint
	for d := -2; d < 0; d++ {
		start := today.AddDate(0, 0, d)
		prices = append(prices, state.PricePoint{Zone: "SE3", SlotTsMs: start.UnixMilli(), SlotLenMin: int(start.AddDate(0, 0, 1).Sub(start) / time.Minute), SpotOreKwh: 80, TotalOreKwh: 100, Source: "test"})
	}
	if err := st.SavePrices(prices); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", state.HistoryDatabasePath(filepath.Join(dir, "t.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insert := `INSERT INTO energy_ledger_entries VALUES(1,'site',?,?,3600000,?,'hardware_counter','measured','counter',1,?)`
	for _, row := range []struct {
		day, hour int
		flow      string
		wh        float64
	}{
		// Two days ago: import, and no Home use record all day.
		{-2, 10, "grid_import", 3000},
		// Yesterday: a known solar hour, then an hour of import with no
		// Home use record.
		{-1, 10, "pv_generation", 2000},
		{-1, 10, "consumer_use", 1000},
		{-1, 10, "grid_export", 1000},
		{-1, 12, "grid_import", 2000},
	} {
		at := today.AddDate(0, 0, row.day).Add(time.Duration(row.hour) * time.Hour).UnixMilli()
		if _, err := db.Exec(insert, row.flow, at, row.wh, at); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(&Deps{State: st, Cfg: &config.Config{Price: &config.Price{Zone: "SE3"}}, CfgMu: &sync.RWMutex{}})
	days, totals := readSavings(t, srv, "/api/savings/daily?days=3")
	if len(days) != 3 {
		t.Fatalf("days = %d, want 3", len(days))
	}
	hour := float64(time.Hour.Milliseconds())
	wantSavingsFields(t, "no Home use", days[0], map[string]float64{
		"actual_cost_ore": 300, "compared_actual_cost_ore": 0, "baseline_cost_ore": 0,
		"saved_ore": 0, "self_consumption_saved_ore": 0, "history_covered_ms": 0, "priced_covered_ms": 0,
	})
	wantSavingsFields(t, "unknown stretch", days[1], map[string]float64{
		"actual_cost_ore": 200 - 80, "compared_actual_cost_ore": -80, "baseline_cost_ore": 100,
		"saved_ore": 180, "self_consumption_saved_ore": 0, "history_covered_ms": hour, "priced_covered_ms": hour,
	})
	wantSavingsFields(t, "totals", totals, map[string]float64{
		"actual_cost_ore": 420, "compared_actual_cost_ore": -80, "baseline_cost_ore": 100,
		"saved_ore": 180, "self_consumption_saved_ore": 0, "history_covered_ms": hour,
	})
}
