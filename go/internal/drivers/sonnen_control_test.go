package drivers

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The bundled sonnen driver under Core's own Lua host and host.http_put.
// device-drivers tests the driver in its harness; these tests pin what
// reaches a sonnenBatterie when Core hosts it.

type fakeSonnen struct {
	mu   sync.Mutex
	mode string
	log  []string // "METHOD path body"
}

func (f *fakeSonnen) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Auth-Token") != "tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.log = append(f.log, r.Method+" "+r.URL.Path+" "+string(b))
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v2/configurations":
		_, _ = w.Write([]byte(`{"EM_OperatingMode":"` + f.mode + `","IC_InverterMaxPower_w":9900}`))
	case r.Method == http.MethodPut && r.URL.Path == "/api/v2/configurations":
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mode = strings.TrimPrefix(string(b), "EM_OperatingMode=")
		_, _ = w.Write([]byte(`{"EM_OperatingMode":"` + f.mode + `"}`))
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v2/setpoint/"):
		if f.mode != "1" {
			_, _ = w.Write([]byte(`false`))
			return
		}
		_, _ = w.Write([]byte(`true`))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v2/latestdata":
		_, _ = w.Write([]byte(`{"USOC":50,"Pac_total_W":0,"Timestamp":"2026-12-05 12:00:00"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeSonnen) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, l := range f.log {
		if !strings.HasPrefix(l, "GET ") {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

func startSonnen(t *testing.T, allowWrite bool) (*LuaDriver, *fakeSonnen) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	luaPath := filepath.Join(wd, "..", "..", "..", "drivers", "sonnen.lua")
	if _, err := os.Stat(luaPath); err != nil {
		t.Fatalf("sonnen.lua not found at %s: %v", luaPath, err)
	}
	unit := &fakeSonnen{mode: "2"}
	srv := httptest.NewServer(unit)
	t.Cleanup(srv.Close)
	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}

	env := NewHostEnv("sonnen", telemetry.NewStore()).WithHTTP()
	if allowWrite {
		env = env.WithHTTPAllowWrite()
	}
	d, err := NewLuaDriver(luaPath, env)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	t.Cleanup(d.Cleanup)
	if err := d.Init(context.Background(), map[string]any{
		"host": host, "port": port, "api_token": "tok",
	}); err != nil {
		t.Fatalf("init: %v", err)
	}
	return d, unit
}

func TestSonnenControlThroughCoreHTTPPut(t *testing.T) {
	d, unit := startSonnen(t, true)
	ctx := context.Background()

	if err := d.Command(ctx, []byte(`{"action":"battery","power_w":500}`)); err != nil {
		t.Fatalf("charge: %v", err)
	}
	if err := d.Command(ctx, []byte(`{"action":"battery","power_w":-800}`)); err != nil {
		t.Fatalf("discharge: %v", err)
	}
	if err := d.DefaultMode(); err != nil {
		t.Fatalf("default mode: %v", err)
	}

	got := unit.writes()
	want := []string{
		"PUT /api/v2/configurations EM_OperatingMode=1",
		"POST /api/v2/setpoint/charge/500",
		"POST /api/v2/setpoint/discharge/800",
		"POST /api/v2/setpoint/charge/0", // clear the setpoint, then hand back
		"PUT /api/v2/configurations EM_OperatingMode=2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("writes to the unit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Without capabilities.http.allow_write, host.http_put refuses, so the
// driver never takes manual mode and never posts a setpoint, although
// host.http_post itself is not gated by the write grant.
func TestSonnenWithoutAllowWritePostsNoSetpoint(t *testing.T) {
	d, unit := startSonnen(t, false)

	if err := d.Command(context.Background(), []byte(`{"action":"battery","power_w":500}`)); err == nil {
		t.Fatal("battery command succeeded without allow_write")
	}
	if got := unit.writes(); len(got) != 0 {
		t.Fatalf("the unit saw writes without allow_write: %v", got)
	}
}
