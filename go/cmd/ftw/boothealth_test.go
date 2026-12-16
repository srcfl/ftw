package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootPageNeverClaimsAPIReadiness(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "boot.html"), []byte("<!doctype html><h1>Preparing FTW</h1>"), 0600); err != nil {
		t.Fatal(err)
	}
	boot := newBootPhaseHandler(dir)
	for _, path := range []string{"/api/health", "/api/status", "/api/version/update/status", "/"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			boot.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			want := http.StatusServiceUnavailable
			if path == "/api/health" {
				want = http.StatusOK
			}
			if w.Code != want {
				t.Fatalf("status=%d want=%d", w.Code, want)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("startup responses must not be cached")
			}
			if strings.HasPrefix(path, "/api/") {
				var body struct{ Status, Error string }
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if path == "/api/health" && body.Status != "starting" {
					t.Fatal("health must say starting")
				}
				if path != "/api/health" && body.Error != "starting" {
					t.Fatal("full API must stay unavailable")
				}
			} else if path == "/" && !strings.Contains(w.Body.String(), "Preparing FTW") {
				t.Fatal("browser must get startup page")
			}
		})
	}
}
