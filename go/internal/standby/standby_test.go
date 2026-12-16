package standby

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestGuardDisabled(t *testing.T) {
	g := New(Options{Enabled: false})
	if g.Enabled() {
		t.Fatal("expected disabled guard")
	}
	if g.Held() {
		t.Fatal("disabled guard must not hold actuation")
	}
	if got := g.State(); got != StateDisabled {
		t.Fatalf("State() = %q, want %q", got, StateDisabled)
	}
	if _, err := g.Takeover(); !errors.Is(err, ErrStandbyDisabled) {
		t.Fatalf("Takeover() err = %v, want ErrStandbyDisabled", err)
	}
	if _, err := g.Release(); !errors.Is(err, ErrStandbyDisabled) {
		t.Fatalf("Release() err = %v, want ErrStandbyDisabled", err)
	}
}

func TestGuardManualTakeoverDefaultAndRecovery(t *testing.T) {
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	now := base
	var transitions [][2]State

	g := New(Options{
		Enabled:       true,
		PrimaryURL:    "http://primary.local:8080",
		PollInterval:  15 * time.Second,
		FailoverAfter: 60 * time.Second,
		RecoverAfter:  30 * time.Second,
		Now:           func() time.Time { return now },
		OnTransition: func(from, to State) {
			transitions = append(transitions, [2]State{from, to})
		},
	})

	// Must boot fail-closed in passive standby with manual mode by default.
	if !g.Held() || g.State() != StateStandby {
		t.Fatalf("initial state = %q held=%v, want standby/true", g.State(), g.Held())
	}
	if snap := g.Snapshot(); snap.TakeoverMode != TakeoverManual {
		t.Fatalf("default TakeoverMode = %q, want %q", snap.TakeoverMode, TakeoverManual)
	}

	// Refuses takeover before the first probe has landed.
	if _, err := g.Takeover(); !errors.Is(err, ErrPrimaryUnknown) || !g.Held() {
		t.Fatalf("Takeover before the first probe = %v held=%v, want ErrPrimaryUnknown/true", err, g.Held())
	}

	// Refuses takeover while primary is healthy.
	g.Observe(nil, now)
	if _, err := g.Takeover(); !errors.Is(err, ErrPrimaryHealthy) {
		t.Fatalf("Takeover while healthy = %v, want ErrPrimaryHealthy", err)
	}

	// Sustained outage for >= 60s enters StateReady, still holding actuation.
	probeErr := errors.New("connection refused")
	now = base.Add(15 * time.Second)
	g.Observe(probeErr, now)
	now = base.Add(75 * time.Second)
	if got := g.Observe(probeErr, now); got != StateReady || !g.Held() {
		t.Fatalf("after 60s outage in manual mode: state=%q held=%v, want ready/true", got, g.Held())
	}

	// Operator confirms takeover -> StateActive, actuation released.
	now = base.Add(80 * time.Second)
	snap, err := g.Takeover()
	if err != nil {
		t.Fatalf("Takeover() failed: %v", err)
	}
	if snap.State != StateActive || snap.ActuationHeld || snap.FailoverCount != 1 {
		t.Fatalf("unexpected active snapshot: %+v", snap)
	}

	// Operator can release manually -> StateStandby.
	now = base.Add(90 * time.Second)
	snap, err = g.Release()
	if err != nil {
		t.Fatalf("Release() failed: %v", err)
	}
	if snap.State != StateStandby || !snap.ActuationHeld {
		t.Fatalf("unexpected released snapshot: %+v", snap)
	}

	// Verify automatic recovery from StateReady when primary returns.
	now = base.Add(100 * time.Second)
	g.Observe(probeErr, now)
	now = base.Add(160 * time.Second)
	if got := g.Observe(probeErr, now); got != StateReady {
		t.Fatalf("state = %q, want ready", got)
	}
	now = base.Add(170 * time.Second)
	g.Observe(nil, now)
	now = base.Add(200 * time.Second)
	if got := g.Observe(nil, now); got != StateStandby || !g.Held() {
		t.Fatalf("recovery from ready failed: state=%q held=%v", got, g.Held())
	}

	if len(transitions) != 5 {
		t.Fatalf("unexpected transitions count %d: %+v", len(transitions), transitions)
	}
}

func TestGuardAutoFailoverAndRecovery(t *testing.T) {
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	now := base
	var transitions [][2]State

	g := New(Options{
		Enabled:       true,
		PrimaryURL:    "http://primary.local:8080",
		TakeoverMode:  TakeoverAuto,
		PollInterval:  15 * time.Second,
		FailoverAfter: 60 * time.Second,
		RecoverAfter:  30 * time.Second,
		Now:           func() time.Time { return now },
		OnTransition: func(from, to State) {
			transitions = append(transitions, [2]State{from, to})
		},
	})

	probeErr := errors.New("connection refused")
	// Transient outage shorter than FailoverAfter does not take over.
	now = base.Add(15 * time.Second)
	g.Observe(probeErr, now)
	now = base.Add(60 * time.Second) // 45s elapsed
	if got := g.Observe(probeErr, now); got != StateStandby || !g.Held() {
		t.Fatalf("transient outage triggered failover early: state=%q held=%v", got, g.Held())
	}

	// Single healthy probe resets outage timer.
	now = base.Add(75 * time.Second)
	g.Observe(nil, now)

	// Sustained outage >= 60s triggers automatic failover.
	now = base.Add(90 * time.Second)
	g.Observe(probeErr, now)
	now = base.Add(149 * time.Second)
	if got := g.Observe(probeErr, now); got != StateStandby || !g.Held() {
		t.Fatalf("59s outage triggered failover early: state=%q held=%v", got, g.Held())
	}
	now = base.Add(150 * time.Second)
	if got := g.Observe(probeErr, now); got != StateActive || g.Held() {
		t.Fatalf("60s outage did not trigger auto failover: state=%q held=%v", got, g.Held())
	}

	// Continuous healthy >= 30s returns to passive standby.
	now = base.Add(210 * time.Second)
	g.Observe(nil, now)
	now = base.Add(240 * time.Second)
	if got := g.Observe(nil, now); got != StateStandby || !g.Held() {
		t.Fatalf("30s healthy did not recover to standby: state=%q held=%v", got, g.Held())
	}

	if len(transitions) != 2 ||
		transitions[0] != [2]State{StateStandby, StateActive} ||
		transitions[1] != [2]State{StateActive, StateStandby} {
		t.Fatalf("unexpected transitions: %+v", transitions)
	}
}

func TestGuardSelfFencingBlocksTakeoverWhenOwnDevicesOffline(t *testing.T) {
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	now := base
	ownOK := false

	g := New(Options{
		Enabled:       true,
		PrimaryURL:    "http://primary.local:8080",
		TakeoverMode:  TakeoverAuto,
		FailoverAfter: 60 * time.Second,
		RecoverAfter:  30 * time.Second,
		OwnHealthy:    func() bool { return ownOK },
		Now:           func() time.Time { return now },
	})

	probeErr := errors.New("network unreachable")
	g.Observe(probeErr, now)
	now = base.Add(65 * time.Second)
	if got := g.Observe(probeErr, now); got != StateStandby || !g.Held() {
		t.Fatalf("standby took over despite OwnHealthy=false: state=%q held=%v", got, g.Held())
	}
	if snap := g.Snapshot(); snap.OwnHealthy || snap.TakeoverBlockedReason != "standby_devices_offline" {
		t.Fatalf("unexpected blocked snapshot: %+v", snap)
	}
	if _, err := g.Takeover(); !errors.Is(err, ErrStandbyUnhealthy) {
		t.Fatalf("manual Takeover with OwnHealthy=false = %v, want ErrStandbyUnhealthy", err)
	}

	// Once standby's own devices are reachable, failover proceeds.
	ownOK = true
	now = base.Add(80 * time.Second)
	if got := g.Observe(probeErr, now); got != StateActive || g.Held() {
		t.Fatalf("failover did not proceed after OwnHealthy=true: state=%q held=%v", got, g.Held())
	}
}

func TestAnyDriverLive(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name   string
		health map[string]telemetry.DriverHealth
		want   bool
	}{
		{"no drivers", nil, false},
		{"just booted", map[string]telemetry.DriverHealth{"a": {}}, false},
		{"offline", map[string]telemetry.DriverHealth{"a": {LastSuccess: &now, Status: telemetry.StatusOffline}}, false},
		{"faulted", map[string]telemetry.DriverHealth{"a": {LastSuccess: &now, DeviceFault: true}}, false},
		{"one of two", map[string]telemetry.DriverHealth{"a": {}, "b": {LastSuccess: &now}}, true},
	} {
		if got := AnyDriverLive(c.health, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHTTPProbe(t *testing.T) {
	t.Run("healthy primary", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/health" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","drivers_ok":3,"drivers_offline":0,"drivers_faulted":0}`))
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err != nil {
			t.Fatalf("expected healthy primary, got %v", err)
		}
	})

	t.Run("degraded primary with healthy drivers still counts as healthy", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"degraded","drivers_ok":2,"drivers_offline":1,"drivers_faulted":0}`))
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err != nil {
			t.Fatalf("expected partially degraded primary with drivers_ok>0 to count as healthy, got %v", err)
		}
	})

	t.Run("primary with zero healthy drivers fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"degraded","drivers_ok":0,"drivers_offline":3,"drivers_faulted":0}`))
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err == nil {
			t.Fatal("expected error when primary has zero healthy drivers")
		}
	})

	t.Run("peer in passive standby or ready is rejected", func(t *testing.T) {
		for _, st := range []State{StateStandby, StateReady} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok","drivers_ok":2,"standby":{"enabled":true,"state":"` + string(st) + `"}}`))
			}))
			probe := NewHTTPProbe(srv.URL, 2*time.Second)
			err := probe(context.Background())
			srv.Close()
			if err == nil {
				t.Fatalf("expected error when peer reports standby state %q", st)
			}
		}
	})

	t.Run("peer in active failover counts as healthy", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","drivers_ok":2,"standby":{"enabled":true,"state":"active"}}`))
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err != nil {
			t.Fatalf("expected active peer to count as healthy, got %v", err)
		}
	})

	t.Run("non-200 status fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err == nil {
			t.Fatal("expected error on HTTP 503")
		}
	})

	t.Run("invalid JSON fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`not-json`))
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err == nil {
			t.Fatal("expected error on invalid JSON")
		}
	})
}

func TestGuardRunCancelsCleanly(t *testing.T) {
	var calls atomic.Int32
	g := New(Options{
		Enabled:      true,
		PrimaryURL:   "http://primary.local:8080",
		PollInterval: 10 * time.Millisecond,
		Probe: func(ctx context.Context) error {
			calls.Add(1)
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		g.Run(ctx)
		close(done)
	}()

	time.Sleep(35 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Guard.Run did not stop after context cancellation")
	}
	if calls.Load() < 1 {
		t.Fatal("expected at least one probe call")
	}
}
