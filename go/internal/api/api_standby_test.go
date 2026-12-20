package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

type fakeStandby struct {
	status StandbyStatus
	err    error
	asked  []bool
}

func (f *fakeStandby) Status() StandbyStatus { return f.status }
func (f *fakeStandby) Set(active bool) (StandbyStatus, error) {
	f.asked = append(f.asked, active)
	return f.status, f.err
}

func standbyCall(t *testing.T, deps *Deps, method, path, body string) (int, map[string]any) {
	t.Helper()
	deps.Tel = telemetry.NewStore()
	srv := New(deps)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v (%s)", path, err, w.Body.String())
	}
	return w.Code, out
}

func TestHealthCarriesTheStandbyBlockOnlyOnAStandby(t *testing.T) {
	if _, body := standbyCall(t, &Deps{}, http.MethodGet, "/api/health", ""); body["standby"] != nil {
		t.Fatalf("a box that is no standby shows %v", body["standby"])
	}
	ago := int64(42)
	sb := &fakeStandby{status: StandbyStatus{State: "standby", Reason: "primary_healthy", PrimarySeenAgoS: &ago}}
	_, body := standbyCall(t, &Deps{Standby: sb}, http.MethodGet, "/api/health", "")
	got, _ := body["standby"].(map[string]any)
	if got["state"] != "standby" || got["reason"] != "primary_healthy" || got["primary_seen_ago_s"] != float64(42) {
		t.Fatalf("standby block = %v", body["standby"])
	}
}

func TestStandbySetNamesTheCause(t *testing.T) {
	code, body := standbyCall(t, &Deps{}, http.MethodPost, "/api/standby", `{"active":true}`)
	if code != http.StatusConflict || body["reason"] != "standby_not_configured" {
		t.Fatalf("not a standby: %d %v", code, body)
	}
	sb := &fakeStandby{err: &StandbyRefusal{Reason: "primary_healthy", Message: "The primary box answers."}}
	code, body = standbyCall(t, &Deps{Standby: sb}, http.MethodPost, "/api/standby", `{"active":true}`)
	if code != http.StatusConflict || body["reason"] != "primary_healthy" || body["error"] == "" {
		t.Fatalf("refusal: %d %v", code, body)
	}
	for _, bad := range []string{``, `{}`, `{"active":"yes"}`} {
		if code, _ := standbyCall(t, &Deps{Standby: sb}, http.MethodPost, "/api/standby", bad); code != http.StatusBadRequest {
			t.Fatalf("body %q: %d", bad, code)
		}
	}
	sb = &fakeStandby{status: StandbyStatus{State: "active", Reason: "taken_over"}}
	code, body = standbyCall(t, &Deps{Standby: sb}, http.MethodPost, "/api/standby", `{"active":true}`)
	if code != http.StatusOK || body["state"] != "active" || len(sb.asked) != 1 || !sb.asked[0] {
		t.Fatalf("takeover: %d %v %v", code, body, sb.asked)
	}
}
