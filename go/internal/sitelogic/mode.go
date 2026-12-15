package sitelogic

// Mode is the operating mode of the control loop.
type Mode string

const (
	ModeIdle            Mode = "idle"
	ModeSelfConsumption Mode = "self_consumption"
	ModePeakShaving     Mode = "peak_shaving"
	ModeCharge          Mode = "charge"

	// Planner modes read the current plan slot. A stale planner_self plan
	// holds the batteries at 0 W, so a missing plan cannot absorb PV in a
	// high-price export window. The other planner modes fall back to
	// self_consumption. planner_self and planner_cheap do not export.
	// planner_cheap and planner_passive_arbitrage may charge from the grid.
	// planner_arbitrage may also export, within SoC and power limits.
	ModePlannerSelf             Mode = "planner_self"
	ModePlannerCheap            Mode = "planner_cheap"
	ModePlannerPassiveArbitrage Mode = "planner_passive_arbitrage"
	ModePlannerArbitrage        Mode = "planner_arbitrage"
)

// AllModes is the operator list. The API and Home Assistant both read it.
func AllModes() []Mode {
	return []Mode{
		ModeIdle, ModeSelfConsumption, ModePeakShaving,
		ModeCharge,
		ModePlannerSelf, ModePlannerCheap,
		ModePlannerPassiveArbitrage, ModePlannerArbitrage,
	}
}

// IsValidMode reports whether s names a known Mode.
func IsValidMode(m Mode) bool {
	for _, valid := range AllModes() {
		if m == valid {
			return true
		}
	}
	return false
}

// IsPlannerMode reports whether the mode is one of the planner modes.
func (m Mode) IsPlannerMode() bool {
	return m == ModePlannerSelf ||
		m == ModePlannerCheap ||
		m == ModePlannerPassiveArbitrage ||
		m == ModePlannerArbitrage
}

// BatteryMayNotExport reports the planner modes whose battery never sells
// to the grid. Only planner_arbitrage may.
func (m Mode) BatteryMayNotExport() bool {
	return m == ModePlannerSelf ||
		m == ModePlannerCheap ||
		m == ModePlannerPassiveArbitrage
}
