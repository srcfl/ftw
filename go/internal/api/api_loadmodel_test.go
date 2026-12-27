package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestHandleLoadModelProfileSwitch(t *testing.T) {
	lm := loadmodel.NewService(nil, telemetry.NewStore(), "site", 4000, 17250)
	srv := New(&Deps{LoadModel: lm})

	req := httptest.NewRequest(http.MethodPost, "/api/loadmodel/profile", strings.NewReader(`{"profile":"away"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("set profile status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if got := lm.Profile(); got != loadmodel.ProfileAway {
		t.Fatalf("profile = %q, want away", got)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/loadmodel", nil)
	getRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRR, getReq)
	if getRR.Code != http.StatusOK {
		t.Fatalf("get loadmodel status = %d, body: %s", getRR.Code, getRR.Body.String())
	}
	var resp struct {
		Profile  string                     `json:"profile"`
		Profiles map[string]json.RawMessage `json:"profiles"`
	}
	if err := json.Unmarshal(getRR.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Profile != "away" {
		t.Fatalf("response profile = %q, want away", resp.Profile)
	}
	if _, ok := resp.Profiles["home"]; !ok {
		t.Fatalf("home profile missing from response: %s", getRR.Body.String())
	}
	if _, ok := resp.Profiles["away"]; !ok {
		t.Fatalf("away profile missing from response: %s", getRR.Body.String())
	}
}

func TestHandleLoadModelProfileRejectsUnknown(t *testing.T) {
	lm := loadmodel.NewService(nil, telemetry.NewStore(), "site", 4000, 17250)
	srv := New(&Deps{LoadModel: lm})

	req := httptest.NewRequest(http.MethodPost, "/api/loadmodel/profile", strings.NewReader(`{"profile":"vacation"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", rr.Code, rr.Body.String())
	}
}

func TestHandleLoadModelProfileTakesAReturn(t *testing.T) {
	lm := loadmodel.NewService(nil, telemetry.NewStore(), "site", 4000, 17250)
	srv := New(&Deps{LoadModel: lm})
	type answer struct {
		Profile     string `json:"profile"`
		AwayUntilMS *int64 `json:"away_until_ms"`
		Error       string `json:"error"`
	}
	call := func(method, path, body string, want int) answer {
		t.Helper()
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		srv.Handler().ServeHTTP(rr, req)
		var out answer
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil || rr.Code != want {
			t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, rr.Code, rr.Body.String(), want)
		}
		return out
	}
	state := func(profile string, until int64) {
		t.Helper()
		got := call("GET", "/api/loadmodel", "", 200)
		// A client offers the choice only where the field is present.
		if got.AwayUntilMS == nil || got.Profile != profile || *got.AwayUntilMS != until {
			t.Fatalf("box says %+v, want %s until %d", got, profile, until)
		}
	}
	const path = "/api/loadmodel/profile"
	state("home", 0)
	until := time.Now().Add(72 * time.Hour).UnixMilli()
	if got := call("POST", path, fmt.Sprintf(`{"profile":"away","until_ms":%d}`, until), 200); got.Profile != "away" || *got.AwayUntilMS != until {
		t.Fatalf("answered %+v", got)
	}
	state("away", until)

	for _, body := range []string{
		`{"profile":"away","until_ms":1}`,
		`{"profile":"away","until_ms":-1}`,
		fmt.Sprintf(`{"profile":"away","until_ms":%d}`, time.Now().Add(400*24*time.Hour).UnixMilli()),
		`{"profile":"away","until_ms":9223372036854775807}`,
		fmt.Sprintf(`{"profile":"home","until_ms":%d}`, until),
	} {
		if got := call("POST", path, body, 400); got.Error == "" {
			t.Fatalf("%s was refused without a reason", body)
		}
		state("away", until)
	}

	call("POST", path, `{"profile":"away"}`, 200)
	state("away", 0)
	call("POST", path, `{"profile":"home"}`, 200)
	state("home", 0)

	if mark := srv.marks["POST "+path]; mark.tier != Configure || !mark.noStepUp {
		t.Fatalf("the phone needs an owner and no passkey for it: %+v", mark)
	}
}
