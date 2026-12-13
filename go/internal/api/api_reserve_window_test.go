package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func serveReserveWindows(t *testing.T, srv *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	return rr.Code, got
}

func windowIDs(t *testing.T, body map[string]any) []string {
	t.Helper()
	raw, _ := body["windows"].([]any)
	ids := make([]string, len(raw))
	for i, item := range raw {
		row, _ := item.(map[string]any)
		ids[i], _ = row["id"].(string)
	}
	return ids
}

func TestReserveWindowsAddReplaceAndClear(t *testing.T) {
	srv, svc, st := backupReserveServer(t)
	if code, got := serveReserveWindows(t, srv, http.MethodGet, "/api/battery/reserve-windows", ""); code != 200 || len(windowIDs(t, got)) != 0 {
		t.Fatalf("status %d body %v", code, got)
	}
	until := time.Now().Add(26 * time.Hour).UnixMilli()
	code, got := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"soc_pct":40,"until_ms":%d}`, until))
	if code != 200 || got["effective_floor_soc"] != 0.4 {
		t.Fatalf("status %d body %v", code, got)
	}
	ids := windowIDs(t, got)
	if len(ids) != 1 || ids[0] == "" {
		t.Fatalf("ids %v", ids)
	}
	if live := svc.ReserveWindows(time.Now()); len(live) != 1 || live[0].SoC != 0.4 || live[0].UntilMs != until {
		t.Fatalf("planner %+v", live)
	}
	if stored := LoadReserveWindows(st.LoadConfig, time.Now()); len(stored) != 1 || stored[0].ID != ids[0] {
		t.Fatalf("stored %+v", stored)
	}
	// The battery goal stays the single point goal beside the list.
	by := time.Now().Add(4 * time.Hour).UnixMilli()
	if code, _ := serveBatteryGoal(t, srv, http.MethodPost, fmt.Sprintf(`{"soc":0.5,"by_ms":%d}`, by)); code != 200 {
		t.Fatalf("goal status %d", code)
	}
	if g := svc.BatteryGoal(time.Now()); g == nil || g.SoC != 0.5 || len(svc.ReserveWindows(time.Now())) != 1 {
		t.Fatalf("goal %+v windows %+v", g, svc.ReserveWindows(time.Now()))
	}

	code, got = serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"id":%q,"soc":0.7,"from_ms":%d,"until_ms":%d}`, ids[0], time.Now().Add(-time.Hour).UnixMilli(), until))
	if code != 200 || got["effective_floor_soc"] != 0.7 || len(windowIDs(t, got)) != 1 {
		t.Fatalf("replace status %d body %v", code, got)
	}
	code, got = serveReserveWindows(t, srv, http.MethodDelete, "/api/battery/reserve-windows/"+ids[0], "")
	if code != 200 || len(windowIDs(t, got)) != 0 || svc.ReserveWindowFloorSoC(time.Now()) != 0 {
		t.Fatalf("delete status %d body %v floor %.2f", code, got, svc.ReserveWindowFloorSoC(time.Now()))
	}
	if LoadReserveWindows(st.LoadConfig, time.Now()) != nil {
		t.Fatal("window kept after deleting")
	}
}

func TestReserveWindowsRejectsWhatCannotBePlanned(t *testing.T) {
	srv, svc, _ := backupReserveServer(t)
	soon := time.Now().Add(time.Hour).UnixMilli()
	later := time.Now().Add(2 * time.Hour).UnixMilli()
	for _, body := range []string{
		`{}`,
		fmt.Sprintf(`{"soc":0.4,"soc_pct":40,"until_ms":%d}`, later),
		fmt.Sprintf(`{"soc_pct":0,"until_ms":%d}`, later),
		fmt.Sprintf(`{"soc_pct":140,"until_ms":%d}`, later),
		fmt.Sprintf(`{"soc":0.4,"from_ms":%d,"until_ms":%d}`, later, soon),
		fmt.Sprintf(`{"soc":0.4,"from_ms":%d}`, time.Now().Add(-time.Minute).UnixMilli()),
		fmt.Sprintf(`{"soc":0.4,"until_ms":%d}`, time.Now().Add(15*24*time.Hour).UnixMilli()),
		`{"soc_pct":40}`,
		fmt.Sprintf(`{"id":"bad id","soc":0.4,"until_ms":%d}`, later),
	} {
		if code, got := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows", body); code != 400 {
			t.Fatalf("%s: status %d %v", body, code, got)
		}
	}
	if len(svc.ReserveWindows(time.Now())) != 0 {
		t.Fatal("a rejected window reached the planner")
	}
}

func TestReserveWindowAboveTheTopIsPlannedAtTheTop(t *testing.T) {
	srv, svc, _ := backupReserveServer(t)
	until := time.Now().Add(3 * time.Hour).UnixMilli()
	code, got := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"soc":1,"until_ms":%d}`, until))
	if code != 200 || got["effective_floor_soc"] != 0.95 {
		t.Fatalf("status %d body %v", code, got)
	}
	live := svc.ReserveWindows(time.Now())
	if len(live) != 1 || live[0].SoC != 1 {
		t.Fatalf("the request was lowered: %+v", live)
	}
}

func TestReserveWindowsClearAllAndUnknownID(t *testing.T) {
	srv, _, _ := backupReserveServer(t)
	until := time.Now().Add(5 * time.Hour).UnixMilli()
	from := time.Now().Add(2 * time.Hour).UnixMilli()
	if code, _ := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"id":"a","soc_pct":30,"until_ms":%d}`, until)); code != 200 {
		t.Fatal(code)
	}
	if code, _ := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"id":"b","soc":0.9,"from_ms":%d}`, from)); code != 200 {
		t.Fatal(code)
	}
	if code, got := serveReserveWindows(t, srv, http.MethodDelete, "/api/battery/reserve-windows/missing", ""); code != 404 {
		t.Fatalf("status %d %v", code, got)
	}
	code, got := serveReserveWindows(t, srv, http.MethodGet, "/api/battery/reserve-windows", "")
	if code != 200 || len(windowIDs(t, got)) != 2 || got["effective_floor_soc"] != 0.3 {
		t.Fatalf("status %d %v", code, got)
	}
	code, got = serveReserveWindows(t, srv, http.MethodDelete, "/api/battery/reserve-windows", "")
	if code != 200 || len(windowIDs(t, got)) != 0 {
		t.Fatalf("clear status %d %v", code, got)
	}
}

func TestAStoredWindowThatHasEndedIsNotRestored(t *testing.T) {
	now := time.Now()
	raw, _ := json.Marshal([]mpc.ReserveWindow{
		{ID: "gone", SoC: 0.5, FromMs: now.Add(-2 * time.Hour).UnixMilli(), UntilMs: now.Add(-time.Minute).UnixMilli()},
		{ID: "kept", SoC: 0.4, FromMs: now.Add(-time.Hour).UnixMilli(), UntilMs: now.Add(time.Hour).UnixMilli()},
	})
	stored := map[string]string{StateKeyBatteryReserveWindows: string(raw)}
	load := func(key string) (string, bool) { v, ok := stored[key]; return v, ok }
	got := LoadReserveWindows(load, now)
	if len(got) != 1 || got[0].ID != "kept" {
		t.Fatalf("%+v", got)
	}
}

func TestStatusShowsTheReserveFloorAndReleasesItOffGrid(t *testing.T) {
	srv, svc, _ := backupReserveServer(t)
	until := time.Now().Add(4 * time.Hour).UnixMilli()
	if code, _ := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"id":"week","soc_pct":40,"until_ms":%d}`, until)); code != 200 {
		t.Fatal(code)
	}
	status := func(off bool) map[string]any {
		t.Helper()
		held := off
		box := New(&Deps{
			Ctrl: control.NewState(0, 50, "meter"), CtrlMu: &sync.Mutex{}, Tel: telemetry.NewStore(),
			CapMu: &sync.RWMutex{}, CfgMu: &sync.RWMutex{}, Cfg: &config.Config{},
			MPC: svc, OffGridHeld: func() bool { return held },
		})
		rr := httptest.NewRecorder()
		box.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
		if rr.Code != 200 {
			t.Fatalf("status %d %s", rr.Code, rr.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	on := status(false)
	block, _ := on["reserve_windows"].(map[string]any)
	windows, _ := block["windows"].([]any)
	if len(windows) != 1 || block["effective_floor_soc"] != 0.4 || block["released"] == true {
		t.Fatalf("on grid %+v", block)
	}
	svc.SetSiteOffGrid(true)
	off := status(true)
	block, _ = off["reserve_windows"].(map[string]any)
	if block["released"] != true || block["effective_floor_soc"] != 0.0 {
		t.Fatalf("off grid %+v", block)
	}
	if windows, _ := block["windows"].([]any); len(windows) != 1 {
		t.Fatalf("the window was dropped off grid: %+v", block)
	}
}

func TestAtMostSixteenReserveWindows(t *testing.T) {
	srv, _, _ := backupReserveServer(t)
	until := time.Now().Add(6 * time.Hour).UnixMilli()
	for i := 0; i < mpc.ReserveWindowMaxCount; i++ {
		body := fmt.Sprintf(`{"id":"w%d","soc":0.2,"until_ms":%d}`, i, until)
		if code, got := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows", body); code != 200 {
			t.Fatalf("%s: %d %v", body, code, got)
		}
	}
	if code, _ := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"id":"extra","soc":0.2,"until_ms":%d}`, until)); code != 400 {
		t.Fatalf("an extra window was stored, status %d", code)
	}
	if code, _ := serveReserveWindows(t, srv, http.MethodPost, "/api/battery/reserve-windows",
		fmt.Sprintf(`{"id":"w0","soc":0.5,"until_ms":%d}`, until)); code != 200 {
		t.Fatal("replacing a stored window was refused")
	}
}
