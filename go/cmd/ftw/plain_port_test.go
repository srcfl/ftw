package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Viktor, 18 December 2026: "ftw.local kan inte nås". The address people
// are told has no port, and nothing answered port 80.
func TestPlainPortSendsTheBrowserToTheBoxPage(t *testing.T) {
	h := plainPortRedirect(8080)
	cases := []struct{ url, host, want string }{
		{"/", "ftw.local", "http://ftw.local:8080/"},
		{"/setup", "ftw.local", "http://ftw.local:8080/setup"},
		{"/?tab=access", "ftw.local:80", "http://ftw.local:8080/?tab=access"},
		{"/", "192.168.1.23", "http://192.168.1.23:8080/"},
		{"/", "[fe80::1]", "http://[fe80::1]:8080/"},
		{"/", "evil.example/x@", "http://10.0.0.5:8080/"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.url, nil)
		req.Host = c.host
		local := &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 80}
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(local)))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusFound || rr.Header().Get("Location") != c.want {
			t.Errorf("%s %s: %d %q, want 302 %q", c.host, c.url, rr.Code, rr.Header().Get("Location"), c.want)
		}
	}
}

func TestPlainPortReachesNoRoute(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://ftw.local/api/config", strings.NewReader("{}"))
	rr := httptest.NewRecorder()
	plainPortRedirect(8080).ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed || rr.Header().Get("Location") != "" {
		t.Fatalf("POST on port 80: %d %q", rr.Code, rr.Header().Get("Location"))
	}
}

func TestPlainPortLeavesOthersTheirPort80(t *testing.T) {
	dir := t.TempDir()
	box := filepath.Join(dir, "ftw-box.json")
	if !plainPortWanted(8080, box) {
		t.Fatal("a native box should answer port 80")
	}
	if plainPortWanted(80, box) {
		t.Fatal("Core on port 80 has nothing to send on")
	}
	if err := os.WriteFile(box, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if plainPortWanted(8080, box) {
		t.Fatal("the box image's own network program answers port 80")
	}
	t.Setenv("FTW_BUNDLE", "home_assistant_addon")
	if plainPortWanted(8080, filepath.Join(dir, "none.json")) {
		t.Fatal("Home Assistant opens FTW through its own page")
	}
}

func TestNativeServiceMayAnswerPort80(t *testing.T) {
	unit, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "ftw-native.service"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "\nAmbientCapabilities=CAP_NET_BIND_SERVICE\n") {
		t.Fatal("the native service gives Core no right to port 80")
	}
}

// Viktor's box runs the balena image, where Core is root with every
// capability dropped: it could not answer port 80 either.
func TestBalenaCoreMayAnswerPort80(t *testing.T) {
	compose, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "balena", "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(compose)
	start := strings.Index(text, "\n  ftw:\n")
	end := strings.Index(text, "\n  mdns:\n")
	if start < 0 || end < start {
		t.Fatal("no ftw service in the balena compose file")
	}
	if !strings.Contains(text[start:end], "    cap_add:\n      - NET_BIND_SERVICE\n") {
		t.Fatal("balena's Core has no right to port 80")
	}
}
