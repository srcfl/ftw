package standby

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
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
	if snap := g.Snapshot(); snap.Enabled || snap.ActuationHeld || snap.State != StateDisabled {
		t.Fatalf("unexpected disabled snapshot: %+v", snap)
	}
}

func TestGuardFailoverAndRecovery(t *testing.T) {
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

	// Must boot fail-closed in passive standby.
	if !g.Held() || g.State() != StateStandby {
		t.Fatalf("initial state = %q held=%v, want standby/true", g.State(), g.Held())
	}

	// Healthy probe keeps standby.
	if got := g.Observe(nil, now); got != StateStandby || !g.Held() {
		t.Fatalf("after healthy probe: state=%q held=%v", got, g.Held())
	}

	// Transient outage shorter than FailoverAfter does not take over.
	probeErr := errors.New("connection refused")
	now = base.Add(15 * time.Second)
	g.Observe(probeErr, now)
	now = base.Add(60 * time.Second) // 45s elapsed since first failure
	if got := g.Observe(probeErr, now); got != StateStandby || !g.Held() {
		t.Fatalf("transient outage triggered failover early: state=%q held=%v", got, g.Held())
	}

	// Single healthy probe resets outage timer.
	now = base.Add(75 * time.Second)
	g.Observe(nil, now)

	// Sustained outage for >= 60s triggers failover.
	now = base.Add(90 * time.Second)
	g.Observe(probeErr, now)
	now = base.Add(149 * time.Second) // 59s elapsed
	if got := g.Observe(probeErr, now); got != StateStandby || !g.Held() {
		t.Fatalf("59s outage triggered failover early: state=%q held=%v", got, g.Held())
	}
	now = base.Add(150 * time.Second) // 60s elapsed
	if got := g.Observe(probeErr, now); got != StateActive || g.Held() {
		t.Fatalf("60s outage did not trigger failover: state=%q held=%v", got, g.Held())
	}
	snap := g.Snapshot()
	if snap.FailoverCount != 1 || snap.ActuationHeld || snap.PrimaryHealthy {
		t.Fatalf("unexpected active snapshot: %+v", snap)
	}

	// Brief primary blip shorter than RecoverAfter stays active.
	now = base.Add(165 * time.Second)
	g.Observe(nil, now)
	now = base.Add(180 * time.Second) // 15s healthy
	if got := g.Observe(nil, now); got != StateActive || g.Held() {
		t.Fatalf("15s healthy returned to standby early: state=%q held=%v", got, g.Held())
	}
	// Another failure resets recovery timer.
	now = base.Add(195 * time.Second)
	g.Observe(probeErr, now)

	// Continuous healthy for >= 30s returns to passive standby.
	now = base.Add(210 * time.Second)
	g.Observe(nil, now)
	now = base.Add(240 * time.Second) // 30s healthy
	if got := g.Observe(nil, now); got != StateStandby || !g.Held() {
		t.Fatalf("30s healthy did not recover to standby: state=%q held=%v", got, g.Held())
	}

	if len(transitions) != 2 ||
		transitions[0] != [2]State{StateStandby, StateActive} ||
		transitions[1] != [2]State{StateActive, StateStandby} {
		t.Fatalf("unexpected transitions: %+v", transitions)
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
			_, _ = w.Write([]byte(`{"status":"ok","drivers_ok":3}`))
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err != nil {
			t.Fatalf("expected healthy primary, got %v", err)
		}
	})

	t.Run("peer in passive standby is rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","standby":{"enabled":true,"state":"standby"}}`))
		}))
		defer srv.Close()

		probe := NewHTTPProbe(srv.URL, 2*time.Second)
		if err := probe(context.Background()); err == nil {
			t.Fatal("expected error when peer reports passive standby")
		}
	})

	t.Run("peer in active failover counts as healthy", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","standby":{"enabled":true,"state":"active"}}`))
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
