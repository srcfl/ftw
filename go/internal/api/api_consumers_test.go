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

func TestConsumersAnnounceListAndClear(t *testing.T) {
	store := consumers.NewStore()
	var reasons []string
	store.SetOnChange(func(r string) { reasons = append(reasons, r) })
	srv := New(&Deps{Consumers: store})

	until := time.Now().Add(time.Hour).UnixMilli()
	code, got := consumersRequest(t, srv, http.MethodPut, "/api/consumers/nibe",
		fmt.Sprintf(`{"kind":"heat_pump","running":true,"power_w":2800,"until_ms":%d}`, until))
	if code != http.StatusOK || got["kind"] != "heat_pump" || got["source"] != "announced" {
		t.Fatalf("PUT = %d %v", code, got)
	}
	if len(reasons) != 1 {
		t.Fatalf("the plan did not hear of it: %v", reasons)
	}

	code, got = consumersRequest(t, srv, http.MethodGet, "/api/consumers", "")
	list, _ := got["consumers"].([]any)
	if code != http.StatusOK || len(list) != 1 {
		t.Fatalf("GET = %d %v", code, got)
	}
	first, _ := list[0].(map[string]any)
	windows, _ := first["windows"].([]any)
	if first["name"] != "nibe" || len(windows) != 1 {
		t.Fatalf("listed = %v", first)
	}

	code, got = consumersRequest(t, srv, http.MethodDelete, "/api/consumers/nibe", "")
	if code != http.StatusOK || got["cleared"] != true {
		t.Fatalf("DELETE = %d %v", code, got)
	}
	if _, got = consumersRequest(t, srv, http.MethodGet, "/api/consumers", ""); len(got["consumers"].([]any)) != 0 {
		t.Fatalf("after DELETE = %v", got)
	}
}

func TestConsumersRefuseAndSayWhy(t *testing.T) {
	srv := New(&Deps{Consumers: consumers.NewStore()})
	for body, want := range map[string]string{
		`{"kind":"jacuzzi"}`:                         "kind must be",
		`{"running":true,"power_w":2000}`:            "until_ms",
		`{"running":true,"power_w":-5,"until_ms":1}`: "power_w",
		`not json`: "",
	} {
		code, got := consumersRequest(t, srv, http.MethodPut, "/api/consumers/bastu", body)
		msg, _ := got["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(msg, want) {
			t.Errorf("%s: %d %q, want 400 naming %q", body, code, msg, want)
		}
	}
	code, got := consumersRequest(t, New(&Deps{}), http.MethodPut, "/api/consumers/bastu", `{}`)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("without a store = %d %v", code, got)
	}
	if code, got := consumersRequest(t, New(&Deps{}), http.MethodGet, "/api/consumers", ""); code != http.StatusOK || len(got["consumers"].([]any)) != 0 {
		t.Fatalf("GET without a store = %d %v", code, got)
	}
}

// The owner's assistant tells the planner about a coming load on the owner's
// yes. A caller without the dispatch grant is told which grant it lacks.
func TestAnAssistantAnnouncesAConsumer(t *testing.T) {
	store := consumers.NewStore()
	s := New(&Deps{Consumers: store})
	start := time.Now().Add(2 * time.Hour).UnixMilli()
	body := fmt.Sprintf(`{"kind":"sauna","windows":[{"start_ms":%d,"end_ms":%d,"w":6000}]}`, start, start+90*60_000)

	code, answer := agentWriteCall(t, s, http.MethodPut, "/api/consumers/bastu", body, false)
	if code == http.StatusOK || answer["code"] != agentWriteNeedsYes || len(store.Reports(time.Now())) != 0 {
		t.Fatalf("without the owner's yes: %d %v", code, answer)
	}
	if code, answer = agentWriteCall(t, s, http.MethodPut, "/api/consumers/bastu", body, true); code != http.StatusOK {
		t.Fatalf("with the owner's yes: %d %v", code, answer)
	}
	if got := store.Reports(time.Now()); len(got) != 1 || got[0].Name != "bastu" || got[0].Source != consumers.SourceAnnounced {
		t.Fatalf("reports = %+v", got)
	}
	if code, answer = agentWriteCall(t, s, http.MethodDelete, "/api/consumers/bastu", "", true); code != http.StatusOK || len(store.Reports(time.Now())) != 0 {
		t.Fatalf("clear: %d %v", code, answer)
	}

	r := httptest.NewRequest(http.MethodPut, "/api/consumers/bastu", strings.NewReader(body))
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{Kind: apiauth.KindAgent, Role: apiauth.RoleAgent, Subject: "agent:test",
		Scopes: apiauth.NewScopeSet(protocol.ScopeLiveRead)}))
	r.SetPathValue("name", "bastu")
	w := httptest.NewRecorder()
	s.handlePutConsumer(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), protocol.ScopeDispatchWrite) {
		t.Fatalf("a caller without the grant: %d %s", w.Code, w.Body.String())
	}
}
