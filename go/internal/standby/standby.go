// Package standby implements passive standby failover for a secondary FTW box.
//
// A standby box boots fail-closed (StateStandby, Held() == true), so it observes
// telemetry and remains reachable over HTTP/app without sending any device
// writes or autonomous-default commands while the primary box is healthy.
//
// When the primary's /api/health endpoint has been continuously unreachable (or
// has lost all healthy drivers) for FailoverAfter, and this standby box passes
// its own local device health fence (OwnHealthy), the guard either:
//   - transitions to StateReady (default "manual" mode, actuation still held)
//     until the operator confirms takeover via Takeover(), or
//   - transitions directly to StateActive ("auto" mode, Held() == false).
//
// Once the primary is healthy again continuously for RecoverAfter, the guard
// returns to StateStandby and re-engages the actuation hold in both modes.
package standby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// State describes the current role of a standby guard.
type State string

const (
	StateDisabled State = "disabled"
	StateStandby  State = "standby"
	StateReady    State = "ready"
	StateActive   State = "active"
)

const (
	TakeoverManual = "manual"
	TakeoverAuto   = "auto"
)

var (
	ErrStandbyDisabled  = errors.New("standby mode is not enabled")
	ErrPrimaryHealthy   = errors.New("primary box is healthy; refusing takeover")
	ErrPrimaryUnknown   = errors.New("primary box has not been checked yet; try again in a few seconds")
	ErrStandbyUnhealthy = errors.New("standby box has no healthy local drivers; refusing takeover")
)

// ProbeFunc checks whether the primary FTW box is currently healthy.
// Returning nil means the primary is up and authoritative.
type ProbeFunc func(ctx context.Context) error

// Options configures a standby Guard.
type Options struct {
	Enabled       bool
	PrimaryURL    string
	TakeoverMode  string
	PollInterval  time.Duration
	FailoverAfter time.Duration
	RecoverAfter  time.Duration
	ProbeTimeout  time.Duration
	Probe         ProbeFunc
	OwnHealthy    func() bool
	Now           func() time.Time
	OnTransition  func(from, to State)
	Logger        *slog.Logger
}

// Status is the JSON-serializable snapshot surfaced on /api/health.
type Status struct {
	Enabled               bool   `json:"enabled"`
	State                 State  `json:"state"`
	TakeoverMode          string `json:"takeover_mode,omitempty"`
	ActuationHeld         bool   `json:"actuation_held"`
	PrimaryURL            string `json:"primary_url,omitempty"`
	PrimaryHealthy        bool   `json:"primary_healthy"`
	OwnHealthy            bool   `json:"own_healthy"`
	TakeoverBlockedReason string `json:"takeover_blocked_reason,omitempty"`
	LastProbeAtMs         int64  `json:"last_probe_at_ms,omitempty"`
	LastPrimarySeenMs     int64  `json:"last_primary_seen_ms,omitempty"`
	StateChangedAtMs      int64  `json:"state_changed_at_ms,omitempty"`
	LastError             string `json:"last_error,omitempty"`
	FailoverCount         int    `json:"failover_count"`
	FailoverAfterS        int    `json:"failover_after_s,omitempty"`
	RecoverAfterS         int    `json:"recover_after_s,omitempty"`
}

// Guard tracks primary box reachability and controls whether actuation is held.
type Guard struct {
	opts Options

	mu                    sync.RWMutex
	state                 State
	primaryHealthy        bool
	ownHealthy            bool
	takeoverBlockedReason string
	lastProbeAt           time.Time
	lastPrimarySeen       time.Time
	unhealthySince        time.Time
	healthySince          time.Time
	stateChangedAt        time.Time
	lastErr               string
	failoverCount         int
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
	mode := strings.ToLower(strings.TrimSpace(opts.TakeoverMode))
	if mode != TakeoverAuto {
		mode = TakeoverManual
	}
	opts.TakeoverMode = mode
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
		ownHealthy:     true,
		stateChangedAt: opts.Now(),
	}
}

// Enabled reports whether standby failover mode is active.
func (g *Guard) Enabled() bool {
	return g != nil && g.opts.Enabled
}

// Held reports whether device actuation must be blocked because this box is in
// passive standby (StateStandby or StateReady). Returns false when standby mode
// is disabled or when failover is active (StateActive).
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
		Enabled:               true,
		State:                 g.state,
		TakeoverMode:          g.opts.TakeoverMode,
		ActuationHeld:         g.state != StateActive,
		PrimaryURL:            g.opts.PrimaryURL,
		PrimaryHealthy:        g.primaryHealthy,
		OwnHealthy:            g.ownHealthy,
		TakeoverBlockedReason: g.takeoverBlockedReason,
		LastError:             g.lastErr,
		FailoverCount:         g.failoverCount,
		FailoverAfterS:        int(g.opts.FailoverAfter / time.Second),
		RecoverAfterS:         int(g.opts.RecoverAfter / time.Second),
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

func (g *Guard) checkOwnHealthy() bool {
	if g.opts.OwnHealthy == nil {
		return true
	}
	return g.opts.OwnHealthy()
}

// Takeover explicitly activates actuation from StateReady (or StateStandby
// while the primary is unhealthy), provided the standby box passes its own
// local health fence.
func (g *Guard) Takeover() (Status, error) {
	if g == nil || !g.opts.Enabled {
		return Status{State: StateDisabled}, ErrStandbyDisabled
	}
	ownOK := g.checkOwnHealthy()
	now := g.opts.Now()

	var transitioned bool
	var fromState State

	g.mu.Lock()
	g.ownHealthy = ownOK
	if g.state == StateActive {
		g.mu.Unlock()
		return g.Snapshot(), nil
	}
	if g.primaryHealthy {
		g.mu.Unlock()
		return g.Snapshot(), ErrPrimaryHealthy
	}
	// Before the first probe has landed, nothing says the primary is down.
	if g.lastProbeAt.IsZero() {
		g.mu.Unlock()
		return g.Snapshot(), ErrPrimaryUnknown
	}
	if !ownOK {
		g.takeoverBlockedReason = "standby_devices_offline"
		g.mu.Unlock()
		return g.Snapshot(), ErrStandbyUnhealthy
	}
	fromState = g.state
	g.state = StateActive
	g.stateChangedAt = now
	g.unhealthySince = time.Time{}
	g.takeoverBlockedReason = ""
	g.failoverCount++
	transitioned = true
	g.mu.Unlock()

	if transitioned {
		g.opts.Logger.Warn("standby takeover confirmed by operator, taking over site control",
			"primary_url", g.opts.PrimaryURL)
		if g.opts.OnTransition != nil {
			g.opts.OnTransition(fromState, StateActive)
		}
	}
	return g.Snapshot(), nil
}

// Release manually returns an active or ready standby box to passive standby.
func (g *Guard) Release() (Status, error) {
	if g == nil || !g.opts.Enabled {
		return Status{State: StateDisabled}, ErrStandbyDisabled
	}
	now := g.opts.Now()
	var transitioned bool
	var fromState State

	g.mu.Lock()
	if g.state != StateStandby {
		fromState = g.state
		g.state = StateStandby
		g.stateChangedAt = now
		g.healthySince = time.Time{}
		g.unhealthySince = time.Time{}
		transitioned = true
	}
	g.mu.Unlock()

	if transitioned {
		g.opts.Logger.Info("standby released by operator, returning to passive standby",
			"primary_url", g.opts.PrimaryURL)
		if g.opts.OnTransition != nil {
			g.opts.OnTransition(fromState, StateStandby)
		}
	}
	return g.Snapshot(), nil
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
	ownOK := g.checkOwnHealthy()

	var transitioned bool
	var fromState, toState State

	g.mu.Lock()
	g.lastProbeAt = now
	g.ownHealthy = ownOK
	if probeErr == nil {
		g.primaryHealthy = true
		g.lastPrimarySeen = now
		g.lastErr = ""
		g.unhealthySince = time.Time{}
		g.takeoverBlockedReason = ""

		if g.state == StateActive || g.state == StateReady {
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
				if !ownOK {
					g.takeoverBlockedReason = "standby_devices_offline"
				} else {
					g.takeoverBlockedReason = ""
					fromState = g.state
					if g.opts.TakeoverMode == TakeoverAuto {
						g.state = StateActive
						g.failoverCount++
					} else {
						g.state = StateReady
					}
					toState = g.state
					g.stateChangedAt = now
					g.unhealthySince = time.Time{}
					transitioned = true
				}
			}
		} else if g.state == StateReady && !ownOK {
			g.takeoverBlockedReason = "standby_devices_offline"
		} else if ownOK {
			g.takeoverBlockedReason = ""
		}
	}
	cur := g.state
	g.mu.Unlock()

	if transitioned {
		switch toState {
		case StateActive:
			g.opts.Logger.Warn("standby failover: primary unreachable, taking over site control",
				"primary_url", g.opts.PrimaryURL,
				"failover_after", g.opts.FailoverAfter.String(),
				"last_err", probeErr)
		case StateReady:
			g.opts.Logger.Warn("standby failover ready: primary unreachable, awaiting manual takeover confirmation",
				"primary_url", g.opts.PrimaryURL,
				"failover_after", g.opts.FailoverAfter.String(),
				"last_err", probeErr)
		case StateStandby:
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

// AnyDriverLive reports whether at least one driver has delivered a reading
// and still answers. A record starts out as StatusOk before the driver has
// said anything, so a box without drivers, or one that has just booted, is
// not yet able to control the site.
func AnyDriverLive(health map[string]telemetry.DriverHealth, now time.Time) bool {
	for _, h := range health {
		if h.LastSuccess != nil && !h.DeviceFault && h.ShownStatus(now) == telemetry.StatusOk {
			return true
		}
	}
	return false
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
	Status          string `json:"status"`
	DriversOK       int    `json:"drivers_ok"`
	DriversDegraded int    `json:"drivers_degraded"`
	DriversOffline  int    `json:"drivers_offline"`
	DriversFaulted  int    `json:"drivers_faulted"`
	Standby         *struct {
		State State `json:"state"`
	} `json:"standby,omitempty"`
}

// NewHTTPProbe returns a ProbeFunc that checks GET <primaryURL>/api/health.
// A peer is considered healthy when it returns HTTP 200 JSON, is not itself in
// passive standby (standby/ready), and has not lost all of its drivers.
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
		if parsed.Standby != nil && (parsed.Standby.State == StateStandby || parsed.Standby.State == StateReady) {
			return fmt.Errorf("peer at %s is itself in passive standby (%s)", base, parsed.Standby.State)
		}
		if parsed.DriversOK == 0 && (parsed.DriversOffline > 0 || parsed.DriversFaulted > 0) {
			return fmt.Errorf("primary has no healthy drivers (offline=%d, faulted=%d)", parsed.DriversOffline, parsed.DriversFaulted)
		}
		return nil
	}
}
