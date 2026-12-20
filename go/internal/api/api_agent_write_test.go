package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/protocol"
)

const writeCarID = "0123456789abcdef0123456789abcdef"

func agentWriteCallAs(t *testing.T, s *Server, role string, guard func() error, call protocol.SetupAPIWrite, scopes ...string) (int, map[string]any) {
	t.Helper()
	if len(scopes) == 0 {
		scopes = []string{protocol.ScopeSetupWrite}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/setup/draft", nil)
	r = r.WithContext(apiauth.WithCaller(r.Context(), apiauth.Caller{Kind: apiauth.KindAgent, Role: role, Subject: "agent:test", Scopes: apiauth.NewScopeSet(scopes...)}))
	w := httptest.NewRecorder()
	s.ServeAgentSetup(w, r, protocol.MsgSetupEdit, protocol.SetupCall{API: &call}, guard)
	var answer map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s %s: %d %q", call.Method, call.Path, w.Code, w.Body.String())
	}
	return w.Code, answer
}

func agentWriteCall(t *testing.T, s *Server, method, path, body string, confirmed bool) (int, map[string]any) {
	t.Helper()
	return agentWriteCallAs(t, s, apiauth.RoleAgent, allow, protocol.SetupAPIWrite{Method: method, Path: path, Body: []byte(body), Confirmed: confirmed})
}

// An assistant keeps the owner's list of cars as the box's page does: it
// adds a car, says how fast it charges and removes it.
func TestAnAssistantKeepsTheListOfCars(t *testing.T) {
	s, _, rt := carsServer(t)
	before := len(rt.Cars())
	find := func() *protocol.Car {
		for _, c := range rt.Cars() {
			if c.ID == writeCarID {
				return &c
			}
		}
		return nil
	}
	if code, answer := agentWriteCall(t, s, "POST", "/api/cars", `{"id":"`+writeCarID+`","name":"Family car","max_w":11000,"phases":3}`, true); code != http.StatusOK {
		t.Fatal(code, answer)
	}
	if c := find(); c == nil || c.Name != "Family car" || c.MaxW != 11000 || c.Phases != 3 {
		t.Fatalf("added %+v", c)
	}
	if code, answer := agentWriteCall(t, s, "PATCH", "/api/cars/"+writeCarID, `{"max_w":7360,"phases":1}`, true); code != http.StatusOK {
		t.Fatal(code, answer)
	}
	if c := find(); c.MaxW != 7360 || c.Phases != 1 || c.Name != "Family car" {
		t.Fatalf("changed %+v", c)
	}
	// The box's own checks answer an assistant as they answer the page.
	if code, answer := agentWriteCall(t, s, "PATCH", "/api/cars/"+writeCarID, `{"max_w":"fast"}`, true); code != http.StatusBadRequest || answer["arg"] != "max_w" {
		t.Fatal(code, answer)
	}
	if code, answer := agentWriteCall(t, s, "DELETE", "/api/cars/"+writeCarID, "", true); code != http.StatusOK || len(rt.Cars()) != before {
		t.Fatal(code, answer, rt.Cars())
	}
}

// Nothing changes before the user's yes, without a live grant, or for anyone
// but an assistant.
func TestAnAssistantChangesNothingWithoutAYesAndALiveGrant(t *testing.T) {
	s, _, rt := carsServer(t)
	before := len(rt.Cars())
	add := protocol.SetupAPIWrite{Method: "POST", Path: "/api/cars", Body: []byte(`{"id":"` + writeCarID + `","name":"Family car"}`)}
	if code, answer := agentWriteCallAs(t, s, apiauth.RoleAgent, allow, add); code != http.StatusBadRequest || answer["code"] != agentWriteNeedsYes {
		t.Fatal(code, answer)
	}
	add.Confirmed = true
	checks := 0
	ended := func() error {
		// The grant holds when the call arrives and ends before the change.
		if checks++; checks > 1 {
			return errors.New("revoked")
		}
		return nil
	}
	if code, answer := agentWriteCallAs(t, s, apiauth.RoleAgent, ended, add); code != http.StatusForbidden || checks != 2 {
		t.Fatal(code, checks, answer)
	}
	if code, answer := agentWriteCallAs(t, s, apiauth.RoleSupport, allow, add); code != http.StatusForbidden || answer["code"] != agentWriteClosed {
		t.Fatal(code, answer)
	}
	if code, _ := agentWriteCallAs(t, s, apiauth.RoleAgent, allow, add, protocol.ScopeDiagRun, protocol.ScopeGoalsRequest); code != http.StatusForbidden {
		t.Fatal("changed a car without the setup right", code)
	}
	if len(rt.Cars()) != before {
		t.Fatalf("the list changed: %+v", rt.Cars())
	}
}

// How a car charges waits for the owner's approval, also for a new car.
func TestAnAssistantAddsACarWithoutItsGoal(t *testing.T) {
	s, _, rt := carsServer(t)
	before := len(rt.Cars())
	for _, extra := range []string{`"goal":{"target":0.8}`, `"goals":[]`, `"surplus_only":true`} {
		code, answer := agentWriteCall(t, s, "POST", "/api/cars", `{"id":"`+writeCarID+`","name":"Family car",`+extra+`}`, true)
		if code != http.StatusBadRequest || !strings.Contains(answer["error"].(string), "car.goal.set") {
			t.Fatal(extra, code, answer)
		}
	}
	if len(rt.Cars()) != before {
		t.Fatal("a car was added with its goal")
	}
}

// Every change the box's API has is open to an assistant, or closed with the
// way to do it instead. The closed list is written out, so closing a route
// is a choice someone makes here and not an accident.
func TestEveryChangeIsOpenToAnAssistantOrSaysWhatToDoInstead(t *testing.T) {
	s, _, _ := carsServer(t)
	open, closed := s.agentWriteCatalog()
	writes := 0
	for pattern, mark := range s.marks {
		if !mark.static && !strings.HasPrefix(pattern, "GET ") {
			writes++
		}
	}
	if len(open)+len(closed) != writes {
		t.Fatalf("%d open and %d closed, of %d", len(open), len(closed), writes)
	}
	for _, route := range open {
		if route.Description == "" || route.Scope != protocol.ScopeSetupWrite {
			t.Errorf("%s %s is open and not described: add it to agentWriteHints", route.Method, route.Path)
		}
	}
	for pattern := range agentWriteHints {
		if ok, _ := agentWrite(pattern, s.marks[pattern]); !ok {
			t.Errorf("agentWriteHints describes %q, which is not open", pattern)
		}
	}
	for pattern := range agentWritesElsewhere {
		if _, ok := s.marks[pattern]; !ok {
			t.Errorf("agentWritesElsewhere names %q, which the box does not have", pattern)
		}
	}
	for pattern := range agentWritesToo {
		if _, ok := s.marks[pattern]; !ok {
			t.Errorf("agentWritesToo names %q, which the box does not have", pattern)
		}
	}
	// Control the box has no assistant command for yet. Shorten this list;
	// do not add to it without saying why.
	noCommand := []string{
		"POST /api/ev/command", "POST /api/ev_charging", "POST /api/loadpoints/{id}/force_start",
		// The test ends by itself within minutes.
		"POST /api/self_tune/cancel",
		// A V2X command has no end of its own.
		"POST /api/v2x/command",
		// A standby's takeover gets its own op in the registry next
		// (standby.set, the plan on #2286).
		"POST /api/standby",
	}
	for _, route := range closed {
		pattern := route.Method + " " + route.Path
		if route.Instead == "" {
			t.Errorf("%s is closed and says nothing", pattern)
		}
		if strings.Contains(route.Instead, "no assistant command") != slices.Contains(noCommand, pattern) {
			t.Errorf("%s: %s", pattern, route.Instead)
		}
		if strings.Contains(route.Instead, "only on the box's own page") {
			t.Errorf("%s is closed by its tier alone: open it or say what to do instead", pattern)
		}
	}
}

// The hints send an assistant to reads that exist.
func TestTheHintsNameReadsTheBoxHas(t *testing.T) {
	s, _, _ := carsServer(t)
	read := regexp.MustCompile(`GET (/api/[a-z0-9_/{}-]+)`)
	for pattern, hint := range agentWriteHints {
		texts := []string{hint.Description}
		for _, text := range hint.Body {
			texts = append(texts, text)
		}
		for _, found := range read.FindAllStringSubmatch(strings.Join(texts, "\n"), -1) {
			if _, ok := s.marks["GET "+found[1]]; !ok {
				t.Errorf("%s points at %s, which the box does not have", pattern, found[1])
			}
		}
	}
}

// Access, control of energy and typed work stay closed, whatever the body
// says and however the path is written.
func TestAnAssistantNeverReachesAccessOrControlThroughSettings(t *testing.T) {
	s, _, _ := carsServer(t)
	for _, c := range []struct{ method, path, says string }{
		{"POST", "/api/agents", "who has access"},
		{"POST", "/api/agents/offer", "who has access"},
		{"POST", "/api/agents/agent-1/widen", "who has access"},
		{"POST", "/api/agent-requests/req-1", "who has access"},
		{"POST", "/api/agent-invites", "who has access"},
		{"POST", "/api/app-link/pairing", "who has access"},
		{"PATCH", "/api/app-link/devices/phone-1", "who has access"},
		{"POST", "/api/auth/password", "who has access"},
		{"POST", "/api/claim/reset", "who has access"},
		{"POST", "/api/cloud/grant", "who has access"},
		{"POST", "/api/backups", "who has access"},
		{"POST", "/api/research/share", "who has access"},
		{"POST", "/api/mode", "site.mode.set"},
		{"POST", "/api/battery/goal", "battery.goal.set as agent.request"},
		{"POST", "/api/loadpoints/garage/manual_hold", "loadpoint.hold as a command"},
		{"POST", "/api/battery/manual_hold", "battery.hold as a command"},
		{"POST", "/api/pv/manual_hold", "pv.hold as a command"},
		{"POST", "/api/loadpoints/garage/battery_boost", "loadpoint.boost as a command"},
		{"POST", "/api/self_tune/start", "battery.selftest.start as agent.request"},
		{"POST", "/api/peak_import_ceiling", "site.limits.set as agent.request"},
		{"POST", "/api/v2x/command", "moves energy"},
		{"PUT", "/api/cars/car-1/goal", "car.goal.set"},
		{"POST", "/api/config", "setup draft"},
		{"POST", "/api/drivers/test", "draft"},
		{"POST", "/api/driver-lab/review", "Only the owner"},
	} {
		code, answer := agentWriteCall(t, s, c.method, c.path, `{}`, true)
		if code != http.StatusForbidden || answer["code"] != agentWriteClosed || !strings.Contains(answer["error"].(string), c.says) {
			t.Errorf("%s %s: %d %v", c.method, c.path, code, answer)
		}
	}
	for _, path := range []string{"/api/nothing", "/api/cars%2F..%2Fagents"} {
		if code, answer := agentWriteCall(t, s, "POST", path, `{}`, true); code != http.StatusNotFound || answer["code"] != agentWriteUnknown {
			t.Errorf("%s: %d %v", path, code, answer)
		}
	}
}

// The catalogue an assistant starts with lists its changes beside its reads.
func TestTheCatalogueListsWhatAnAssistantMayChange(t *testing.T) {
	s, _, _ := carsServer(t)
	_, doc := diagnosticRead(t, s, protocol.AgentAPICatalogPath, protocol.APIRead{Path: protocol.AgentAPICatalogPath})
	var writes, elsewhere []agentWriteRoute
	if json.Unmarshal(doc["writes"], &writes) != nil || json.Unmarshal(doc["writesElsewhere"], &elsewhere) != nil {
		t.Fatalf("%s", doc["writes"])
	}
	has := func(list []agentWriteRoute, method, path string) bool {
		return slices.ContainsFunc(list, func(r agentWriteRoute) bool { return r.Method == method && r.Path == path })
	}
	if !has(writes, "PATCH", "/api/cars/{id}") || !has(writes, "POST", "/api/version/update") || !has(elsewhere, "POST", "/api/mode") {
		t.Fatalf("writes %v, elsewhere %v", writes, elsewhere)
	}
	if raw := string(doc["writePolicy"]); !strings.Contains(raw, "confirmed: true") {
		t.Fatal(raw)
	}
}
