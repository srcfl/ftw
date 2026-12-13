package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/state"
)

func TestNightWindowIsTheNightUnderWayOrTheLastOne(t *testing.T) {
	loc := time.FixedZone("test", 3600)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, loc) }
	for _, c := range []struct {
		now        time.Time
		start, end time.Time
		open       bool
	}{
		{at(8, 1, 30), at(7, 22, 0), at(8, 1, 30), true},
		{at(8, 6, 59), at(7, 22, 0), at(8, 6, 59), true},
		{at(8, 7, 0), at(7, 22, 0), at(8, 7, 0), false},
		{at(8, 12, 0), at(7, 22, 0), at(8, 7, 0), false},
		{at(8, 21, 59), at(7, 22, 0), at(8, 7, 0), false},
		{at(8, 22, 0), at(8, 22, 0), at(8, 22, 0), true},
		{at(8, 23, 0), at(8, 22, 0), at(8, 23, 0), true},
		{at(1, 2, 0), time.Date(2026, 11, 30, 22, 0, 0, 0, loc), at(1, 2, 0), true},
	} {
		start, end, open := nightWindow(c.now)
		if !start.Equal(c.start) || !end.Equal(c.end) || open != c.open {
			t.Errorf("nightWindow(%v) = %v, %v, %v; want %v, %v, %v", c.now, start, end, open, c.start, c.end, c.open)
		}
	}
}

func TestNightMinuteCountsTheWallClockFrom22(t *testing.T) {
	loc := time.FixedZone("test", 3600)
	for _, c := range []struct {
		h, m, want int
	}{{22, 0, 0}, {22, 30, 30}, {1, 45, 225}, {6, 59, 539}, {7, 0, 540}, {9, 0, 540}} {
		ms := time.Date(2026, 12, 8, c.h, c.m, 0, 0, loc).UnixMilli()
		if got := nightMinute(ms, loc); got != c.want {
			t.Errorf("%02d:%02d = %d, want %d", c.h, c.m, got, c.want)
		}
	}
}

// nightRows is a night of five-minute rows: Home at 500 W, the car at
// 7.4 kW from 22:30 to 01:45, the battery charging 2.2 kW from 02:00 to
// 04:00, then discharging 1 kW from 05:00 to the end.
func nightRows(from time.Time) []state.HistoryPoint {
	var rows []state.HistoryPoint
	for m := 5; m <= nightMinutes; m += 5 {
		ts := from.Add(time.Duration(m) * time.Minute)
		p := state.HistoryPoint{TsMs: ts.UnixMilli(), LoadW: 500}
		switch {
		case m > 30 && m <= 225:
			p.GridW = 500 + 7400
		case m > 240 && m <= 360:
			p.BatW = 2200
			p.GridW = 500 + 2200
		case m > 420:
			p.BatW = -1000
			p.GridW = 500 - 1000
		default:
			p.GridW = 500
		}
		rows = append(rows, p)
	}
	return rows
}

func TestNightTimelineFindsRunsAndTheirEvents(t *testing.T) {
	loc := time.FixedZone("test", 3600)
	from := time.Date(2026, 12, 7, 22, 0, 0, 0, loc)
	to := from.Add(nightMinutes * time.Minute)
	lanes, events := nightTimeline(nightRows(from), from.UnixMilli(), to.UnixMilli(), loc)

	if len(lanes) != 2 || lanes[0]["kind"] != "car" || lanes[1]["kind"] != "battery" {
		t.Fatalf("lanes = %v, want car then battery", lanes)
	}
	car := lanes[0]["runs"].([]map[string]any)
	if len(car) != 1 || car[0]["from"] != 30 || car[0]["to"] != 225 || car[0]["kind"] != "car" {
		t.Fatalf("car runs = %v, want one from 30 to 225", car)
	}
	bat := lanes[1]["runs"].([]map[string]any)
	if len(bat) != 2 || bat[0]["kind"] != "battery" || bat[0]["from"] != 240 || bat[0]["to"] != 360 ||
		bat[1]["kind"] != "gives" || bat[1]["from"] != 420 || bat[1]["to"] != 540 {
		t.Fatalf("battery runs = %v", bat)
	}

	type ev struct {
		minute       int
		kind, action string
	}
	var got []ev
	for _, e := range events {
		got = append(got, ev{e["minute"].(int), e["kind"].(string), e["action"].(string)})
	}
	want := []ev{{30, "car", "start"}, {225, "car", "stop"}, {240, "battery", "start"}, {360, "battery", "stop"}, {420, "gives", "start"}}
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}
	// The discharge runs to 07:00, so the night never saw it stop.
	if events[0]["power_w"].(float64) != 7400 {
		t.Errorf("car start power = %v, want 7400", events[0]["power_w"])
	}
	if wh := events[1]["energy_wh"].(float64); math.Abs(wh-24050) > 1 {
		t.Errorf("car stop energy = %v, want 24050 (3.25 h at 7.4 kW)", wh)
	}
	if wh := events[3]["energy_wh"].(float64); math.Abs(wh-4400) > 1 {
		t.Errorf("battery stop energy = %v, want 4400", wh)
	}
}

func TestNightTimelineLeavesHolesAndBlipsOut(t *testing.T) {
	loc := time.FixedZone("test", 3600)
	from := time.Date(2026, 12, 7, 22, 0, 0, 0, loc)
	to := from.Add(nightMinutes * time.Minute)
	at := func(m int) int64 { return from.Add(time.Duration(m) * time.Minute).UnixMilli() }
	rows := []state.HistoryPoint{
		// A five-minute blip of charging is noise.
		{TsMs: at(5), BatW: 2000, GridW: 2000},
		{TsMs: at(10), GridW: 0},
		// Charging, then a hole of an hour: no stop is claimed.
		{TsMs: at(60), BatW: 2000, GridW: 2000},
		{TsMs: at(65), BatW: 2000, GridW: 2000},
		{TsMs: at(70), BatW: 2000, GridW: 2000},
		{TsMs: at(130), GridW: 0},
		// A row that did not measure the battery says nothing about it.
		{TsMs: at(200), BatW: 2000, GridW: 2000, Missing: state.MissingBattery},
	}
	lanes, events := nightTimeline(rows, from.UnixMilli(), to.UnixMilli(), loc)
	if len(lanes) != 1 || len(lanes[0]["runs"].([]map[string]any)) != 1 {
		t.Fatalf("lanes = %v, want the one charge from 55 to 70", lanes)
	}
	run := lanes[0]["runs"].([]map[string]any)[0]
	if run["from"] != 55 || run["to"] != 70 {
		t.Fatalf("run = %v, want 55 to 70", run)
	}
	if len(events) != 1 || events[0]["action"] != "start" {
		t.Fatalf("events = %v, want only the start", events)
	}
}

func TestNightTimelineJoinsShortPauses(t *testing.T) {
	loc := time.FixedZone("test", 3600)
	from := time.Date(2026, 12, 7, 22, 0, 0, 0, loc)
	to := from.Add(nightMinutes * time.Minute)
	var rows []state.HistoryPoint
	// Charging at 2 kW from 02:10, resting 02:30–02:40 between quarters,
	// charging to 03:00, then resting for good.
	for m := 245; m <= 330; m += 5 {
		p := state.HistoryPoint{TsMs: from.Add(time.Duration(m) * time.Minute).UnixMilli()}
		if (m > 250 && m <= 270) || (m > 280 && m <= 300) {
			p.BatW, p.GridW = 2000, 2000
		}
		rows = append(rows, p)
	}
	lanes, events := nightTimeline(rows, from.UnixMilli(), to.UnixMilli(), loc)
	if len(lanes) != 1 {
		t.Fatalf("lanes = %v", lanes)
	}
	runs := lanes[0]["runs"].([]map[string]any)
	if len(runs) != 1 || runs[0]["from"] != 250 || runs[0]["to"] != 300 {
		t.Fatalf("runs = %v, want one charge from 250 to 300", runs)
	}
	if len(events) != 2 || events[0]["power_w"].(float64) != 2000 {
		t.Fatalf("events = %v, want one start at 2000 W and one stop", events)
	}
	if wh := events[1]["energy_wh"].(float64); math.Abs(wh-4000.0/3) > 1 {
		t.Errorf("stop energy = %v, want 1333 (40 min at 2 kW)", wh)
	}
}

func TestNightKindNamesWhatTheNightDidMost(t *testing.T) {
	for _, c := range []struct {
		name        string
		t           nightTotals
		pv, charged float64
		want        string
	}{
		{"earned by selling", nightTotals{ActualCostOre: -800, ExportWh: 4000}, 0, 0, "saljer"},
		{"car alone", nightTotals{ActualCostOre: 1400, EVWh: 24000}, 0, 0, "laddning"},
		{"car and battery", nightTotals{ActualCostOre: 1400, EVWh: 24000}, 0, 3200, "koper"},
		{"sun at dawn", nightTotals{ActualCostOre: 200}, 1200, 0, "sol"},
		{"plain night", nightTotals{ActualCostOre: 600}, 0, 0, "koper"},
	} {
		if got := nightKind(c.t, c.pv, c.charged); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestHandleSavingsNightWithoutPricesIsNotAvailable(t *testing.T) {
	for _, deps := range []*Deps{
		{},
		{State: openNightStore(t), Cfg: &config.Config{}, CfgMu: &sync.RWMutex{}},
	} {
		body := getNight(t, New(deps))
		if body["available"] != false {
			t.Fatalf("available = %v, want false (body %v)", body["available"], body)
		}
	}
}

func TestHandleSavingsNightEndToEnd(t *testing.T) {
	st := openNightStore(t)
	from, to, _ := nightWindow(time.Now())
	if to.Sub(from) < time.Hour {
		t.Skip("the night under way is too short to measure")
	}
	// One flat price over the whole night: 100 öre to buy, 80 spot.
	slot := from.Truncate(time.Hour).Add(-time.Hour)
	var prices []state.PricePoint
	for ts := slot; ts.Before(to.Add(time.Hour)); ts = ts.Add(time.Hour) {
		prices = append(prices, state.PricePoint{Zone: "SE3", SlotTsMs: ts.UnixMilli(), SlotLenMin: 60, SpotOreKwh: 80, TotalOreKwh: 100, Source: "test"})
	}
	if err := st.SavePrices(prices); err != nil {
		t.Fatalf("SavePrices: %v", err)
	}
	// Home at 1 kW from the grid all night, one row a minute.
	for ts := from.Add(time.Minute); !ts.After(to); ts = ts.Add(time.Minute) {
		if err := st.RecordHistory(state.HistoryPoint{TsMs: ts.UnixMilli(), GridW: 1000, LoadW: 1000}); err != nil {
			t.Fatalf("RecordHistory: %v", err)
		}
	}
	srv := New(&Deps{State: st, Cfg: &config.Config{Price: &config.Price{Zone: "SE3"}}, CfgMu: &sync.RWMutex{}})
	body := getNight(t, srv)
	if body["available"] != true {
		t.Fatalf("available = %v (body %v)", body["available"], body)
	}
	if body["kind"] != "koper" || body["currency"] != "SEK" {
		t.Fatalf("kind %v currency %v, want koper SEK", body["kind"], body["currency"])
	}
	hours := to.Sub(from).Hours()
	if imp := body["import_wh"].(float64); math.Abs(imp-1000*hours) > 1000*hours*0.05 {
		t.Errorf("import_wh = %v, want about %v", imp, 1000*hours)
	}
	if cost := body["actual_cost_ore"].(float64); math.Abs(cost-100*hours) > 100*hours*0.05 {
		t.Errorf("actual_cost_ore = %v, want about %v", cost, 100*hours)
	}
	if body["from_ms"].(float64) != float64(from.UnixMilli()) {
		t.Errorf("from_ms = %v, want %v", body["from_ms"], from.UnixMilli())
	}
	if lanes := body["lanes"].([]any); len(lanes) != 0 {
		t.Errorf("lanes = %v, want none: nothing but Home ran", lanes)
	}
}

func openNightStore(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "night.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func getNight(t *testing.T, srv *Server) map[string]any {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/savings/night", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("json: %v", err)
	}
	return body
}
