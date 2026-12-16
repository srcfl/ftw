package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postOwnFile(t *testing.T, s *Server, id, action string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/drivers/"+id+"/own_file/"+action, nil))
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body
}

// keepOwnDriver does what left a tester stuck: an edited driver was kept.
func keepOwnDriver(t *testing.T, s *Server) {
	t.Helper()
	if code, body := postDraft(t, s, "demo", `{"lua":`+quote(draftLua)+`}`); code != 200 {
		t.Fatal(code, body)
	}
	if code, body := postDraftAction(t, s, "demo", "keep"); code != 200 {
		t.Fatal(code, body)
	}
}

func TestAnOwnerLeavesTheirOwnDriverFileAndTakesItBack(t *testing.T) {
	s, bundled, user, cfg := draftServer(t)
	own, release := filepath.Join(user, "demo.lua"), filepath.Join(bundled, "demo.lua")
	if s.ownFile("demo") != nil {
		t.Fatal("a driver without an own file offers to leave one")
	}
	keepOwnDriver(t, s)
	if got := s.ownFile("demo"); got == nil || !got.Running || got.SetAside || got.NextVersion != "1.0.0" || got.NextSource != "bundled" {
		t.Fatalf("own file = %+v", got)
	}
	if runningLua(cfg) != own {
		t.Fatalf("runs %s", runningLua(cfg))
	}

	code, body := postOwnFile(t, s, "demo", "set_aside")
	if code != 200 || body["running"] != "1.0.0" || runningLua(cfg) != release || fileExists(own) {
		t.Fatalf("%d %v, runs %s", code, body, runningLua(cfg))
	}
	if got := s.ownFile("demo"); got == nil || got.Running || !got.SetAside {
		t.Fatalf("own file = %+v", got)
	}
	// The release's driver keeps running after a restart, and the saved file
	// is no driver of its own in the catalog.
	if got := s.resolveOverlayPath("demo.lua"); got != release {
		t.Fatalf("a restart would load %s", got)
	}
	if entry, err := s.catalogEntryByID("demo"); err != nil || entry.Version != "1.0.0" {
		t.Fatal(entry, err)
	}
	if code, _ := postOwnFile(t, s, "demo", "set_aside"); code != 409 {
		t.Fatalf("set aside twice = %d", code)
	}

	if code, body := postOwnFile(t, s, "demo", "use"); code != 200 || body["running"] != "own file" || runningLua(cfg) != own {
		t.Fatalf("%d %v, runs %s", code, body, runningLua(cfg))
	}
	if raw, err := os.ReadFile(own); err != nil || string(raw) != draftLua {
		t.Fatalf("the owner's file changed: %v %q", err, raw)
	}
	if code, _ := postOwnFile(t, s, "demo", "use"); code != 409 {
		t.Fatalf("use twice = %d", code)
	}
}

func TestLeavingAnOwnDriverFileNeedsADriverThatStarts(t *testing.T) {
	s, bundled, user, cfg := draftServer(t)
	own, release := filepath.Join(user, "demo.lua"), filepath.Join(bundled, "demo.lua")
	keepOwnDriver(t, s)

	writeSourceDriver(t, bundled, "demo.lua", "demo", "1.0.0", "function driver_init(cfg) error(\"no such register\") end\nfunction driver_poll() return 1000 end\n")
	code, body := postOwnFile(t, s, "demo", "set_aside")
	if code != 502 || !strings.Contains(body["error"].(string), "no such register") || !strings.Contains(body["error"].(string), "put the previous one back") {
		t.Fatal(code, body)
	}
	if raw, err := os.ReadFile(own); err != nil || string(raw) != draftLua || runningLua(cfg) != own || s.deps.Registry.Env("demo-1") == nil {
		t.Fatalf("the owner's file does not run again: %v, %s", err, runningLua(cfg))
	}

	if err := os.Remove(release); err != nil {
		t.Fatal(err)
	}
	if code, body := postOwnFile(t, s, "demo", "set_aside"); code != 409 || !strings.Contains(body["error"].(string), "no other copy") || !fileExists(own) {
		t.Fatal(code, body)
	}
	if got := s.ownFile("demo"); got == nil || !got.Running || got.NextSource != "" {
		t.Fatalf("own file = %+v", got)
	}
}

func TestAnOwnDriverFileWaitsForARunningDraft(t *testing.T) {
	s, _, user, _ := draftServer(t)
	keepOwnDriver(t, s)
	if code, body := postDraft(t, s, "demo", `{"lua":`+quote(strings.Replace(draftLua, "99", "98", 1))+`}`); code != 200 {
		t.Fatal(code, body)
	}
	if code, body := postOwnFile(t, s, "demo", "set_aside"); code != 409 || !strings.Contains(body["error"].(string), "draft is running") {
		t.Fatal(code, body)
	}
	if code, _ := postDraftAction(t, s, "demo", "revert"); code != 200 {
		t.Fatal(code)
	}
	if raw, _ := os.ReadFile(filepath.Join(user, "demo.lua")); string(raw) != draftLua {
		t.Fatalf("own file = %q", raw)
	}
}

func TestAnOlderSavedDriverFileIsKept(t *testing.T) {
	s, _, user, _ := draftServer(t)
	keepOwnDriver(t, s)
	if code, body := postOwnFile(t, s, "demo", "set_aside"); code != 200 {
		t.Fatal(code, body)
	}
	newer := strings.Replace(draftLua, "99", "98", 1)
	if err := os.WriteFile(filepath.Join(user, "demo.lua"), []byte(newer), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, body := postOwnFile(t, s, "demo", "set_aside"); code != 200 {
		t.Fatal(code, body)
	}
	saved := map[string]bool{}
	files, _ := os.ReadDir(filepath.Join(user, ownFileDirName))
	for _, f := range files {
		raw, _ := os.ReadFile(filepath.Join(user, ownFileDirName, f.Name()))
		saved[string(raw)] = true
	}
	if len(files) != 2 || !saved[draftLua] || !saved[newer] {
		t.Fatalf("saved %d files", len(files))
	}
	if code, _ := postOwnFile(t, s, "demo", "use"); code != 200 {
		t.Fatal(code)
	}
	if raw, _ := os.ReadFile(filepath.Join(user, "demo.lua")); string(raw) != newer {
		t.Fatalf("the newest own file did not come back: %q", raw)
	}
}
