package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/cloudlink"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/fleetping"
	"github.com/srcfl/ftw/go/internal/localzone"
	"github.com/srcfl/ftw/go/internal/research"
	"github.com/srcfl/ftw/go/internal/state"
)

// Research sharing, wired to the box. What an episode holds and when it goes
// is decided in go/internal/research; this file gives it the stores, the
// site's shape from config and the partner rule. Nothing goes until the
// owner turns it on in Settings.
func startResearch(ctx context.Context, cfg *config.Config, cfgMu *sync.RWMutex, st *state.Store, version string) *research.Sharer {
	if st == nil {
		return nil
	}
	sharer, err := research.New(research.Options{
		KV:     st,
		Source: st,
		Zone: func() string {
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			if cfg.Price == nil {
				return ""
			}
			return cfg.Price.Zone
		},
		Location: func() *time.Location {
			loc, err := time.LoadLocation(localzone.Name())
			if err != nil {
				return nil
			}
			return loc
		},
		Site:        func() research.SiteShape { return researchSiteShape(cfg, cfgMu) },
		CoreVersion: version,
		ClockSynced: cloudlink.ClockSynced,
		Allowed: func() bool {
			cfgMu.RLock()
			defer cfgMu.RUnlock()
			return cfg.Nova == nil || !cfg.Nova.Enabled
		},
	})
	if err != nil {
		slog.Warn("research sharing unavailable", "err", err)
		return nil
	}
	go sharer.Run(ctx)
	return sharer
}

// researchSiteShape reads the site from config. Battery values here are a
// fallback: an episode prefers the ones the planner used at its start.
func researchSiteShape(cfg *config.Config, cfgMu *sync.RWMutex) research.SiteShape {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	sh := research.SiteShape{
		FuseW:        cfg.Fuse.MaxPowerW(),
		MaxExportW:   cfg.Site.MaxExportW,
		HasEVCharger: len(cfg.Loadpoints) > 0 || cfg.EVCharger != nil,
		Drivers:      fleetping.FactsFromConfig(cfg, "", nil, time.Time{}).Drivers,
	}
	loadpointDrivers := make(map[string]bool, len(cfg.Loadpoints))
	for _, lp := range cfg.Loadpoints {
		loadpointDrivers[lp.DriverName] = true
	}
	for _, d := range cfg.Drivers {
		if d.Disabled || loadpointDrivers[d.Name] {
			continue
		}
		sh.BatteryWh += d.BatteryCapacityWh
		sh.MaxChargeW += d.MaxChargeW
		sh.MaxDischargeW += d.MaxDischargeW
	}
	if p := cfg.Planner; p != nil {
		if p.SoCMin != nil {
			sh.SoCMin = *p.SoCMin
		}
		sh.SoCMax = p.SoCMax
		sh.ChargeEff, sh.DischargeEff = p.ChargeEfficiency, p.DischargeEfficiency
	}
	if p := cfg.Price; p != nil {
		sh.DemandPerKW, sh.DemandTopN, sh.DemandNight = p.DemandPricePerKW, p.DemandTopN, p.DemandNightWeight
	}
	if w := cfg.Weather; w != nil {
		sh.HasPV = w.PVRatedW > 0 || len(w.PVArrays) > 0
		sh.HasLocation = w.Latitude != 0 || w.Longitude != 0
		sh.Latitude, sh.Longitude = w.Latitude, w.Longitude
	}
	return sh
}
