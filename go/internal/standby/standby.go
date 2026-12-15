// Package standby implements passive standby failover for a secondary FTW box.
//
// A standby box boots fail-closed (StateStandby, Held() == true), so it observes
// telemetry and remains reachable over HTTP/app without sending any device
// writes or autonomous-default commands while the primary box is healthy.
//
// When the primary's /api/health endpoint has been continuously unreachable for
// FailoverAfter, the guard transitions to StateActive (Held() == false) and
// releases actuation so the standby box can run the site. Once the primary is
// healthy again for RecoverAfter, the guard returns to StateStandby and
// re-engages the actuation hold.
package standby

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// State describes the current role of a standby guard.
type State string

const (
	StateDisabled State = "disabled"
	StateStandby  State = "standby"
	StateActive   State = "active"
)

// ProbeFunc checks whether the primary FTW box is currently healthy.
// Returning nil means the primary is up and authoritative.
type ProbeFunc func(ctx context.Context) error

// Options configures a standby Guard.
type Options struct {
	Enabled       bool
	PrimaryURL    string
	PollInterval  time.Duration
	FailoverAfter time.Duration
	RecoverAfter  time.Duration
	ProbeTimeout  time.Duration
	Probe         ProbeFunc
	Now           func() time.Time
	OnTransition  func(from, to State)
	Logger        *slog.Logger
}

// Status is the JSON-serializable snapshot surfaced on /api/health.
type Status struct {
	Enabled            bool   `json:"enabled"`
	State              State  `json:"state"`
	ActuationHeld      bool   `json:"actuation_held"`
	PrimaryURL         string `json:"primary_url,omitempty"`
	PrimaryHealthy     bool   `json:"primary_healthy"`
	LastProbeAtMs      int64  `json:"last_probe_at_ms,omitempty"`
	LastPrimarySeenMs  int64  `json:"last_primary_seen_ms,omitempty"`
	StateChangedAtMs   int64  `json:"state_changed_at_ms,omitempty"`
	LastError          string `json:"last_error,omitempty"`
	FailoverCount      int    `json:"failover_count"`
	FailoverAfterS     int    `json:"failover_after_s,omitempty"`
	RecoverAfterS      int    `json:"recover_after_s,omitempty"`
}

// Guard tracks primary box reachability and controls whether actuation is held.
type Guard struct {
	opts Options

	mu              sync.RWMutex
	state           State
	primaryHealthy  bool
	lastProbeAt     time.Time
	lastPrimarySeen time.Time
	unhealthySince  time.Time
	healthySince    time.Time
	stateChangedAt  time.Time
	lastErr         string
	failoverCount   int
}

// New constructs a Guard. When opts.Enabled is true, the guard starts in
// StateStandby (fail-closed, Held() == true).
func New(opts Options) *Guard {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 15 * time.Second
	}
	if opts.FailoverAfter <= 0 {
		opts.FailoverAfter = 180 * time.Second
	}
	if opts.RecoverAfter <= 0 {
		opts.RecoverAfter = 30 * time.Second
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = 5 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Probe == nil && opts.Enabled {
		opts.Probe = NewHTTPProbe(opts.PrimaryURL, opts.ProbeTimeout)
	}
	initial := StateDisabled
	if opts.Enabled {
		initial = StateStandby
	}
	return &Guard{
		opts:           opts,
		state:          initial,
		stateChangedAt: opts.Now(),
	}
}

// Enabled reports whether standby failover mode is active.
func (g *Guard) Enabled() bool {
	return g != nil && g.opts.Enabled
}

// Held reports whether device actuation must be blocked because this box is in
// passive standby. Returns false when standby mode is disabled or when failover
// is active.
func (g *Guard) Held() bool {
	if g == nil || !g.opts.Enabled {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.state != StateActive
}

// State returns the current guard state.
func (g *Guard) State() State {
	if g == nil || !g.opts.Enabled {
		return StateDisabled
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.state
}

// Snapshot returns a thread-safe Status suitable for /api/health.
func (g *Guard) Snapshot() Status {
	if g == nil || !g.opts.Enabled {
		return Status{
			Enabled:       false,
			State:         StateDisabled,
			ActuationHeld: false,
		}
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	st := Status{
		Enabled:        true,
		State:          g.state,
		ActuationHeld:  g.state != StateActive,
		PrimaryURL:     g.opts.PrimaryURL,
		PrimaryHealthy: g.primaryHealthy,
		LastError:      g.lastErr,
		FailoverCount:  g.failoverCount,
		FailoverAfterS: int(g.opts.FailoverAfter / time.Second),
		RecoverAfterS:  int(g.opts.RecoverAfter / time.Second),
	}
	if !g.lastProbeAt.IsZero() {
		st.LastProbeAtMs = g.lastProbeAt.UnixMilli()
	}
	if !g.lastPrimarySeen.IsZero() {
		st.LastPrimarySeenMs = g.lastPrimarySeen.UnixMilli()
	}
	if !g.stateChangedAt.IsZero() {
		st.StateChangedAtMs = g.stateChangedAt.UnixMilli()
	}
	return st
}

// Step runs a single probe and updates the state machine.
func (g *Guard) Step(ctx context.Context) State {
	if g == nil || !g.opts.Enabled {
		return StateDisabled
	}
	probeCtx, cancel := context.WithTimeout(ctx, g.opts.ProbeTimeout)
	err := g.opts.Probe(probeCtx)
	cancel()
	return g.Observe(err, g.opts.Now())
}

// Observe feeds a probe result (nil = healthy) at timestamp now into the state
// machine and returns the resulting state.
func (g *Guard) Observe(probeErr error, now time.Time) State {
	if g == nil || !g.opts.Enabled {
		return StateDisabled
	}
	var transitioned bool
	var fromState, toState State

	g.mu.Lock()
	g.lastProbeAt = now
	if probeErr == nil {
		g.primaryHealthy = true
		g.lastPrimarySeen = now
		g.lastErr = ""
		g.unhealthySince = time.Time{}

		if g.state == StateActive {
			if g.healthySince.IsZero() {
				g.healthySince = now
			}
			if now.Sub(g.healthySince) >= g.opts.RecoverAfter {
				fromState = g.state
				g.state = StateStandby
				toState = g.state
				g.stateChangedAt = now
				g.healthySince = time.Time{}
				transitioned = true
			}
		}
	} else {
		g.primaryHealthy = false
		g.lastErr = probeErr.Error()
		g.healthySince = time.Time{}

		if g.state == StateStandby {
			if g.unhealthySince.IsZero() {
				g.unhealthySince = now
			}
			if now.Sub(g.unhealthySince) >= g.opts.FailoverAfter {
				fromState = g.state
				g.state = StateActive
				toState = g.state
				g.stateChangedAt = now
				g.unhealthySince = time.Time{}
				g.failoverCount++
				transitioned = true
			}
		}
	}
	cur := g.state
	g.mu.Unlock()

	if transitioned {
		if toState == StateActive {
			g.opts.Logger.Warn("standby failover: primary unreachable, taking over site control",
				"primary_url", g.opts.PrimaryURL,
				"failover_after", g.opts.FailoverAfter.String(),
				"last_err", probeErr)
		} else {
			g.opts.Logger.Info("standby recovery: primary healthy again, returning to passive standby",
				"primary_url", g.opts.PrimaryURL,
				"recover_after", g.opts.RecoverAfter.String())
		}
		if g.opts.OnTransition != nil {
			g.opts.OnTransition(fromState, toState)
		}
	}
	return cur
}

// Run polls the primary on PollInterval until ctx is canceled.
func (g *Guard) Run(ctx context.Context) {
	if g == nil || !g.opts.Enabled {
		return
	}
	g.Step(ctx)
	ticker := time.NewTicker(g.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			g.Step(ctx)
		}
	}
}

type peerHealthResponse struct {
	Status  string `json:"status"`
	Standby *struct {
		State State `json:"state"`
	} `json:"standby,omitempty"`
}

// NewHTTPProbe returns a ProbeFunc that checks GET <primaryURL>/api/health.
// A peer that responds HTTP 200 and is not itself in passive standby counts as
// healthy.
func NewHTTPProbe(primaryURL string, timeout time.Duration) ProbeFunc {
	base := strings.TrimRight(strings.TrimSpace(primaryURL), "/")
	target := base + "/api/health"
	client := &http.Client{Timeout: timeout}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return fmt.Errorf("build probe request: %w", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("primary health returned HTTP %d", resp.StatusCode)
		}
		var parsed peerHealthResponse
		if err := json.Unmarshal(body, &parsed); err != nil {
			return fmt.Errorf("primary health invalid JSON: %w", err)
		}
		if parsed.Standby != nil && parsed.Standby.State == StateStandby {
			return fmt.Errorf("peer at %s is itself in passive standby", base)
		}
		return nil
	}
}
