package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/localzone"
	"github.com/srcfl/ftw/go/internal/state"
)

type peaksBody struct {
	Month    string           `json:"month"`
	Hours    string           `json:"hours"`
	Night    float64          `json:"night_weight"`
	Days     []map[string]any `json:"days"`
	Tariff   map[string]any   `json:"tariff"`
	Top      []map[string]any `json:"top"`
	BasisKW  *float64         `json:"basis_kw"`
	Complete bool             `json:"complete"`
}

// importHour records grid import at a steady w over one clock hour.
func importHour(t *testing.T, st *state.Store, start time.Time, w float64) {
	t.Helper()
	var pts []state.HistoryPoint
	for ts := start; !ts.After(start.Add(time.Hour)); ts = ts.Add(10 * time.Second) {
		pts = append(pts, state.HistoryPoint{TsMs: ts.UnixMilli(), GridW: w, LoadW: w})
	}
	if err := st.BulkRecordHistory(pts); err != nil {
		t.Fatal(err)
	}
}

func getPeaks(t *testing.T, srv *Server, query string, wantCode int) peaksBody {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/energy/peaks"+query, nil))
	if rr.Code != wantCode {
		t.Fatalf("GET %s = %d, want %d (body: %s)", query, rr.Code, wantCode, rr.Body.String())
	}
	var body peaksBody
	if wantCode == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("json: %v (%s)", err, rr.Body.String())
		}
	}
	return body
}

func peaksFixture(t *testing.T, price *config.Price) (*Server, time.Time) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	loc, err := time.LoadLocation(localzone.Name())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	last := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, loc)
	importHour(t, st, last.AddDate(0, 0, 1).Add(12*time.Hour), 6000) // day 2: 6 kW
	importHour(t, st, last.AddDate(0, 0, 2).Add(12*time.Hour), 3000) // day 3: 3 kW
	importHour(t, st, last.AddDate(0, 0, 4).Add(13*time.Hour), 8000) // day 5: 8 kW
	importHour(t, st, last.AddDate(0, 0, 4).Add(16*time.Hour), 7000) // day 5 again: one peak per day
	cfg := &config.Config{Price: price}
	return New(&Deps{State: st, Cfg: cfg, CfgMu: &sync.RWMutex{}}), last
}

func TestEnergyPeaksWithoutTariffGivesEachDaysHighestHour(t *testing.T) {
	srv, last := peaksFixture(t, &config.Price{Zone: "SE3"})
	month := last.Format("2006-01")
	body := getPeaks(t, srv, "?month="+month, http.StatusOK)
	if body.Month != month || body.Hours != "all" || !body.Complete {
		t.Fatalf("head = %+v, want %s, all hours, complete", body, month)
	}
	if want := last.AddDate(0, 1, -1).Day(); len(body.Days) != want {
		t.Fatalf("days = %d, want %d", len(body.Days), want)
	}
	if body.Tariff != nil || body.Top != nil || body.BasisKW != nil {
		t.Fatalf("without a tariff the answer has no tariff, top or basis: %+v", body)
	}
	day2, day3, day5 := body.Days[1], body.Days[2], body.Days[4]
	if day2["peak_kw"] != 6.0 || day3["peak_kw"] != 3.0 || day5["peak_kw"] != 8.0 {
		t.Fatalf("peaks = %v, %v, %v, want 6, 3, 8", day2["peak_kw"], day3["peak_kw"], day5["peak_kw"])
	}
	if got := int64(day5["start_ms"].(float64)); got != last.AddDate(0, 0, 4).Add(13*time.Hour).UnixMilli() {
		t.Fatalf("day 5 peak starts at %d, want 13:00", got)
	}
	if _, ok := body.Days[0]["peak_kw"]; ok || body.Days[0]["counted"] != true {
		t.Fatalf("a day without history = %v, want counted with no peak", body.Days[0])
	}
}

func TestEnergyPeaksWithTariffGivesTopHoursAndBasis(t *testing.T) {
	// The night-weighted rule counts every day, so the fixture's weekdays
	// do not matter.
	srv, last := peaksFixture(t, &config.Price{Zone: "SE3", DemandPricePerKW: 5000, DemandTopN: 2, DemandNightWeight: 0.5})
	body := getPeaks(t, srv, "?month="+last.Format("2006-01"), http.StatusOK)
	if body.Hours != "all_night_weighted" || body.Night != 0.5 {
		t.Fatalf("rule = %q %.2f, want all_night_weighted 0.5", body.Hours, body.Night)
	}
	if body.Tariff["top_n"] != 2.0 || body.Tariff["price_per_kw"] != 5000.0 || body.Tariff["vat_percent"] != 25.0 {
		t.Fatalf("tariff = %v", body.Tariff)
	}
	if len(body.Top) != 2 || body.Top[0]["peak_kw"] != 8.0 || body.Top[1]["peak_kw"] != 6.0 {
		t.Fatalf("top = %v, want 8 then 6, one per day", body.Top)
	}
	if body.BasisKW == nil || *body.BasisKW != 7.0 {
		t.Fatalf("basis = %v, want 7.0", body.BasisKW)
	}
}

// The demand tariff is taxed at the rate the spot totals use: 25 % when the
// home never set VAT, and an explicit 0 % stays 0 %.
func TestEnergyPeaksTariffUsesTheSameVATAsPrices(t *testing.T) {
	zero := 0.0
	for _, tc := range []struct {
		vat  *float64
		want float64
	}{{nil, 25}, {&zero, 0}} {
		srv, last := peaksFixture(t, &config.Price{Zone: "SE3", DemandPricePerKW: 5000, VATPercent: tc.vat})
		body := getPeaks(t, srv, "?month="+last.Format("2006-01"), http.StatusOK)
		if body.Tariff["vat_percent"] != tc.want {
			t.Fatalf("vat %v: tariff reports %v %%, want %v", tc.vat, body.Tariff["vat_percent"], tc.want)
		}
	}
}

func TestEnergyPeaksDefaultsToThisMonthAndRejectsBadMonths(t *testing.T) {
	srv, _ := peaksFixture(t, nil)
	loc, _ := time.LoadLocation(localzone.Name())
	now := time.Now().In(loc)
	body := getPeaks(t, srv, "", http.StatusOK)
	if body.Month != now.Format("2006-01") || body.Complete {
		t.Fatalf("default = %s complete=%v, want this month, open", body.Month, body.Complete)
	}
	if len(body.Days) != now.Day() {
		t.Fatalf("days = %d, want the %d begun", len(body.Days), now.Day())
	}
	getPeaks(t, srv, "?month=2026-13", http.StatusBadRequest)
	getPeaks(t, srv, "?month="+now.AddDate(0, 1, 0).Format("2006-01"), http.StatusBadRequest)
}

func TestEnergyPeaksKeepsAMonthThatIsOver(t *testing.T) {
	srv, last := peaksFixture(t, nil)
	month := last.Format("2006-01")
	getPeaks(t, srv, "?month="+month, http.StatusOK)
	srv.peaksCacheMu.Lock()
	n := len(srv.peaksCache)
	srv.peaksCacheMu.Unlock()
	if n != 1 {
		t.Fatalf("cache = %d months, want the month that is over", n)
	}
	getPeaks(t, srv, "", http.StatusOK)
	srv.peaksCacheMu.Lock()
	n = len(srv.peaksCache)
	srv.peaksCacheMu.Unlock()
	if n != 1 {
		t.Fatalf("cache = %d months after this month's read, want this month left out", n)
	}
}

func TestEnergyPeaksKeepsTheDaysOverOfAMonthUnderWay(t *testing.T) {
	srv, _ := peaksFixture(t, nil)
	loc, _ := time.LoadLocation(localzone.Name())
	now := time.Now().In(loc)
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
	if now.Before(first.AddDate(0, 0, 1).Add(peaksSettle)) {
		t.Skip("the month's first day is not over yet")
	}
	importHour(t, srv.deps.State, first.Add(9*time.Hour), 4000)
	body := getPeaks(t, srv, "", http.StatusOK)
	if body.Days[0]["peak_kw"] != 4.0 {
		t.Fatalf("day 1 = %v, want 4 kW", body.Days[0])
	}
	srv.peaksCacheMu.Lock()
	kept, today := len(srv.peaksDays), srv.peaksDays[dayPeakKey(now.Format("2006-01-02"), now.Format("2006-01")+":all:0")]
	srv.peaksCacheMu.Unlock()
	if kept != now.Day()-1 || today.Day != "" {
		t.Fatalf("kept %d days (today %+v), want the %d over and not today", kept, today, now.Day()-1)
	}
	// A kept day is not read again: a later write to it does not show.
	importHour(t, srv.deps.State, first.Add(11*time.Hour), 9000)
	body = getPeaks(t, srv, "", http.StatusOK)
	if body.Days[0]["peak_kw"] != 4.0 || len(body.Days) != now.Day() {
		t.Fatalf("day 1 = %v of %d days, want 4 kW from the kept day, every day begun", body.Days[0], len(body.Days))
	}
}

func TestSavingsDailyMonthReadsACalendarMonth(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := New(&Deps{State: st, Cfg: &config.Config{Price: &config.Price{Zone: "SE3"}}, CfgMu: &sync.RWMutex{}})
	loc, _ := time.LoadLocation(localzone.Name())
	now := time.Now().In(loc)

	read := func(month string, wantCode int) (string, []map[string]any) {
		t.Helper()
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/savings/daily?days=3&month="+month, nil))
		if rr.Code != wantCode {
			t.Fatalf("month %s = %d, want %d (%s)", month, rr.Code, wantCode, rr.Body.String())
		}
		var body struct {
			Month string           `json:"month"`
			Days  []map[string]any `json:"days"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &body)
		return body.Month, body.Days
	}

	// Five months back is past the 90 days that days= reaches.
	old := time.Date(now.Year(), now.Month()-5, 1, 0, 0, 0, 0, loc)
	month, days := read(old.Format("2006-01"), http.StatusOK)
	if month != old.Format("2006-01") || len(days) != old.AddDate(0, 1, -1).Day() {
		t.Fatalf("old month = %q with %d days, want %s with %d", month, len(days), old.Format("2006-01"), old.AddDate(0, 1, -1).Day())
	}
	if days[0]["day"] != old.Format("2006-01-02") || days[len(days)-1]["day"] != old.AddDate(0, 1, -1).Format("2006-01-02") {
		t.Fatalf("old month runs %v to %v", days[0]["day"], days[len(days)-1]["day"])
	}
	month, days = read(now.Format("2006-01"), http.StatusOK)
	if month != now.Format("2006-01") || len(days) != now.Day() {
		t.Fatalf("this month = %q with %d days, want %d", month, len(days), now.Day())
	}
	read("2026-1", http.StatusBadRequest)
	read(now.AddDate(0, 1, 0).Format("2006-01"), http.StatusBadRequest)

	// Without a price zone the answer is empty, and still names the month.
	srv = New(&Deps{State: st, Cfg: &config.Config{}, CfgMu: &sync.RWMutex{}})
	if month, days = read(old.Format("2006-01"), http.StatusOK); month != old.Format("2006-01") || len(days) != 0 {
		t.Fatalf("no zone = %q %d days", month, len(days))
	}
}
