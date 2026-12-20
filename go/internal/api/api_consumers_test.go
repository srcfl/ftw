package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/protocol"
)

func consumersRequest(t *testing.T, srv *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var got map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	return rr.Code, got
}

func TestConsumersReportListAndClear(t *testing.T) {
	hub := consumers.NewHub(nil)
	var reasons []string
	hub.SetOnChange(func(r string) { reasons = append(reasons, r) })
	srv := New(&Deps{Consumers: hub})

	code, got := consumersRequest(t, srv, http.MethodPut, "/api/consumers/bastu", `{"kind":"sauna","phases":[1],"power_w":6000}`)
	live, _ := got["live"].(map[string]any)
	if code != http.StatusOK || got["kind"] != "sauna" || live["running"] != true {
		t.Fatalf("PUT = %d %v", code, got)
	}
	if len(reasons) != 1 || reasons[0] != "consumer_on" {
		t.Fatalf("the plan did not hear of it: %v", reasons)
	}

	// What the forecast worker learned and expects, and how it scored.
	now := time.Now().UnixMilli()
	hub.SetNext(map[string][]consumers.Window{"bastu": {{StartMs: now, EndMs: now + 3_600_000, W: 4500}}})
	hub.SetLearned(nil, &consumers.RestPhases{Share: [3]float64{0.4, 0.3, 0.3}, Quarters: 400})
	hub.SetScore([]consumers.LeadScore{{Lead: "0-1h", Hours: 70, Days: 4, PartsMAEW: 700, HouseMAEW: 1100, Source: "energyplan"}})

	code, got = consumersRequest(t, srv, http.MethodGet, "/api/consumers", "")
	list, _ := got["consumers"].([]any)
	if code != http.StatusOK || len(list) != 1 {
		t.Fatalf("GET = %d %v", code, got)
	}
	first, _ := list[0].(map[string]any)
	next, _ := first["next"].([]any)
	if first["name"] != "bastu" || len(next) != 1 || next[0].(map[string]any)["w"].(float64) != 4500 {
		t.Fatalf("listed = %v", first)
	}
	rest, _ := got["rest_phases"].(map[string]any)
	score, _ := got["score"].([]any)
	if rest["quarters"].(float64) != 400 || len(score) != 1 || score[0].(map[string]any)["parts_mae_w"].(float64) != 700 {
		t.Fatalf("rest %v, score %v", rest, score)
	}

	code, got = consumersRequest(t, srv, http.MethodDelete, "/api/consumers/bastu?forget=true", "")
	if code != http.StatusOK || got["cleared"] != true {
		t.Fatalf("DELETE = %d %v", code, got)
	}
	if _, got = consumersRequest(t, srv, http.MethodGet, "/api/consumers", ""); len(got["consumers"].([]any)) != 0 {
		t.Fatalf("after DELETE = %v", got)
	}
}

func TestConsumersRefuseAndSayWhy(t *testing.T) {
	srv := New(&Deps{Consumers: consumers.NewHub(nil)})
	for body, want := range map[string]string{
		`{"kind":"jacuzzi"}`:              "kind must be one of",
		`{"running":true,"power_w":2000}`: `unknown field "running"`,
		`{"power_w":-5}`:                  "power_w",
		`{"phases":[0]}`:                  "phases",
		`not json`:                        "not a consumer input",
	} {
		code, got := consumersRequest(t, srv, http.MethodPut, "/api/consumers/bastu", body)
		msg, _ := got["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(msg, want) {
			t.Errorf("%s: %d %q, want 400 naming %q", body, code, msg, want)
		}
	}
	code, got := consumersRequest(t, New(&Deps{}), http.MethodPut, "/api/consumers/bastu", `{}`)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("without a hub = %d %v", code, got)
	}
	if code, got := consumersRequest(t, New(&Deps{}), http.MethodGet, "/api/consumers", ""); code != http.StatusOK || len(got["consumers"].([]any)) != 0 {
		t.Fatalf("GET without a hub = %d %v", code, got)
	}
}

// The owner's assistant passes on a charger's plan from another service on
// the owner's yes. A caller without the dispatch grant is told which grant
// it lacks.
func TestAnAssistantReportsAConsumer(t *testing.T) {
	hub := consumers.NewHub(nil)
	s := New(&Deps{Consumers: hub})
	start := time.Now().Add(2 * time.Hour).UnixMilli()
	body := fmt.Sprintf(`{"kind":"ev_charger","forecast":[{"start_ms":%d,"end_ms":%d,"w":11000}]}`, start, start+3*3600_000)

	code, answer := agentWriteCall(t, s, http.MethodPut, "/api/consumers/laddbox", body, false)
	if code == http.StatusOK || answer["code"] != agentWriteNeedsYes || len(hub.Statuses(time.Now())) != 0 {
		t.Fatalf("without the owner's yes: %d %v", code, answer)
	}
	if code, answer = agentWriteCall(t, s, http.MethodPut, "/api/consumers/laddbox", body, true); code != http.StatusOK {
		t.Fatalf("with the owner's yes: %d %v", code, answer)
	}
	if got := hub.Statuses(time.Now()); len(got) != 1 || got[0].OwnForecast == nil || got[0].Kind != consumers.KindEVCharger {
		t.Fatalf("statuses = %+v", got)
	}
	if code, answer = agentWriteCall(t, s, http.MethodDelete, "/api/consumers/laddbox", "", true); code != http.StatusOK {
		t.Fatalf("clear: %d %v", code, answer)
	}
	if got := hub.Statuses(time.Now()); len(got) != 1 || got[0].OwnForecast != nil {
		t.Fatalf("after clear = %+v", got)
	}

	r := httptest.NewRequest(http.MethodPut, "/api/consumers/laddbox", strings.NewReader(body))
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{Kind: apiauth.KindAgent, Role: apiauth.RoleAgent, Subject: "agent:test",
		Scopes: apiauth.NewScopeSet(protocol.ScopeLiveRead)}))
	r.SetPathValue("name", "laddbox")
	w := httptest.NewRecorder()
	s.handlePutConsumer(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), protocol.ScopeDispatchWrite) {
		t.Fatalf("a caller without the grant: %d %s", w.Code, w.Body.String())
	}
}
