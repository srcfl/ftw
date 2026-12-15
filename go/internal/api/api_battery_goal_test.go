package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func serveBatteryGoal(t *testing.T, srv *Server, method, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/battery/goal", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	return rr.Code, got
}

// A goal is stored until it is due, reaches the planner at once, replaces
// any other, and clears.
func TestBatteryGoalSetReplaceAndClear(t *testing.T) {
	srv, svc, st := backupReserveServer(t)
	if code, got := serveBatteryGoal(t, srv, http.MethodGet, ""); code != 200 || got["active"] != false {
		t.Fatalf("status %d body %v", code, got)
	}
	by := time.Now().Add(6 * time.Hour).UnixMilli()
	code, got := serveBatteryGoal(t, srv, http.MethodPost, fmt.Sprintf(`{"soc_pct":80,"by_ms":%d}`, by))
	if code != 200 || got["active"] != true {
		t.Fatalf("status %d body %v", code, got)
	}
	if g := svc.BatteryGoal(time.Now()); g == nil || g.SoC != 0.8 || g.ByMs != by {
		t.Fatalf("planner holds %+v", g)
	}
	if g := LoadBatteryGoal(st.LoadConfig, time.Now()); g == nil || g.SoC != 0.8 || g.ByMs != by {
		t.Fatalf("restored %+v", g)
	}
	code, _ = serveBatteryGoal(t, srv, http.MethodPost, fmt.Sprintf(`{"soc":0.6,"by_ms":%d}`, by+3600000))
	if g := svc.BatteryGoal(time.Now()); code != 200 || g == nil || g.SoC != 0.6 {
		t.Fatalf("status %d, a new goal did not replace the old: %+v", code, g)
	}
	if code, got := serveBatteryGoal(t, srv, http.MethodDelete, ""); code != 200 || got["active"] != false {
		t.Fatalf("status %d body %v", code, got)
	}
	if svc.BatteryGoal(time.Now()) != nil || LoadBatteryGoal(st.LoadConfig, time.Now()) != nil {
		t.Fatal("goal kept after clearing")
	}
}

func TestBatteryGoalRejectsWhatCannotBePlanned(t *testing.T) {
	srv, svc, _ := backupReserveServer(t)
	soon := time.Now().Add(time.Hour).UnixMilli()
	for _, body := range []string{
		`{}`,
		fmt.Sprintf(`{"by_ms":%d}`, soon),
		fmt.Sprintf(`{"soc":0.8,"soc_pct":80,"by_ms":%d}`, soon),
		fmt.Sprintf(`{"soc_pct":0,"by_ms":%d}`, soon),
		fmt.Sprintf(`{"soc_pct":120,"by_ms":%d}`, soon),
		fmt.Sprintf(`{"soc_pct":80,"by_ms":%d}`, time.Now().Add(-time.Minute).UnixMilli()),
		fmt.Sprintf(`{"soc_pct":80,"by_ms":%d}`, time.Now().Add(8*24*time.Hour).UnixMilli()),
	} {
		if code, _ := serveBatteryGoal(t, srv, http.MethodPost, body); code != 400 {
			t.Fatalf("%s: status %d", body, code)
		}
	}
	if svc.BatteryGoal(time.Now()) != nil {
		t.Fatal("a rejected goal reached the planner")
	}
}

// A stored goal whose time has passed has ended: a restart does not
// revive it.
func TestAStoredGoalThatIsDueIsNotRestored(t *testing.T) {
	now := time.Now()
	stored := map[string]string{StateKeyBatteryGoalSoC: "0.8",
		StateKeyBatteryGoalByMs: fmt.Sprint(now.Add(-time.Minute).UnixMilli())}
	load := func(key string) (string, bool) { v, ok := stored[key]; return v, ok }
	if g := LoadBatteryGoal(load, now); g != nil {
		t.Fatalf("restored %+v", g)
	}
}
