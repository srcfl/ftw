package loadpoint

import "math"

// A start/stop charger that balances its own load (Config.FuseStartW) keeps
// its whole step as its order: the plan, the solar rule and the driver need
// that. The main fuse counts only FuseStartW of it, the least it draws while
// it charges: the charger lowers the rest itself when the house uses more.
// So it starts where FuseStartW fits, and any cut of FuseStartW stops it.
// The site meter still measures everything it draws.
//
// The charger does not know the hour's import limit. While one is set, the
// whole step counts, as for any other start/stop charger: the limit is
// nearly always under the fuse, and it must hold all the charger can draw.

// SetImportLimited wires the read that tells whether an import limit is set.
// Each tick reads it once, before any charger's order.
func (c *Controller) SetImportLimited(f func() bool) {
	if c != nil {
		c.importLimited = f
	}
}

func (m *Manager) setImportLimited(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.importLimited = on
}

// fuseStartW is lp's FuseStartW as the fuse counts it now. Caller holds mu.
func (m *Manager) fuseStartW(lp *loadpointRuntime) float64 {
	if m.importLimited {
		return 0
	}
	return lp.FuseStartW
}

// FuseOfferW is the part of the last order the fuse limit counts.
func (st State) FuseOfferW() float64 {
	return fuseOfferW(st.CommandedW, st.FuseStartW)
}

func fuseOfferW(w, startW float64) float64 {
	if startW > 0 {
		return math.Min(w, startW)
	}
	return w
}

// fuseShare is cfg and an order of wantW as the fuse budget counts them.
func fuseShare(cfg Config, wantW float64) (Config, float64) {
	if cfg.FuseStartW > 0 {
		cfg.MinChargeW, cfg.MaxChargeW, cfg.AllowedStepsW = cfg.FuseStartW, cfg.FuseStartW, nil
		wantW = fuseOfferW(wantW, cfg.FuseStartW)
	}
	return cfg, wantW
}

// FuseOffers is states with each order as the fuse limit counts it.
func FuseOffers(states []State) []State {
	out := append([]State(nil), states...)
	for i := range out {
		out[i].CommandedW = out[i].FuseOfferW()
	}
	return out
}
