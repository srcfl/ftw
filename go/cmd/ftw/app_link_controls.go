package main

import (
	"context"
	"net/http"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/protocol"
)

// holdBlocksBoost reports whether a live battery hold stands in the way of a
// boost. The owner goes before an assistant, so a boost the owner asks for
// ends an assistant's hold instead. Caller must hold ctrlMu.
func holdBlocksBoost(ctrl *control.State, lease loadpoint.BatteryBoostLease, now time.Time) bool {
	hold, held := ctrl.GetBatteryManualHold(now)
	if held && apiauth.AgentSubject(hold.SetBy) && !apiauth.AgentSubject(lease.SetBy) {
		ctrl.ClearBatteryManualHold()
		return false
	}
	return held
}

// lateAPI reaches the batteries, the solar, the site's limits and the
// drivers' controls through the API server, once it exists
// (appproto.SiteControls). Until then it holds nothing and refuses.

var _ appproto.SiteControls = (*lateAPI)(nil)

func stillStarting() *appproto.ControlRefusal {
	return &appproto.ControlRefusal{Code: protocol.ErrUnavailable, Reason: "starting",
		Msg: "the box is still starting", Status: http.StatusServiceUnavailable}
}

func (l *lateAPI) Targets(op string) []appproto.ControlTarget {
	if srv := l.srv.Load(); srv != nil {
		return srv.Targets(op)
	}
	return nil
}

func (l *lateAPI) BatteryHold(now time.Time) (control.BatteryManualHold, bool) {
	if srv := l.srv.Load(); srv != nil {
		return srv.BatteryHold(now)
	}
	return control.BatteryManualHold{}, false
}

func (l *lateAPI) HoldBattery(h control.BatteryManualHold, now time.Time) error {
	if srv := l.srv.Load(); srv != nil {
		return srv.HoldBattery(h, now)
	}
	return stillStarting()
}

func (l *lateAPI) ClearBatteryHold(setBy string, now time.Time) error {
	if srv := l.srv.Load(); srv != nil {
		return srv.ClearBatteryHold(setBy, now)
	}
	return stillStarting()
}

func (l *lateAPI) SolarHold(now time.Time) (control.PVManualHold, bool) {
	if srv := l.srv.Load(); srv != nil {
		return srv.SolarHold(now)
	}
	return control.PVManualHold{}, false
}

func (l *lateAPI) HoldSolar(h control.PVManualHold, now time.Time) error {
	if srv := l.srv.Load(); srv != nil {
		return srv.HoldSolar(h, now)
	}
	return stillStarting()
}

func (l *lateAPI) ClearSolarHold(setBy string, now time.Time) error {
	if srv := l.srv.Load(); srv != nil {
		return srv.ClearSolarHold(setBy, now)
	}
	return stillStarting()
}

func (l *lateAPI) PrepareLimits(limits appproto.SiteLimits) (func(context.Context) error, error) {
	if srv := l.srv.Load(); srv != nil {
		return srv.PrepareLimits(limits)
	}
	return nil, stillStarting()
}

func (l *lateAPI) PrepareDriverControl(driver, control string, value any, hold time.Duration) (func(context.Context) error, error) {
	if srv := l.srv.Load(); srv != nil {
		return srv.PrepareDriverControl(driver, control, value, hold)
	}
	return nil, stillStarting()
}

func (l *lateAPI) PrepareDriverRelease(driver string) (func(context.Context) error, error) {
	if srv := l.srv.Load(); srv != nil {
		return srv.PrepareDriverRelease(driver)
	}
	return nil, stillStarting()
}

func (l *lateAPI) PrepareSelfTest(battery string) (func(context.Context) error, error) {
	if srv := l.srv.Load(); srv != nil {
		return srv.PrepareSelfTest(battery)
	}
	return nil, stillStarting()
}
