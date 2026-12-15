package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
)

func backupReserveServer(t *testing.T) (*Server, *mpc.Service, *state.Store) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := mpc.New(st, nil, "SE3", mpc.Params{Mode: mpc.ModePassiveArbitrage, SoCLevels: 11, ActionLevels: 5,
		CapacityWh: 10000, InitialSoC: .5, SoCMin: .1, SoCMax: .95, MaxChargeW: 3000, MaxDischargeW: 3000,
		ChargeEfficiency: .95, DischargeEfficiency: .95})
	return New(&Deps{MPC: svc, State: st}), svc, st
}

func serveBackupReserve(t *testing.T, srv *Server, method, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/backup_reserve", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	return rr.Code, got
}

func TestBackupReserveStartsOff(t *testing.T) {
	srv, _, _ := backupReserveServer(t)
	code, got := serveBackupReserve(t, srv, http.MethodGet, "")
	if code != 200 || got["kind"] != "off" {
		t.Fatalf("status %d body %v", code, got)
	}
}

// A reserve is stored, so it holds across a restart, and reaches the
// planner at once.
func TestPostBackupReserveStoresAndPlans(t *testing.T) {
	srv, svc, st := backupReserveServer(t)
	code, got := serveBackupReserve(t, srv, http.MethodPost, `{"kind":"hours","value":4}`)
	if code != 200 || got["kind"] != "hours" || got["value"] != 4.0 {
		t.Fatalf("status %d body %v", code, got)
	}
	if r := svc.BackupReserve(); r.Kind != mpc.BackupReserveHours || r.Value != 4 {
		t.Fatalf("planner holds %+v", r)
	}
	if restored := LoadBackupReserve(st.LoadConfig); restored != (mpc.BackupReserve{Kind: mpc.BackupReserveHours, Value: 4}) {
		t.Fatalf("restored %+v", restored)
	}
	code, _ = serveBackupReserve(t, srv, http.MethodPost, `{"kind":"off","value":30}`)
	if code != 200 || svc.BackupReserve().Active() {
		t.Fatalf("status %d, planner holds %+v", code, svc.BackupReserve())
	}
	if restored := LoadBackupReserve(st.LoadConfig); restored.Active() {
		t.Fatalf("an off reserve restored as %+v", restored)
	}
}

func TestPostBackupReserveRejectsWhatCannotBePlanned(t *testing.T) {
	srv, svc, _ := backupReserveServer(t)
	for _, body := range []string{`{}`, `{"kind":"percent"}`, `{"kind":"percent","value":120}`,
		`{"kind":"hours","value":0}`, `{"kind":"hours","value":72}`, `{"kind":"days","value":1}`, `{"kind":`} {
		if code, _ := serveBackupReserve(t, srv, http.MethodPost, body); code != 400 {
			t.Fatalf("%s: status %d", body, code)
		}
	}
	if svc.BackupReserve().Active() {
		t.Fatalf("a rejected reserve reached the planner: %+v", svc.BackupReserve())
	}
}

// A stored value that cannot be planned, from an older or hand-edited
// store, is ignored rather than steering the site.
func TestAStoredReserveThatCannotBePlannedIsOff(t *testing.T) {
	stored := map[string]string{StateKeyBackupReserveKind: "percent", StateKeyBackupReserveValue: "250"}
	load := func(key string) (string, bool) { v, ok := stored[key]; return v, ok }
	if r := LoadBackupReserve(load); r.Active() {
		t.Fatalf("restored %+v", r)
	}
}
