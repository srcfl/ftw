package main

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

	"github.com/srcfl/ftw/go/internal/api"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A standby box (site.standby_for) watches a primary box on the same network
// and writes to no device while it holds. It boots held, and nothing it does
// survives a restart, so a restart always holds again. The owner moves
// control to it (POST /api/standby, standby.set) once the primary has been
// down for standbyReadyAfter and this box reads its own devices and a fresh
// site meter. It holds again on the primary's first healthy answer, so both
// boxes can write for one poll at most. Manual only: an unreachable primary
// may still be controlling the home. docs/standby-failover.md.
const (
	standbyPoll         = 15 * time.Second
	standbyProbeTimeout = 5 * time.Second
	standbyReadyAfter   = 180 * time.Second
	// siteDispatchStandby closes dispatch while a standby holds.
	siteDispatchStandby = "standby_passive"
)

const (
	standbyHeld   = "standby"
	standbyReady  = "ready"
	standbyActive = "active"
)

type standbyGuard struct {
	primary string
	probe   func(ctx context.Context) error
	// ownReady says whether this box can control the home: a driver with a
	// reading since boot that still answers, and a fresh site meter.
	ownReady func() bool
	now      func() time.Time

	mu          sync.Mutex
	state       string
	probed      bool
	healthy     bool
	lastHealthy time.Time
	downSince   time.Time
}

func newStandbyGuard(primary string, ownReady func() bool) *standbyGuard {
	return &standbyGuard{
		primary:  primary,
		probe:    primaryHealthProbe(primary, standbyProbeTimeout),
		ownReady: ownReady,
		now:      time.Now,
		state:    standbyHeld,
	}
}

// Held reports whether this box must write to no device.
func (g *standbyGuard) Held() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state != standbyActive
}

// Observe folds one probe of the primary into the guard. nil is healthy.
func (g *standbyGuard) Observe(probeErr error) {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.probed = true
	if probeErr == nil {
		g.healthy, g.lastHealthy, g.downSince = true, now, time.Time{}
		if g.state != standbyHeld {
			slog.Warn("standby: the primary answers again, holding", "primary", g.primary, "was", g.state)
			g.state = standbyHeld
		}
		return
	}
	if g.healthy || g.downSince.IsZero() {
		g.downSince = now
		slog.Warn("standby: the primary does not answer as healthy", "primary", g.primary, "err", probeErr)
	}
	g.healthy = false
	if g.state == standbyHeld && now.Sub(g.downSince) >= standbyReadyAfter {
		g.state = standbyReady
		slog.Warn("standby: the primary has been down for 3 minutes; the owner can move control here", "primary", g.primary)
	}
}

// Set moves control to this box or holds it again.
func (g *standbyGuard) Set(active bool) (api.StandbyStatus, error) {
	if !active {
		g.mu.Lock()
		if g.state == standbyActive {
			slog.Warn("standby: holding again on the owner's word", "primary", g.primary)
		}
		if g.state != standbyReady {
			g.state = standbyHeld
		}
		g.mu.Unlock()
		return g.Status(), nil
	}
	// Read this box's own devices before the lock: telemetry has its own.
	ready := g.ownReady != nil && g.ownReady()
	now := g.now()
	g.mu.Lock()
	refusal := g.takeoverRefusalLocked(now, ready)
	if refusal == nil && g.state != standbyActive {
		g.state = standbyActive
		slog.Warn("standby: the owner moved control of the home to this box", "primary", g.primary)
	}
	g.mu.Unlock()
	if refusal != nil {
		return g.Status(), refusal
	}
	return g.Status(), nil
}

func (g *standbyGuard) takeoverRefusalLocked(now time.Time, ownReady bool) *api.StandbyRefusal {
	switch {
	case g.state == standbyActive:
		return nil
	case g.probed && g.healthy:
		return &api.StandbyRefusal{Reason: "primary_healthy",
			Message: "The primary box answers and controls the home. Two boxes must not control the same devices. Find out why it is wrong, or stop it, first."}
	case !g.probed || now.Sub(g.downSince) < standbyReadyAfter:
		return &api.StandbyRefusal{Reason: "primary_unknown",
			Message: "The primary has not yet been down for 3 minutes. Wait and ask again; it may only be restarting."}
	case !ownReady:
		return &api.StandbyRefusal{Reason: "standby_devices_offline",
			Message: "This box does not read its own devices or a fresh site meter. Check its connections in setup before it takes over."}
	}
	return nil
}

// Status is the standby block on /api/health.
func (g *standbyGuard) Status() api.StandbyStatus {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	st := api.StandbyStatus{State: g.state}
	switch {
	case g.state == standbyActive:
		st.Reason = "taken_over"
	case !g.probed:
		st.Reason = "primary_unknown"
	case g.healthy:
		st.Reason = "primary_healthy"
	default:
		st.Reason = "primary_down"
	}
	if !g.lastHealthy.IsZero() {
		ago := int64(now.Sub(g.lastHealthy) / time.Second)
		st.PrimarySeenAgoS = &ago
	}
	return st
}

// Run probes the primary every standbyPoll until ctx ends.
func (g *standbyGuard) Run(ctx context.Context) {
	t := time.NewTicker(standbyPoll)
	defer t.Stop()
	for {
		pctx, cancel := context.WithTimeout(ctx, standbyProbeTimeout)
		err := g.probe(pctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		g.Observe(err)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// primaryHealthProbe reads GET <primary>/api/health. The primary is healthy
// when it answers 200 with at least one driver ok and is not itself a
// standby that holds: two standbys never count each other as a primary.
func primaryHealthProbe(primary string, timeout time.Duration) func(ctx context.Context) error {
	target := strings.TrimRight(primary, "/") + "/api/health"
	client := &http.Client{Timeout: timeout}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("primary health answered HTTP %d", resp.StatusCode)
		}
		var health struct {
			Status    string             `json:"status"`
			DriversOK int                `json:"drivers_ok"`
			Standby   *api.StandbyStatus `json:"standby"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health); err != nil {
			return fmt.Errorf("primary health unreadable: %w", err)
		}
		if health.Status == "starting" {
			return fmt.Errorf("primary is starting")
		}
		if health.Standby != nil && health.Standby.State != standbyActive {
			return fmt.Errorf("the box at %s is itself a standby that holds", primary)
		}
		if health.DriversOK == 0 {
			return fmt.Errorf("primary reads none of its devices")
		}
		return nil
	}
}

// standbyOwnDevicesLive reports whether at least one driver has delivered a reading
// since boot and still answers. A record is ok before its driver has said
// anything, so a box that has just booted is not yet ready.
func standbyOwnDevicesLive(health map[string]telemetry.DriverHealth, now time.Time) bool {
	for _, h := range health {
		if h.LastSuccess != nil && !h.DeviceFault && h.ShownStatus(now) == telemetry.StatusOk {
			return true
		}
	}
	return false
}
