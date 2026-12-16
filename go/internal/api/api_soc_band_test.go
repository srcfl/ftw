package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func serveSocBands(t *testing.T, srv *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	return rr.Code, got
}

func bandIDs(t *testing.T, body map[string]any) []string {
	t.Helper()
	raw, _ := body["bands"].([]any)
	ids := make([]string, len(raw))
	for i, item := range raw {
		row, _ := item.(map[string]any)
		ids[i], _ = row["id"].(string)
	}
	return ids
}

func TestSocBandsAddAGoalAndRefuseACross(t *testing.T) {
	srv, svc, st := backupReserveServer(t)
	if code, got := serveSocBands(t, srv, http.MethodGet, "/api/battery/soc-bands", ""); code != 200 || len(bandIDs(t, got)) != 0 {
		t.Fatalf("status %d body %v", code, got)
	}
	until := time.Now().Add(26 * time.Hour).UnixMilli()
	code, got := serveSocBands(t, srv, http.MethodPost, "/api/battery/soc-bands",
		fmt.Sprintf(`{"min_soc_pct":40,"until_ms":%d}`, until))
	if code != 200 || got["effective_floor_soc"] != 0.4 || got["effective_ceiling_soc"] != nil {
		t.Fatalf("status %d body %v", code, got)
	}
	ids := bandIDs(t, got)
	if len(ids) != 1 || ids[0] == "" {
		t.Fatalf("ids %v", ids)
	}
	by := time.Now().Add(4 * time.Hour).UnixMilli()
	if code, _ := serveBatteryGoal(t, srv, http.MethodPost, fmt.Sprintf(`{"soc":0.5,"by_ms":%d}`, by)); code != 200 {
		t.Fatalf("goal status %d", code)
	}
	if g := svc.BatteryGoal(time.Now()); g == nil || g.SoC != 0.5 || len(svc.SocBands(time.Now())) != 2 {
		t.Fatalf("goal %+v bands %+v", g, svc.SocBands(time.Now()))
	}
	if stored := LoadSocBands(st.LoadConfig, time.Now()); len(stored) != 2 {
		t.Fatalf("stored %+v", stored)
	}
	// The 40 % floor and a 30 % ceiling over the same hours cross.
	code, got = serveSocBands(t, srv, http.MethodPost, "/api/battery/soc-bands",
		fmt.Sprintf(`{"id":"cap","max_soc_pct":30,"until_ms":%d}`, until))
	if code != 409 || got["reason"] != "band_conflict" {
		t.Fatalf("cross status %d %v", code, got)
	}
	if len(svc.SocBands(time.Now())) != 2 {
		t.Fatal("a refused band was stored")
	}
	code, got = serveSocBands(t, srv, http.MethodPost, "/api/battery/soc-bands",
		fmt.Sprintf(`{"id":%q,"min_soc_pct":50,"max_soc_pct":60,"until_ms":%d}`, ids[0], until))
	if code != 200 || got["effective_floor_soc"] != 0.5 || got["effective_ceiling_soc"] != 0.6 {
		t.Fatalf("replace status %d %v", code, got)
	}
	if code, _ := serveBatteryGoal(t, srv, http.MethodDelete, ""); code != 200 || svc.BatteryGoal(time.Now()) != nil {
		t.Fatal("goal kept")
	}
}

func TestSocBandRejectsWhatCannotBePlanned(t *testing.T) {
	srv, svc, _ := backupReserveServer(t)
	soon := time.Now().Add(time.Hour).UnixMilli()
	later := time.Now().Add(2 * time.Hour).UnixMilli()
	for _, body := range []string{
		`{}`,
		fmt.Sprintf(`{"min_soc":0.4,"min_soc_pct":40,"until_ms":%d}`, later),
		fmt.Sprintf(`{"min_soc_pct":140,"until_ms":%d}`, later),
		fmt.Sprintf(`{"min_soc":0.8,"max_soc":0.4,"until_ms":%d}`, later),
		fmt.Sprintf(`{"min_soc":0.4,"from_ms":%d,"until_ms":%d}`, later, soon),
		fmt.Sprintf(`{"min_soc":0.4,"from_ms":%d}`, time.Now().Add(-time.Minute).UnixMilli()),
		fmt.Sprintf(`{"id":"goal","min_soc":0.4,"until_ms":%d}`, later),
		`{"max_soc_pct":60}`,
	} {
		if code, got := serveSocBands(t, srv, http.MethodPost, "/api/battery/soc-bands", body); code != 400 {
			t.Fatalf("%s: status %d %v", body, code, got)
		}
	}
	if len(svc.SocBands(time.Now())) != 0 {
		t.Fatal("a rejected band reached the planner")
	}
}

func TestAStoredGoalBecomesABand(t *testing.T) {
	now := time.Now()
	by := now.Add(3 * time.Hour).UnixMilli()
	stored := map[string]string{
		StateKeyBatteryGoalSoC:  "0.8",
		StateKeyBatteryGoalByMs: fmt.Sprint(by),
	}
	load := func(key string) (string, bool) { v, ok := stored[key]; return v, ok }
	got := LoadSocBands(load, now)
	if len(got) != 1 || got[0].ID != mpc.SocBandGoalID || got[0].MinSoC != 0.8 || got[0].FromMs != by || got[0].MaxSoC != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestStatusShowsTheBandAndReleasesItOffGrid(t *testing.T) {
	srv, svc, _ := backupReserveServer(t)
	until := time.Now().Add(4 * time.Hour).UnixMilli()
	if code, _ := serveSocBands(t, srv, http.MethodPost, "/api/battery/soc-bands",
		fmt.Sprintf(`{"id":"upgrade","min_soc_pct":50,"max_soc_pct":60,"until_ms":%d}`, until)); code != 200 {
		t.Fatal(code)
	}
	status := func(off bool) map[string]any {
		t.Helper()
		box := New(&Deps{
			Ctrl: control.NewState(0, 50, "meter"), CtrlMu: &sync.Mutex{}, Tel: telemetry.NewStore(),
			CapMu: &sync.RWMutex{}, CfgMu: &sync.RWMutex{}, Cfg: &config.Config{},
			MPC: svc, OffGridHeld: func() bool { return off },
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
	on := status(false)["soc_bands"].(map[string]any)
	if on["effective_floor_soc"] != 0.5 || on["effective_ceiling_soc"] != 0.6 || on["released"] == true {
		t.Fatalf("on grid %+v", on)
	}
	svc.SetSiteOffGrid(true)
	off := status(true)["soc_bands"].(map[string]any)
	if off["released"] != true || off["effective_floor_soc"] != 0.0 || off["effective_ceiling_soc"] != nil {
		t.Fatalf("off grid %+v", off)
	}
}

// A band or goal write that fails leaves state.db as it was, so a band the
// caller was told failed does not come back after a restart.
func TestAFailedBandWriteStoresNothing(t *testing.T) {
	for _, name := range []string{"band", "goal"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "t.db")
			st, err := state.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			svc := mpc.New(st, nil, "SE3", mpc.Params{Mode: mpc.ModePassiveArbitrage, SoCLevels: 11, ActionLevels: 5,
				CapacityWh: 10000, InitialSoC: .5, SoCMin: .1, SoCMax: .95, MaxChargeW: 3000, MaxDischargeW: 3000,
				ChargeEfficiency: .95, DischargeEfficiency: .95})
			srv := New(&Deps{MPC: svc, State: st})

			// Refuse writes to one of the keys, as a failing disk could.
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, ev := range []string{"INSERT", "UPDATE"} {
				if _, err := db.Exec(`CREATE TRIGGER fail_goal_` + ev + ` BEFORE ` + ev + ` ON config WHEN NEW.key='` +
					StateKeyBatteryGoalSoC + `' BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
					t.Fatal(err)
				}
			}

			now := time.Now()
			if name == "band" {
				err = srv.ApplySocBand(&mpc.SocBand{ID: "keep", MinSoC: 0.4, UntilMs: now.Add(26 * time.Hour).UnixMilli()})
			} else {
				err = srv.ApplyBatteryGoal(&mpc.BatteryGoal{SoC: 0.8, ByMs: now.Add(3 * time.Hour).UnixMilli()})
			}
			if err == nil {
				t.Fatal("the write did not fail")
			}
			if n := len(svc.SocBands(now)); n != 0 {
				t.Fatalf("planner took %d band(s)", n)
			}
			if stored := LoadSocBands(st.LoadConfig, now); len(stored) != 0 {
				t.Fatalf("state.db holds %+v", stored)
			}
		})
	}
}

// Writers that add bands at the same moment each keep their band.
func TestBandsWrittenAtOnceAreAllKept(t *testing.T) {
	srv, svc, st := backupReserveServer(t)
	until := time.Now().Add(26 * time.Hour).UnixMilli()
	const n = 8
	start := make(chan struct{})
	errs := make(chan error, n+1)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- srv.ApplySocBand(&mpc.SocBand{ID: fmt.Sprintf("b%d", i), MinSoC: 0.1 + float64(i)*0.01, UntilMs: until})
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		errs <- srv.ApplyBatteryGoal(&mpc.BatteryGoal{SoC: 0.8, ByMs: time.Now().Add(3 * time.Hour).UnixMilli()})
	}()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if got := len(svc.SocBands(now)); got != n+1 {
		t.Fatalf("planner holds %d bands, want %d", got, n+1)
	}
	if got := len(LoadSocBands(st.LoadConfig, now)); got != n+1 {
		t.Fatalf("state.db holds %d bands, want %d", got, n+1)
	}
}
