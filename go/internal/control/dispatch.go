package control

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/socfloor"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/internal/units"
)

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

// PlannerMPCMode maps a planner mode to the mpc strategy. ok is false
// for every other mode, so a caller cannot push an empty mpc.Mode.
func PlannerMPCMode(m Mode) (mpc.Mode, bool) {
	switch m {
	case ModePlannerSelf:
		return mpc.ModeSelfConsumption, true
	case ModePlannerCheap:
		return mpc.ModeCheapCharge, true
	case ModePlannerPassiveArbitrage:
		return mpc.ModePassiveArbitrage, true
	case ModePlannerArbitrage:
		return mpc.ModeArbitrage, true
	}
	return "", false
}

// IsPlannerMode reports whether the mode is one of the planner modes.
func (m Mode) IsPlannerMode() bool {
	return m == ModePlannerSelf ||
		m == ModePlannerCheap ||
		m == ModePlannerPassiveArbitrage ||
		m == ModePlannerArbitrage
}

// batteryMayNotExport reports the planner modes whose battery never sells to
// the grid. Only planner_arbitrage may.
func (m Mode) batteryMayNotExport() bool {
	return m == ModePlannerSelf ||
		m == ModePlannerCheap ||
		m == ModePlannerPassiveArbitrage
}

// noExportGridAimW lifts a grid aim to the top of the dead band when the
// battery may not export and the aim asks the fleet to discharge past the
// band. Aimed at 0 W, each drop in house load sold battery energy until
// the next correction, about as often as the site imported, and a negative
// planned grid had the battery export outright. A little import costs
// less: that energy stays in the battery for later. A discharge inside the
// dead band, such as a standby reading, keeps the plain aim.
func noExportGridAimW(state *State, currentTotal, gridW, aimW float64) float64 {
	if state.Mode.batteryMayNotExport() && currentTotal-(gridW-aimW) < -state.GridToleranceW {
		return math.Max(aimW, state.GridToleranceW)
	}
	return aimW
}

// latestMeterAndFleetW returns the site meter's latest sample and the sum
// of the batteries' latest samples. A battery without a live sample counts
// at its smoothed power. ok is false while the meter has no live sample.
func latestMeterAndFleetW(store *telemetry.Store, meterDriver string, onlineBats []batteryInfo) (meterW, fleetW float64, ok bool) {
	meterW, _, ok = store.OnlineMeterW(meterDriver)
	if !ok {
		return 0, 0, false
	}
	for _, b := range onlineBats {
		w, _, live := store.OnlineRawW(b.driver, telemetry.DerBattery)
		if !live {
			w = b.currentW
		}
		fleetW += w
	}
	return meterW, fleetW, true
}

// PlanTargetFunc returns the current slot as mode, grid target W,
// decision id, and ok. ok false means the plan is missing. The decision
// id is report metadata. New callers use SlotDirectiveFunc.
type PlanTargetFunc func(now time.Time) (string, float64, string, bool)

// SlotDirective mirrors mpc.SlotDirective — we redefine here to keep the
// control package import-cycle free. Populated by main.go's injected
// SlotDirectiveFunc adapter.
type SlotDirective struct {
	PriceSlotStart time.Time // optional price bucket; SlotStart is execution start
	// DecisionID identifies the accepted plan that produced this directive.
	// It is report metadata only; dispatch math never reads it.
	DecisionID      string
	SlotStart       time.Time
	SlotEnd         time.Time
	BatteryEnergyWh float64            // site-signed: + = charge, − = discharge
	StorageEnergyWh map[string]float64 // validated per-storage AC energy budgets
	SoCTarget       float64
	Strategy        string  // echoed for logging / API; mirrors mpc.Mode
	PVLimitW        float64 // 0 = no curtail; > 0 = cap aggregate PV output
	PVCurtailActive bool
	PVCurtailment   mpc.PVCurtailment

	// PlannedGridW is the plan's slot-average grid W, site-signed.
	// On a slot that charges from PV it caps live import when PV falls
	// short of the plan. A slot that buys its charge keeps its power, unless
	// PeakTariff is set.
	// An export slot is not capped: backing off undoes the plan's sale.
	// A cover-load discharge (near 0 or import) is routed to grid 0.
	// HasPlannedGridW is a bool so the zero directive leaves the cap off.
	PlannedGridW    float64
	HasPlannedGridW bool
	// PeakTariff marks a slot whose import counts toward a peak-power
	// tariff: import above the plan can then cost more than the energy.
	PeakTariff bool

	// LivePVSurplusSoCCap mirrors mpc.SlotDirective. When non-zero,
	// the plan has proved that enough later grid-funded battery charge clears
	// the economic threshold. Runtime may absorb live PV surprise now up to
	// the current planned SoC plus that replaceable energy. Zero preserves
	// deliberate export.
	LivePVSurplusSoCCap float64

	// LoadpointEnergyWh is the current slot's planned EV charging budget.
	// Runtime uses planned EV energy to keep surplus-only EV from being
	// satisfied by home-battery discharge if a stale plan tries.
	LoadpointEnergyWh map[string]float64
	// LoadpointMaxPowerW is the legal on-power for each loadpoint's duty
	// cycle. Fuse sharing must reserve this instantaneous demand, not the
	// slot-average Wh/time, or a short pulse can share the fuse with a
	// battery charge that no longer fits when the charger actually turns on.
	LoadpointMaxPowerW map[string]float64
	EVOnly             bool // Goal reserve; no accepted battery allocation.
}

// SlotDirectiveFunc returns the plan's energy-allocation directive for
// the slot containing `now`. When ok=false the plan is stale or missing
// and the control loop falls back to auto_fallback (local self-consumption
// rule with no forward-planning) — same behavior as PlanTargetFunc's
// stale-plan branch.
type SlotDirectiveFunc func(now time.Time) (SlotDirective, bool)

// MaxCommandW is the default per-command power cap (±5 kW), applied when
// a driver has no per-battery override. A deliberate floor-to-conservative
// pick for v0.2x: safer than guessing a driver's headroom wrong. Override
// on a per-driver basis via `config.Driver.max_charge_w` /
// `max_discharge_w` (see PowerLimits + State.DriverLimits, issue #145).
const MaxCommandW = 5000

// evActiveThresholdW is the floor below which state.EVChargingW is
// treated as driver-side noise (a connected-but-idle wallbox bleeds a
// few watts of last-known smoothed reading after the contactor
// opens). Above the threshold, the BatteryCoversEV=false safety net
// caps battery discharge to the house side so the planner doesn't
// drain the battery into the EV. Below it, the EV is effectively
// idle and the safety net stays off, letting the planner's evening-
// peak export plan run unmolested. 100 W matches the deadband used
// elsewhere in this package for sign decisions.
const evActiveThresholdW = 100.0

// boostCoverHold is how long the battery stays on grid zero after a boosted
// car stops drawing.
const boostCoverHold = 30 * time.Second

// holdoffToleranceS is how much earlier than MinDispatchIntervalS a
// dispatch may run. It absorbs jitter in the work before each tick.
const holdoffToleranceS = 0.25

type vehiclePowerFlow struct {
	Live          bool
	EVChargeW     float64
	V2XSignedW    float64
	V2XChargeW    float64
	V2XDischargeW float64
}

func onlineVehiclePowerFlow(store *telemetry.Store) vehiclePowerFlow {
	var out vehiclePowerFlow
	for _, r := range store.ReadingsByType(telemetry.DerEV) {
		h := store.DriverHealth(r.Driver)
		if h == nil || !h.TelemetryLive() {
			continue
		}
		out.Live = true
		if r.SmoothedW > 0 {
			out.EVChargeW += r.SmoothedW
		}
	}
	for _, r := range store.ReadingsByType(telemetry.DerV2X) {
		h := store.DriverHealth(r.Driver)
		if h == nil || !h.TelemetryLive() {
			continue
		}
		out.Live = true
		out.V2XSignedW += r.SmoothedW
		if r.SmoothedW > 0 {
			out.V2XChargeW += r.SmoothedW
		} else if r.SmoothedW < 0 {
			out.V2XDischargeW += r.SmoothedW
		}
	}
	if math.Abs(out.EVChargeW) < 1 {
		out.EVChargeW = 0
	}
	if math.Abs(out.V2XSignedW) < 1 {
		out.V2XSignedW = 0
	}
	if math.Abs(out.V2XChargeW) < 1 {
		out.V2XChargeW = 0
	}
	if math.Abs(out.V2XDischargeW) < 1 {
		out.V2XDischargeW = 0
	}
	return out
}

func (s *State) SetManualEVCharging(w float64, active bool) {
	if s == nil {
		return
	}
	if active && w > 0 {
		s.ManualEVChargingW = w
	} else {
		s.ManualEVChargingW = 0
	}
	s.EVChargingW = s.ManualEVChargingW + s.liveEVChargingW
}

// PowerLimits holds the per-driver charge/discharge ceiling. The Set fields
// preserve the difference between an omitted limit and an explicit zero: an
// omitted limit uses MaxCommandW, while an explicit zero closes that direction.
// A positive value remains effective without its Set field so existing callers
// that construct PowerLimits directly keep their old behavior.
//
// A per-driver cap higher than the site fuse doesn't buy extra throughput:
// the fuse-guard still scales at the site boundary (#145 safety invariant).
type PowerLimits struct {
	MaxChargeW       float64
	MaxDischargeW    float64
	MaxChargeWSet    bool
	MaxDischargeWSet bool
	// SoCMax is the battery's charge ceiling, 0..1. An unset limit uses 100%.
	SoCMax    float64
	SoCMaxSet bool
	// SoCMin is the owner's discharge floor, 0..1: the higher of the
	// battery's and the planner's soc_min. Core stops at 5 %, unless
	// SoCMinSet says the owner chose a lower planner floor.
	SoCMin    float64
	SoCMinSet bool
}

// socFloor is the lowest SoC that planner modes, fuse relief and the hourly
// import limit may discharge to.
func (l PowerLimits) socFloor() float64 {
	if (l.SoCMinSet && l.SoCMin >= 0 || l.SoCMin > dischargeFloorSoC) && l.SoCMin <= 1 {
		return l.SoCMin
	}
	return dischargeFloorSoC
}

// hardSoCFloor is where Core stops a discharge in every mode.
func (l PowerLimits) hardSoCFloor() float64 {
	return socfloor.CoreFloor(l.socFloor())
}

func (l PowerLimits) socCeiling() float64 {
	if (l.SoCMaxSet || l.SoCMax > 0) && l.SoCMax >= 0 && l.SoCMax <= 1 {
		return l.SoCMax
	}
	return 1
}

func effectivePowerLimit(value float64, set bool) float64 {
	if set && value >= 0 {
		return value
	}
	if value > 0 {
		return value
	}
	return MaxCommandW
}

func (l PowerLimits) chargeCap() float64 {
	return effectivePowerLimit(l.MaxChargeW, l.MaxChargeWSet)
}

func (l PowerLimits) dischargeCap() float64 {
	return effectivePowerLimit(l.MaxDischargeW, l.MaxDischargeWSet)
}

// DispatchTarget is one command to issue to a single battery driver.
// `TargetW` is in site sign convention: positive charges the battery
// (battery becomes a load, site imports more); negative discharges it
// (battery becomes a source, site imports less).
type DispatchTarget struct {
	Driver  string  `json:"driver"`
	TargetW float64 `json:"target_w"`
	Clamped bool    `json:"clamped"`
}

// CurtailTarget is a per-driver PV curtailment command. Emitted by
// ComputePVCurtail when the active plan slot's PVLimitW signals that
// exporting more PV than the limit would lose money (negative-spot
// hours with no positive feed-in tariff, plus zero export bonus).
//
// LimitW=0 means "release any previous curtail" — main.go translates
// the zero-limit form into a `curtail_disable` action so the driver
// returns to its default operating mode. LimitW>0 dispatches as
// `curtail` with the magnitude as the absolute power cap.
type CurtailTarget struct {
	Driver string  `json:"driver"`
	LimitW float64 `json:"limit_w"`
}

type controlPlanSource uint8

const (
	controlPlanNone controlPlanSource = iota
	controlPlanDirective
	controlPlanLegacyTarget
)

// controlPlanSnapshot keeps every plan-dependent safety check in one battery
// control tick on the same accepted plan. ComputeDispatch owns its lifetime.
type controlPlanSnapshot struct {
	active bool
	source controlPlanSource
	tickAt time.Time

	directiveCaptured bool
	directiveOK       bool
	directive         SlotDirective

	legacyCaptured bool
	legacyOK       bool
	legacyMode     string
	legacyGridW    float64
	legacyID       string
}

// State holds all persistent state for one instance of the control loop.
// One per site.
type State struct {
	Mode            Mode
	GridTargetW     float64
	GridToleranceW  float64
	SiteMeterDriver string

	// SiteFuseAmps is the per-phase breaker current. A phase over it
	// counts as aggregate overage. Zero disables that clamp.
	SiteFuseAmps    float64
	SiteFuseVoltage float64
	SiteFusePhases  int

	// SiteFuseSafetyA is an opt-in margin in amps per phase below the
	// breaker; zero, the default, works to the rating. Set it for an
	// inverter whose own limiter trips at the rating: output falls to 0
	// and dispatch ramps from idle.
	SiteFuseSafetyA float64

	// Peak limit — enforced only in PeakShaving mode
	PeakLimitW float64

	// PeakImportCeilingW caps the mean import over each local clock hour,
	// in every mode. Zero disables it. The hour's budget sets the import
	// limit (import_hour.go); the fuse stays an instant limit. Export and
	// the per-phase clamp use the fuse only.
	PeakImportCeilingW float64
	importHour         hourImport
	importHourZone     *time.Location // nil: the box's zone

	// MaxExportW is an export cap in every mode, in watts of magnitude.
	// Zero leaves only the fuse. Ferroamp EnergyHub 0x8030 trips after
	// about 8 kW of sustained export, below the breaker.
	MaxExportW float64
	// EVChargingW is the effective aggregate vehicle charging load. Self
	// (manual) keeps it in the raw meter signal; other modes exclude the
	// uncovered share when BatteryCoversEV=false. It is recomputed from
	// ManualEVChargingW plus live EV/V2X charger telemetry each dispatch tick,
	// so manual uninstrumented EV load can coexist with live V2X.
	EVChargingW       float64
	ManualEVChargingW float64
	liveEVChargingW   float64
	// holdLeftover is a battery still at the power a manual hold left it at.
	// Peak shaving steers nothing under its limit, so it would keep it there.
	holdLeftover bool

	// EVSurplusOnlyReserveW is PV headroom kept for surplus-only EVs.
	// Once those EVs are drawing it, the battery may take the rest.
	EVSurplusOnlyReserveW float64
	// EVSurplusOnlyChargingW is the actual positive charging draw from the
	// loadpoints counted by EVSurplusOnlyReserveW. It stays separate from
	// aggregate EVChargingW so a regular EV can still be covered by the home
	// battery when another loadpoint is surplus-only. Populated by main.go on
	// every dispatch tick.
	EVSurplusOnlyChargingW float64

	// EVCurtailHeadroomW is the curtail reserve. The dispatch reserve is
	// 0 for a plugged car that is not drawing, which would cut PV a car
	// with SoC headroom would have used.
	EVCurtailHeadroomW float64
	// BatteryCoversEV lets the battery discharge into the EV. Off, EV
	// load is taken out of the meter before the PI so the battery does
	// not feed the car. Either way the car comes before battery charge:
	// the battery charges only from the surplus the car leaves.
	BatteryCoversEV bool

	// BatteryBoostEVChargingW is the live charging draw belonging to
	// loadpoints with a currently valid, per-loadpoint battery-boost lease.
	// Unlike BatteryCoversEV, it never authorises unrelated EV/V2X flow.
	// BatteryBoostReserveSoC is the strictest active lease reserve (0..1).
	// main.go refreshes both from loadpoint.Controller every dispatch tick.
	BatteryBoostEVChargingW float64
	BatteryBoostReserveSoC  float64
	// BackupReserveSoC is the owner's backup reserve now (0..1), the floor
	// of the current plan slot (mpc.Service.BackupReserveFloorSoC); 0 is
	// none. main.go refreshes it every dispatch tick. Dispatch holds it as
	// it holds a boost lease's reserve (dischargeReserveSoC): in every mode,
	// the hour's import limit included, while fuse protection may still
	// discharge under it to keep the main fuse from tripping (#2125).
	BackupReserveSoC float64
	// SocBandFloorSoC is the fleet SoC an active band's minimum holds now
	// (0..1), or 0 when none holds or the site is off the grid. main.go
	// refreshes it every tick from mpc.Service.SocBandFloorSoC.
	// The risk it guards is spending, before the hold ends, energy the
	// owner asked to have on hand. Fuse protection may still discharge
	// under it. It is a planning floor, not an inverter register.
	SocBandFloorSoC float64
	// SocBandCeilingSoC is the fleet SoC an active band's maximum holds
	// now (0..1), or 0 when none holds or the site is off the grid.
	// Dispatch will not charge above it. It does not discharge the battery
	// to get under it: that is the plan's job, and a tick with no plan
	// must not take energy the house is using. Zero releases the ceiling.
	SocBandCeilingSoC float64
	// BatteryBoostActive reports a valid lease on a plugged-in loadpoint
	// that is not surplus-only, whether or not its car draws yet. The room
	// a battery makes counts for the car from the start
	// (evBatteryDischargeW): the lease's draw is zero until the car starts.
	BatteryBoostActive bool
	// boostCoverUntil keeps the battery on grid zero for boostCoverHold
	// after a boosted car stops, so it drops to the house at once.
	boostCoverUntil time.Time
	// EVCommandedW is the frozen sum of final charger offers from this tick.
	// It reserves site capacity before optional battery charging, even before
	// an EV ramps up and in modes without an accepted optimizer plan.
	EVCommandedW float64
	// evCommanded is the same offers per charger driver; SetEVCommanded
	// keeps both.
	evCommanded map[string]float64
	// evOwnBalancing is the chargers that set their own current and may draw
	// on Core's order (setOwnBalancing); evUnreportedW is what they draw beyond their readings
	// (stepUnreportedEV), from evUse and evDrawReadings.
	evOwnBalancing map[string]evOwnBalancing
	evUnreportedW  float64
	evUse          []siteUse
	evDrawReadings map[string]evDrawReading
	// evFuseDemands keeps this tick's intent before the fuse clamp so optional
	// battery charging yields even when the EV cannot start yet.
	evFuseDemands    []evFuseDemand
	evFuseDemandsSet bool
	// evLimit is the EVs' meter-driven hard cap, kept between site readings.
	evLimit evMeterLimit
	// fuseHeat is the main fuse's heat per phase, from site readings only.
	fuseHeat fuseHeat
	// batteryCommands and evLimit.offers are our own recent commands, the
	// only device input the EV hard limit and the EV/battery split use.
	batteryCommands map[string]commandLog
	// batteryReadings is each battery's own reading at our last commands,
	// for the power the site meter may not show yet (unshownBatteryW).
	batteryReadings map[string]commandLog
	// batteryFuseRelief is the discharge the fuse guard added to each
	// battery's last dispatched command (forceFuseDischarge). It ends once
	// the site fits without it, so an EV rise or start never counts it as
	// room (evFuseReliefW).
	batteryFuseRelief map[string]float64
	// batteriesOfflineSince is, per battery whose relief still counts,
	// when dispatch first found it offline (expireOfflineFuseRelief).
	batteriesOfflineSince map[string]time.Time
	// phaseResponse holds the readings the batteries' phase relief checks
	// the meter against (phaseUnresponsive).
	phaseResponse phaseResponse

	// PI controller (outer, site-level)
	PI *PIController
	// meterClampLogged records that the live-meter clamp was already
	// reported, so it is logged when it engages rather than every tick.
	meterClampLogged bool
	// dispatchMeterAt is the UpdatedAt of the last site-meter sample the
	// battery dispatch acted on. See siteMeterHeld.
	dispatchMeterAt time.Time
	// meterFreeze finds a site meter that repeats one reading while FTW's
	// orders move. See ObserveSiteMeterFreeze.
	meterFreeze meterFreeze

	// Slew + holdoff
	SlewRateW float64
	// SlewEnabled gates the per-cycle ramp limiter. Disabled = trust
	// the inverter's internal ramp control entirely (commands jump to
	// the PI's computed target). See Site.SlewEnabled in config for
	// the operator-facing rationale.
	SlewEnabled          bool
	MinDispatchIntervalS int
	ControlIntervalS     int // tick period; no holdoff when MinDispatchIntervalS <= it
	LastDispatch         *time.Time
	PrevTargets          map[string]float64
	batteryChargeFull    map[string]bool
	// batteryDeviceSoCMax is the charge ceiling each battery's device
	// reports (max_soc_fract), as the last tick saw it. See chargeCeiling.
	batteryDeviceSoCMax map[string]deviceSoCMax
	// batteryDeviceSoCMin is the on-grid minimum charge level each battery's
	// device reports (min_soc_on_grid_fract), as the last tick saw it, and
	// effLimits is DriverLimits with those minimums applied. See limits.
	batteryDeviceSoCMin map[string]deviceSoCMin
	effLimits           map[string]PowerLimits

	// clock is nil in production. Tests may set it to keep a dispatch
	// scenario on one instant even when the test runner is delayed.
	clock func() time.Time

	LastTargets []DispatchTarget

	// PlanTarget is consulted at the top of each control cycle when
	// Mode is a planner mode. Nil outside planner modes. Injected from
	// main.go — the control package doesn't need to know about mpc.
	//
	// Legacy (grid-target driven). The new path uses SlotDirective.
	PlanTarget PlanTargetFunc

	// SlotDirective is the new plan→EMS callback (energy-allocation
	// contract). When set AND UseEnergyDispatch is true, ComputeDispatch
	// uses the energy-driven code path instead of the PI-on-grid-target
	// path. Injected from main.go like PlanTarget.
	SlotDirective SlotDirectiveFunc

	// UseEnergyDispatch toggles between the legacy PI-on-grid path and
	// the new energy-allocation path. False until validated in production
	// and flipped via config. Default off preserves today's behavior.
	UseEnergyDispatch bool

	// PVSurplusAbsorbSoCCap lets surprise export charge the battery while
	// fleet SoC is under this cap. Zero leaves the choice to the slot.
	// It never reverses a discharge plan.
	PVSurplusAbsorbSoCCap float64

	// PVSurplusAbsorbThresholdW is the dead-band on the absorber: how
	// much live export beyond plan we tolerate before charging the
	// battery instead. Defaults to 100 W (smaller than the PI
	// deadband, but large enough to ignore meter quantisation noise).
	// Consulted whenever either the operator or planner enables absorption.
	PVSurplusAbsorbThresholdW float64

	// currentDirective + slotDelivered track the active slot's energy
	// accounting. Reset when the slot rolls over (by SlotStart equality).
	// Zero-valued until UseEnergyDispatch fires its first cycle.
	currentDirective SlotDirective
	storageDelivery  storageSlotDelivery
	slotDelivered    float64   // Wh delivered to batteries since slot start
	lastTickTs       time.Time // for ∫ battery_w dt
	// controlSlotDecisionID is the accepted plan used to choose the last
	// battery control tick's slot. It is cleared when a tick uses no slot.
	controlSlotDecisionID string
	controlPlanSnapshot   controlPlanSnapshot

	// slotActualWh is battery Wh for the slot on every path. slotDelivered
	// only moves on the energy path, so cover-load and idle were invisible.
	// Negative is discharge.
	slotActualReplans   uint64
	slotActualDirective SlotDirective
	slotPlannedPastWh   float64

	slotActualWh        float64
	slotActualLastTs    time.Time
	slotActualSlotStart time.Time
	slotActualPlannedWh float64 // planned BatteryEnergyWh cached for the slot in flight

	// SlotDeliveryStats counts how many slots ended with the actual
	// fleet delivery falling outside ±50 % of the planned magnitude.
	// Idle/charge slots with |planned| ≤ 50 Wh are ignored — the
	// ratio is meaningless when the denominator is ~0. Read-only from
	// the API; mutated only inside ComputeDispatch under the caller's
	// outer ctrlMu.
	SlotDeliveryStats SlotDeliveryStats
	// SlotScored, when set, receives each plan slot Core scored. It runs
	// under the control lock and must not block.
	SlotScored func(SlotDelivery)

	// PlanStale tracks whether the last cycle fell back to self_consumption
	// because the plan was missing. Surfaced via the API for the UI.
	PlanStale bool

	// InverterGroups maps driver name → inverter-group tag (e.g.
	// "ferroamp", "sungrow"). Drivers sharing a tag are assumed to
	// share a single inverter unit: their PV readings feed DC-direct
	// into the same-group battery. During charging, `distributeProportional`
	// prefers routing the total first to batteries whose group also
	// has live PV output, so a kWh doesn't cross inverters through
	// the AC bus (DC→AC→AC→DC ≈ 3-4 pp loss vs DC-local). Nil or empty
	// preserves the capacity-proportional default. Issue #143.
	InverterGroups map[string]string

	// SupportsPVCurtail flags drivers whose lua advertises a "curtail"
	// action (sungrow, ferroamp, deye, huawei, …). ComputePVCurtail
	// only dispatches to flagged drivers; an EV charger or a meter
	// driver wouldn't know what to do with a `curtail` payload.
	// Populated from config.Driver.SupportsPVCurtail in main.go;
	// hot-swappable via the config-reload watcher.
	SupportsPVCurtail map[string]bool
	PVGenerationLimit func(string) mpc.PVCurtailment

	// SolarFeedDrivers flags drivers whose operator armed an opt-in
	// `solar_pv` write path (e.g. the NIBE S-series Solar PV surplus
	// feed). ComputeSolarFeed sends only to flagged drivers. Populated
	// from the per-driver write gates by main.go's solarFeedDriversFrom;
	// hot-swappable via the config-reload watcher like SupportsPVCurtail.
	SolarFeedDrivers map[string]bool

	// DCLinkProtectionEnabled opts into a live-state curtail trigger
	// that fires INDEPENDENTLY of the planner directive when the
	// inverter's DC link is most exposed to a load-step fault: SoC
	// near full + PV significantly exceeds load. 2026-05-25 incident:
	// a 2.7 kW load step under 6 kW PV + 85 % SoC tripped Ferroamp's
	// internal protection. Pre-curtailing PV to load+margin keeps the
	// inverter's headroom inside the safe window so the same step
	// doesn't push it past the DC-link overvoltage threshold.
	//
	// Disabled by default — operators on hardware that doesn't trip
	// or who'd rather lose a few % of PV-export revenue than absorb
	// the risk can leave it off.
	DCLinkProtectionEnabled bool
	// DCLinkProtectionSoCThreshold is the SoC fraction (0-1) above
	// which the protective curtail engages. 0 = use default 0.80.
	DCLinkProtectionSoCThreshold float64
	// DCLinkProtectionMarginW is the W of headroom kept above live
	// load. The curtail limit becomes load + margin so a load step
	// smaller than `margin` lands without curtail-recompute. 0 =
	// use default 1000.
	DCLinkProtectionMarginW float64

	// LastCurtailedDrivers remembers which drivers got a non-zero
	// curtail dispatch on the previous tick. ComputePVCurtail uses
	// the diff to emit a `curtail_disable` exactly once when the
	// plan no longer wants curtailment — without this we'd silently
	// leave the inverter capped after a slot rolls over.
	LastCurtailedDrivers map[string]bool

	// PVExportGuardActive says fresh meter data showed solar-attributable
	// export above the effective site ceiling on this tick.
	// PVExportResidualW is the part of that overage which Core could not
	// remove with safe, positive caps on online curtail-capable PV. It stays
	// non-zero when PV is unsupported or when clearing the overage would
	// require the still-ambiguous zero-watt curtail command.
	PVExportGuardActive bool
	PVExportResidualW   float64

	// FuseEVMaxW is the joint allocator's verdict for the EV's allowed
	// wattage this tick. Only meaningful when FuseSaturated is true.
	// Read by the loadpoint controller (via a hook) to curtail the EV
	// command so battery and EV cooperatively share the fuse budget.
	// Recomputed every dispatch tick.
	FuseEVMaxW float64
	// FuseSaturated signals that the joint allocator had to scale battery
	// and/or EV demand to fit under the fuse this tick. Used to gate the
	// loadpoint controller's read of FuseEVMaxW and as the trigger for
	// an MPC reactive replan from main.go.
	FuseSaturated bool
	// FuseSaturatedByImport says the clock hour's import limit, not the
	// fuse, set the ceiling FuseSaturated hit.
	FuseSaturatedByImport bool

	// DriverLimits maps driver name → per-battery charge/discharge cap.
	// Missing entries and unset fields fall through to the global
	// MaxCommandW default; a set zero blocks that direction. Consulted in every
	// clamp step — per-battery
	// clampWithSoC, post-slew re-clamp, and fuse-guard's reference to
	// total headroom. Hot-swappable via the config-reload watcher.
	// Issue #145.
	DriverLimits map[string]PowerLimits

	// FuseHold* — hysteresis state from applyFuseGuard. After a clamp
	// fires, the latched maximum aggregate-battery magnitude (for the
	// direction that tripped) is held for ~30 s so the planner can't
	// immediately re-ramp into the same threshold and oscillate at
	// the boundary. Each new fire extends the window.
	//
	// Without this, the dispatch + slew + planner feedback loop
	// stabilises with phase amps riding right at the trip threshold:
	// every tick scales the discharge JUST enough to clear the trip,
	// the next tick the planner re-asks for more, and the system
	// hovers permanently at the boundary instead of leaving headroom.
	FuseHoldMaxDischargeW float64
	FuseHoldMaxChargeW    float64
	FuseHoldUntil         time.Time

	// ManualHold pins the battery pool or one battery to a fixed power
	// for a bounded duration, bypassing both the active manual mode and
	// the MPC. Hot-installed via POST /api/battery/manual_hold; it is
	// never persisted and auto-expires. Zero ExpiresAt means inactive.
	//
	// Site sign convention: PowerW > 0 = charge, < 0 = discharge,
	// 0 = idle. SoC clamps, slew, and the fuse guard still apply on
	// the resulting target — operators cannot bypass safety bounds.
	// Mutated under the same outer ctrlMu that protects the rest of
	// State; no internal mutex.
	ManualHold BatteryManualHold
	// BatteryHoldTargetValid checks that a scoped hold still points at
	// the same live hardware. Core wires this to driver health, battery
	// telemetry, and the hardware identity reported by the driver.
	BatteryHoldTargetValid func(driver, deviceID string) bool

	// ManualPVHold pins a PV curtail cap for a bounded duration,
	// overriding whatever the planner's slot directive says about
	// PVLimitW. Driver=="" applies at the site-aggregate level
	// (split proportionally across drivers in SupportsPVCurtail by
	// live |PV|); Driver=="<name>" caps only that one driver and
	// leaves the rest uncapped. Hot-installed via POST
	// /api/pv/manual_hold; auto-expires. Zero ExpiresAt means inactive.
	ManualPVHold PVManualHold
}

// BatteryManualHold is the full payload of a battery manual override.
// Driver empty keeps the pool behavior. A scoped hold must also carry
// DeviceID so a reused driver name cannot move it to other hardware.
type BatteryManualHold struct {
	Driver    string
	DeviceID  string
	PowerW    float64
	ExpiresAt time.Time
	// SetBy is who set the hold: an agent's subject, agent:<id>, for an
	// agent's, whose rules differ (docs/agents.md); empty for the box's own
	// page and API.
	SetBy string
	// HouseOnly holds a discharge to what the house draws, so none of it is
	// sold. An agent's hold has it while the owner has not allowed the
	// battery to sell.
	HouseOnly bool
}

// SetBatteryManualHold installs a manual override. Caller must hold the
// outer ctrlMu. A zero ExpiresAt clears any active hold.
func (s *State) SetBatteryManualHold(h BatteryManualHold) {
	if h.ExpiresAt.IsZero() {
		s.ManualHold = BatteryManualHold{}
		return
	}
	s.ManualHold = h
}

// SetBatteryManualHoldIfOwn installs h only while no live hold of someone
// other than h.SetBy is in place. It reports whether it did. Caller must
// hold the outer ctrlMu.
func (s *State) SetBatteryManualHoldIfOwn(h BatteryManualHold, now time.Time) bool {
	if cur, held := s.GetBatteryManualHold(now); held && cur.SetBy != h.SetBy {
		return false
	}
	s.SetBatteryManualHold(h)
	return true
}

// ClearBatteryManualHoldIfOwn removes the active hold only while it is
// setBy's. It reports whether it did. Caller must hold the outer ctrlMu.
func (s *State) ClearBatteryManualHoldIfOwn(setBy string, now time.Time) bool {
	if cur, held := s.GetBatteryManualHold(now); !held || cur.SetBy != setBy {
		return false
	}
	s.ClearBatteryManualHold()
	return true
}

// ClearBatteryManualHold removes any active hold regardless of expiry.
// Idempotent. Caller must hold the outer ctrlMu.
func (s *State) ClearBatteryManualHold() {
	s.ManualHold = BatteryManualHold{}
}

// GetBatteryManualHold returns the active hold for `now`, lazily
// evicting an expired one. Caller must hold the outer ctrlMu.
func (s *State) GetBatteryManualHold(now time.Time) (BatteryManualHold, bool) {
	if s.ManualHold.ExpiresAt.IsZero() {
		return BatteryManualHold{}, false
	}
	if !now.Before(s.ManualHold.ExpiresAt) {
		s.ManualHold = BatteryManualHold{}
		return BatteryManualHold{}, false
	}
	return s.ManualHold, true
}

// SlotEnergySnapshot exposes measured energy and plan accounting for diagnostics.
// ActualWh and PlannedSoFarWh cover the same observed intervals. EnergyPathWh
// belongs to the current execution budget and may include unmeasured credits.
type SlotEnergySnapshot struct {
	HasSlot bool
	// DecisionID is the accepted plan used to choose the last battery
	// control tick's slot. Empty means that tick used no slot identity.
	DecisionID string
	// PlannedWh combines the decisions observed so far with the current
	// decision for the rest of the price interval. Unobserved time is excluded.
	// Site-signed: positive charges.
	PlannedWh float64
	// PlannedSoFarWh integrates the decisions observed over the same time
	// as ActualWh. It excludes the current decision's future energy.
	PlannedSoFarWh float64
	// ActualWh integrates measured fleet power over observed intervals,
	// regardless of which dispatch path ran. It excludes missing observations.
	ActualWh float64
	// EnergyPathWh is the current execution budget's count. It includes
	// rebase and elapsed-time credits, which are not measured energy.
	EnergyPathWh float64
	SlotStart    time.Time
	SlotEnd      time.Time
}

// SlotEnergy returns the current slot's energy accounting. Caller must
// hold the outer ctrlMu.
func (s *State) SlotEnergy() SlotEnergySnapshot {
	out := SlotEnergySnapshot{
		DecisionID:     s.controlSlotDecisionID,
		PlannedWh:      s.slotActualPlannedWh,
		PlannedSoFarWh: s.slotPlannedPastWh,
		ActualWh:       s.slotActualWh,
		EnergyPathWh:   s.slotDelivered,
		SlotStart:      s.slotActualSlotStart,
		SlotEnd:        s.slotActualDirective.SlotEnd,
	}
	// The path-agnostic accumulator carries the authoritative slot start;
	// the energy path's directive carries the end. Either being unset
	// means no slot is in flight yet.
	out.HasSlot = !out.SlotStart.IsZero()
	if out.SlotEnd.IsZero() && !s.currentDirective.SlotStart.IsZero() {
		out.SlotEnd = s.currentDirective.SlotStart
	}
	return out
}

// PVManualHold is an operator-installed PV curtail override. See
// State.ManualPVHold for invariants.
//
//   - Driver=="" → site-aggregate cap; ComputePVCurtail splits LimitW
//     across SupportsPVCurtail drivers proportionally to their live |PV|.
//   - Driver=="<name>" → caps only that driver; other PV-curtail
//     drivers are left uncapped (and released if they were capped
//     under the planner directive on the previous tick).
//
// LimitW is the absolute cap in watts (≥ 0). Each inverter gets at least
// reactivePVCurtailFloorW, so 0 W sends that floor: PV as near off as a
// driver can take.
type PVManualHold struct {
	Driver    string
	LimitW    float64
	ExpiresAt time.Time
	// SetBy is who set the hold, as BatteryManualHold.SetBy.
	SetBy string
	// LowerOnly keeps every other limit under the hold: the plan's and the
	// protective one go on, and the hold only takes more away. The op
	// pv.hold sets it; the box page's hold replaces the plan's limit.
	LowerOnly bool
}

// SetPVManualHold installs a PV curtail override. Caller must hold the
// outer ctrlMu. Zero ExpiresAt clears any active hold.
func (s *State) SetPVManualHold(h PVManualHold) {
	if h.ExpiresAt.IsZero() {
		s.ManualPVHold = PVManualHold{}
		return
	}
	s.ManualPVHold = h
}

// SetPVManualHoldIfOwn installs h only while no live hold of someone other
// than h.SetBy is in place. It reports whether it did. Caller must hold the
// outer ctrlMu.
func (s *State) SetPVManualHoldIfOwn(h PVManualHold, now time.Time) bool {
	if cur, held := s.GetPVManualHold(now); held && cur.SetBy != h.SetBy {
		return false
	}
	s.SetPVManualHold(h)
	return true
}

// ClearPVManualHoldIfOwn removes the active PV hold only while it is
// setBy's. It reports whether it did. Caller must hold the outer ctrlMu.
func (s *State) ClearPVManualHoldIfOwn(setBy string, now time.Time) bool {
	if cur, held := s.GetPVManualHold(now); !held || cur.SetBy != setBy {
		return false
	}
	s.ClearPVManualHold()
	return true
}

// ClearPVManualHold removes any active PV hold. Caller must hold the
// outer ctrlMu. Idempotent.
func (s *State) ClearPVManualHold() {
	s.ManualPVHold = PVManualHold{}
}

// GetPVManualHold returns the active PV hold for `now`, lazily
// evicting an expired one. Caller must hold the outer ctrlMu.
func (s *State) GetPVManualHold(now time.Time) (PVManualHold, bool) {
	if s.ManualPVHold.ExpiresAt.IsZero() {
		return PVManualHold{}, false
	}
	if !now.Before(s.ManualPVHold.ExpiresAt) {
		s.ManualPVHold = PVManualHold{}
		return PVManualHold{}, false
	}
	return s.ManualPVHold, true
}

func resetEnergyDispatchBookkeeping(state *State) {
	state.currentDirective = SlotDirective{}
	state.slotDelivered = 0
	state.lastTickTs = time.Time{}
}

// SlotDelivery is one scored plan slot: the battery energy the plan asked
// for over the slot, what the fleet delivered, and Core's verdict on it.
type SlotDelivery struct {
	SlotStart time.Time
	SlotEnd   time.Time
	Mode      Mode
	PlannedWh float64
	ActualWh  float64
	// Ratio is |actual| / |planned|; 0 for a sign mismatch.
	Ratio   float64
	Replans uint64
	// Verdict is on_target, under_delivered, over_delivered or
	// sign_mismatch.
	Verdict string
}

// SlotDeliveryStats tracks observed gaps between the plan's per-slot
// BatteryEnergyWh and the live fleet's actual delivered Wh. Updated at
// slot rollover by updateSlotDeliveryMetrics. Pure observability — no
// dispatch decision reads these.
type SlotDeliveryStats struct {
	OverDeliveryCount  uint64 `json:"over_delivery_count"`
	UnderDeliveryCount uint64 `json:"under_delivery_count"`
	// SignMismatchCount counts slots where the fleet moved energy in the
	// opposite direction from the plan (planned discharge → actual
	// charge, or vice-versa) for non-idle slots. Caught separately
	// because the magnitude-only over/under check would happily report
	// `|−425| ≈ |+425|` as on-target — the largest possible miss.
	SignMismatchCount uint64 `json:"sign_mismatch_count"`
}

// slotDeliveryOverThreshold + slotDeliveryUnderThreshold define the
// magnitude band that counts as "delivered within plan". The plan-vs-
// actual ratio is computed as |actual| / max(|planned|, 1); ratios
// outside [0.5, 1.5] increment the corresponding counter (when the
// slot wasn't an idle one — see slotDeliveryIdleWhCutoff).
const (
	slotDeliveryOverThreshold  = 1.5
	slotDeliveryUnderThreshold = 0.5
	slotDeliveryIdleWhCutoff   = 50.0
	slotDeliveryMaxTickDtS     = 300.0
)

// updateSlotDeliveryMetrics compares measured energy with the decisions that
// applied during the same observed time. A replan changes only the remaining
// part of the price interval; it never replaces earlier planned energy.
// Missing plans and gaps of five minutes or more are excluded from both sums.
// At the price boundary, score the completed observed intervals and reset.
func updateSlotDeliveryMetrics(state *State, currentTotalW float64, now time.Time) {
	if state == nil || state.SlotDirective == nil {
		return
	}
	dir, ok := plannerSelfDirectiveAt(state, now)
	if !ok {
		state.slotActualLastTs = now
		state.slotActualDirective = SlotDirective{}
		return
	}
	bucket := dir.priceSlotStart()
	if !state.slotActualSlotStart.IsZero() {
		previous := state.slotActualDirective
		dt := now.Sub(state.slotActualLastTs).Seconds()
		if dt > 0 && dt < slotDeliveryMaxTickDtS && !previous.SlotStart.IsZero() {
			start := state.slotActualLastTs
			if start.Before(previous.SlotStart) {
				start = previous.SlotStart
			}
			end := now
			if end.After(previous.SlotEnd) {
				end = previous.SlotEnd
			}
			if end.After(start) {
				hours := end.Sub(start).Hours()
				state.slotActualWh += currentTotalW * hours
				state.slotPlannedPastWh += previous.averageBatteryW() * hours
			}
		}
		if !bucket.Equal(state.slotActualSlotStart) {
			state.slotActualPlannedWh = state.slotPlannedPastWh
			scoreSlotDeliveryMetrics(state)
			state.slotActualWh = 0
			state.slotPlannedPastWh = 0
			state.slotActualReplans = 0
		} else if !previous.SlotStart.IsZero() && (previous.DecisionID != dir.DecisionID || !previous.SlotStart.Equal(dir.SlotStart) || previous.BatteryEnergyWh != dir.BatteryEnergyWh) {
			state.slotActualReplans++
		}
	}
	state.slotActualSlotStart = bucket
	state.slotActualLastTs = now
	state.slotActualDirective = dir
	remaining := dir.SlotEnd.Sub(now).Hours()
	if remaining < 0 {
		remaining = 0
	}
	state.slotActualPlannedWh = state.slotPlannedPastWh + dir.averageBatteryW()*remaining
}

func scoreSlotDeliveryMetrics(state *State) {
	plannedWh := state.slotActualPlannedWh
	if math.Abs(plannedWh) <= slotDeliveryIdleWhCutoff {
		return
	}
	actualWh := state.slotActualWh
	d := SlotDelivery{
		SlotStart: state.slotActualSlotStart, SlotEnd: state.slotActualDirective.SlotEnd,
		Mode: state.Mode, PlannedWh: plannedWh, ActualWh: actualWh,
		Replans: state.slotActualReplans, Verdict: "on_target",
	}
	// Sign mismatch is the categorical failure mode: we moved
	// energy in the opposite direction from the plan. Caught
	// before the magnitude-ratio check below, which would
	// otherwise treat opposite-sign-equal-magnitude (planned
	// −425, actual +425) as ratio 1.0 = on target.
	if plannedWh*actualWh < 0 && math.Abs(actualWh) > slotDeliveryIdleWhCutoff {
		slog.Info("dispatch slot sign mismatch",
			"mode", state.Mode,
			"replans", state.slotActualReplans,
			"planned_basis", "accepted_intervals",
			"planned_wh", plannedWh,
			"actual_wh", actualWh,
			"slot_start", state.slotActualSlotStart)
		state.SlotDeliveryStats.SignMismatchCount++
		d.Verdict = "sign_mismatch"
	} else {
		ratio := math.Abs(actualWh) / math.Max(math.Abs(plannedWh), 1)
		d.Ratio = ratio
		switch {
		case ratio > slotDeliveryOverThreshold:
			slog.Info("dispatch slot over-delivery",
				"mode", state.Mode,
				"replans", state.slotActualReplans,
				"planned_basis", "accepted_intervals",
				"planned_wh", plannedWh,
				"actual_wh", actualWh,
				"ratio", ratio,
				"slot_start", state.slotActualSlotStart)
			state.SlotDeliveryStats.OverDeliveryCount++
			d.Verdict = "over_delivered"
		case ratio < slotDeliveryUnderThreshold:
			slog.Info("dispatch slot under-delivery",
				"mode", state.Mode,
				"replans", state.slotActualReplans,
				"planned_basis", "accepted_intervals",
				"planned_wh", plannedWh,
				"actual_wh", actualWh,
				"ratio", ratio,
				"slot_start", state.slotActualSlotStart)
			state.SlotDeliveryStats.UnderDeliveryCount++
			d.Verdict = "under_delivered"
		}
	}
	if state.SlotScored != nil {
		state.SlotScored(d)
	}
}

type plannerSelfDecision struct {
	idleGate          bool
	exportSurplusGate bool
	// noChargeOnStalePlan: planner_self is price-aware, so a stale plan
	// has no opinion on whether right-now is an export slot or a charge
	// slot. The old "fall back to plain self_consumption" path could
	// silently absorb PV that the planner would have exported; the
	// briefly-tried "hold at 0 W" was the opposite mistake and left the
	// house importing through every restart. The middle path: run the
	// reactive grid-zero regulator (cover load with discharge as usual)
	// but block self-charge until a fresh plan exists, so unexpected
	// PV surplus exports instead of charging blind.
	noChargeOnStalePlan bool
}

func preparePlannerSelf(state *State, now time.Time) plannerSelfDecision {
	state.SetGridTarget(0)
	// Reset the energy-allocation bookkeeping so a future switch to
	// planner_cheap / planner_arbitrage within the same 15-minute slot
	// can't read stale `slotDelivered` accumulated before the operator
	// hopped through planner_self. Without this reset, the SlotStart
	// comparison in the energy path would match and skip its own rollover
	// reset. Codex P2 on PR #131.
	resetEnergyDispatchBookkeeping(state)

	dir, planFresh := plannerSelfDirectiveAt(state, now)
	planFresh = planFresh && !dir.EVOnly
	if !planFresh {
		if !state.PlanStale {
			slog.Warn("planner_self: plan stale — discharge-only self_consumption (no self-charge until fresh plan)")
		}
		state.PlanStale = true
		return plannerSelfDecision{noChargeOnStalePlan: true}
	}
	state.controlSlotDecisionID = dir.DecisionID
	state.controlPlanSnapshot.source = controlPlanDirective

	state.PlanStale = false
	return plannerSelfDecision{
		idleGate:            plannerSelfDirectiveIsIdle(dir),
		exportSurplusGate:   plannerSelfDirectiveExportsSurplus(dir),
		noChargeOnStalePlan: false,
	}
}

func plannerSelfDirectiveAt(state *State, now time.Time) (SlotDirective, bool) {
	if state.controlPlanSnapshot.active {
		if !state.controlPlanSnapshot.directiveCaptured {
			state.controlPlanSnapshot.directiveCaptured = true
			if state.SlotDirective != nil {
				state.controlPlanSnapshot.directive, state.controlPlanSnapshot.directiveOK = state.SlotDirective(state.controlPlanSnapshot.tickAt)
			}
		}
		return state.controlPlanSnapshot.directive, state.controlPlanSnapshot.directiveOK
	}
	if state.SlotDirective == nil {
		return SlotDirective{}, false
	}
	return state.SlotDirective(now)
}

func planTargetAt(state *State, now time.Time) (string, float64, string, bool) {
	if state.controlPlanSnapshot.active {
		if !state.controlPlanSnapshot.legacyCaptured {
			state.controlPlanSnapshot.legacyCaptured = true
			if state.PlanTarget != nil {
				state.controlPlanSnapshot.legacyMode,
					state.controlPlanSnapshot.legacyGridW,
					state.controlPlanSnapshot.legacyID,
					state.controlPlanSnapshot.legacyOK = state.PlanTarget(state.controlPlanSnapshot.tickAt)
			}
		}
		return state.controlPlanSnapshot.legacyMode,
			state.controlPlanSnapshot.legacyGridW,
			state.controlPlanSnapshot.legacyID,
			state.controlPlanSnapshot.legacyOK
	}
	if state.PlanTarget == nil {
		return "", 0, "", false
	}
	return state.PlanTarget(now)
}

func planDirectiveForIntent(state *State) (SlotDirective, bool) {
	if state.controlPlanSnapshot.active {
		switch state.controlPlanSnapshot.source {
		case controlPlanDirective:
			return state.controlPlanSnapshot.directive, state.controlPlanSnapshot.directiveOK
		case controlPlanLegacyTarget:
			// Legacy PI uses PlanTarget for its setpoint but keeps the energy
			// directive as an independent sign guard. Reuse it only when both
			// callbacks identify the same accepted plan; a replan between the
			// two reads must not mix generations.
			if state.controlPlanSnapshot.directiveOK &&
				state.controlPlanSnapshot.directive.DecisionID == state.controlPlanSnapshot.legacyID {
				return state.controlPlanSnapshot.directive, true
			}
		}
		return SlotDirective{}, false
	}
	return plannerSelfDirectiveAt(state, state.now())
}

func planTargetForIntent(state *State) (string, float64, bool) {
	if state.controlPlanSnapshot.active {
		if state.controlPlanSnapshot.source != controlPlanLegacyTarget {
			return "", 0, false
		}
		return state.controlPlanSnapshot.legacyMode,
			state.controlPlanSnapshot.legacyGridW,
			state.controlPlanSnapshot.legacyOK
	}
	mode, gridW, _, ok := planTargetAt(state, state.now())
	return mode, gridW, ok
}

func plannerSelfDirectiveIsIdle(dir SlotDirective) bool {
	slotH := dir.SlotEnd.Sub(dir.SlotStart).Hours()
	if slotH <= 0 {
		return false
	}
	// Idle decision is derived from the plan's forecast baseline grid
	// (what the grid would be with the battery doing nothing: house load,
	// PV, and any planned EV draw), not only from the DP's quantized
	// battery action. Small forecast surplus/deficit can quantize to
	// BatteryEnergyWh=0; treating that as deliberate idle would hold the
	// battery at 0 while the same surplus exports or deficit imports.
	if dir.HasPlannedGridW {
		baselineW := dir.PlannedGridW - dir.BatteryEnergyWh/slotH
		return math.Abs(baselineW) < mpc.IdleGateThresholdW
	}
	return math.Abs(dir.BatteryEnergyWh)/slotH < mpc.IdleGateThresholdW
}

func plannerSelfDirectiveExportsSurplus(dir SlotDirective) bool {
	slotH := dir.SlotEnd.Sub(dir.SlotStart).Hours()
	if slotH <= 0 || !dir.HasPlannedGridW {
		return false
	}
	battW := dir.BatteryEnergyWh / slotH
	if battW > mpc.IdleGateThresholdW {
		return false
	}
	baselineW := dir.PlannedGridW - battW
	return baselineW < -mpc.IdleGateThresholdW
}

// NewState creates default control state (port of Rust ControlState::new).
func NewState(gridTargetW, gridToleranceW float64, siteMeter string) *State {
	pi := NewPI(0.5, 0.1, 3000, 10000)
	pi.Setpoint = gridTargetW
	return &State{
		Mode:                 ModeSelfConsumption,
		GridTargetW:          gridTargetW,
		GridToleranceW:       gridToleranceW,
		SiteMeterDriver:      siteMeter,
		PeakLimitW:           5000,
		EVChargingW:          0,
		PI:                   pi,
		SlewRateW:            500,
		SlewEnabled:          true,
		MinDispatchIntervalS: 5,
		PrevTargets:          map[string]float64{},
	}
}

// now is the only wall-clock read in this package. Production leaves clock
// nil and gets time.Now(); a test may pin one instant so a scheduler pause
// between building a scenario and dispatching it cannot move a target.
func (s *State) now() time.Time {
	if s != nil && s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

// SetGridTarget updates both the state and the PI setpoint.
func (s *State) SetGridTarget(w float64) {
	s.GridTargetW = w
	s.PI.Setpoint = w
}

// SetPeakLimit rejects a peak-shaving threshold the site cannot act on.
// Callers hold the control mutex. There is no YAML key.
//
// Negative orders export: zero grid becomes an error, and the band under
// zero charges. Above the fuse the limit never binds, but status still
// shows it as armed. Zero means shave every import. It does not mean off.
// Ferroamp pplim=0 taught us that one wire value cannot mean both.
// Compare with the fuse, not PeakImportCeilingW. Two knobs must not
// depend on which was typed last. A limit under the base load is the
// operator's choice. An undescribed fuse checks only the sign.
func (s *State) SetPeakLimit(w float64) error {
	if err := s.CheckPeakLimit(w); err != nil {
		return err
	}
	s.PeakLimitW = w
	return nil
}

// CheckPeakLimit is SetPeakLimit's check alone, for a caller that saves the
// limit before it applies it. Callers hold the control mutex.
func (s *State) CheckPeakLimit(w float64) error {
	// NaN fails every comparison, so it would pass both checks below and
	// leave `gridW > PeakLimitW` never true: shaving silently off.
	if math.IsNaN(w) || math.IsInf(w, 0) {
		return fmt.Errorf("peak_limit_w must be a finite number, got %v", w)
	}
	if w < 0 {
		return fmt.Errorf("peak_limit_w must be ≥ 0, got %.0f W", w)
	}
	if ceiling := s.peakLimitCeilingW(); ceiling > 0 && w > ceiling {
		margin := ""
		if s.SiteFuseSafetyA > 0 {
			margin = fmt.Sprintf(", less a %.1f A safety margin", s.SiteFuseSafetyA)
		}
		return fmt.Errorf(
			"peak_limit_w %.0f W is above the site's import ceiling %.0f W "+
				"(fuse %.0f A × %.0f V × %d phases%s) "+
				"— a peak limit above the fuse can never bind",
			w, ceiling, s.SiteFuseAmps, s.SiteFuseVoltage, s.SiteFusePhases, margin)
	}
	return nil
}

// PeakLimitIsDead reports whether the current peak-shaving threshold sits
// above the site's import ceiling, i.e. can never bind. SetPeakLimit
// refuses to create that state, but a config reload that lowers
// fuse.max_amps can arrive at it from the other direction, under a value
// that was legal when it was set. Returns false when the fuse is not
// described. Caller holds the control mutex.
func (s *State) PeakLimitIsDead() (float64, bool) {
	ceiling := s.peakLimitCeilingW()
	return ceiling, ceiling > 0 && s.PeakLimitW > ceiling
}

// peakLimitCeilingW is the highest peak limit that can still be the first
// thing to bind: the fuse less the margin every import clamp already
// keeps. 0 means "the site's fuse is not described", not "no headroom".
func (s *State) peakLimitCeilingW() float64 {
	fuseW := s.siteFuseMaxW()
	if fuseW <= 0 {
		return 0
	}
	ceiling := fuseW - s.fuseSafetyMarginW()
	if ceiling < 0 {
		return 0
	}
	return ceiling
}

// siteFuseMaxW is the aggregate breaker budget in watts, from the same
// three fields the control tick multiplies together. Returns 0 when any
// of them is unset — no invented 230 V / 3 phases here, matching
// fuseSafetyMarginW.
func (s *State) siteFuseMaxW() float64 {
	if s == nil || s.SiteFuseAmps <= 0 || s.SiteFuseVoltage <= 0 || s.SiteFusePhases <= 0 {
		return 0
	}
	return s.SiteFuseAmps * s.SiteFuseVoltage * float64(s.SiteFusePhases)
}

// batteryInfo is internal state read from telemetry per dispatch cycle.
type batteryInfo struct {
	driver           string
	capacityWh       float64
	currentW         float64
	soc              float64
	online           bool
	group            string  // inverter-affinity tag; empty = untagged (#143)
	maxChargeW       float64 // per-driver cap; see maxChargeWSet (#145)
	maxDischargeW    float64 // per-driver cap; see maxDischargeWSet (#145)
	maxChargeWSet    bool    // true preserves an explicit zero (charge disabled)
	maxDischargeWSet bool    // true preserves an explicit zero (discharge disabled)
	socMin           float64 // the owner's discharge floor; see PowerLimits.SoCMin
	socMinSet        bool    // true lets socMin go under Core's 5 %

	// Per-direction blocks the driver reports this cycle. A battery that
	// can't move in the demanded direction (e.g. a Ferroamp ESO floored at
	// its SoC limit) is excluded from that direction's split so its share
	// goes to a capable sibling instead of leaking to the grid. Stored as
	// "blocked" rather than "capable" so the zero value (false = not blocked
	// = capable) is the safe default: a battery a driver never flags, and
	// any directly-constructed batteryInfo, stays capable. See
	// batteryDirectionBlocks + distributeProportional.
	dischargeBlocked bool
	chargeBlocked    bool
	socMissing       bool // no fresh SoC reading; soc is 0
	// belowOwnerFloor: SoC at or under what the owner keeps in the battery,
	// a backup or boost reserve in every mode (dischargeReserveSoC) and
	// soc_min in a planner mode, with or without a plan. Unlike a driver's
	// transient report, this must also stop a discharge already running,
	// past the deadband and slew.
	belowOwnerFloor bool
}

// chargeCap returns the effective per-battery charge ceiling, falling
// back to MaxCommandW when the driver didn't set an explicit limit.
// Kept a method so every clamp point queries the same fallback rule.
func (b batteryInfo) chargeCap() float64 {
	return effectivePowerLimit(b.maxChargeW, b.maxChargeWSet)
}

// hardSoCFloor is PowerLimits.hardSoCFloor for this battery.
func (b batteryInfo) hardSoCFloor() float64 {
	return PowerLimits{SoCMin: b.socMin, SoCMinSet: b.socMinSet}.hardSoCFloor()
}

// dischargeCap is the symmetric version of chargeCap for discharge
// targets. Returned as a positive magnitude; callers apply the minus
// sign at the comparison site.
func (b batteryInfo) dischargeCap() float64 {
	return effectivePowerLimit(b.maxDischargeW, b.maxDischargeWSet)
}

// batteryDirectionBlocks reads the optional discharge_capable / charge_capable
// flags a driver may include in its battery emit (DerReading.Data) and reports
// whether the battery is BLOCKED in each direction this cycle. A direction is
// blocked only when the driver explicitly emits that *_capable flag as false
// (e.g. the Ferroamp driver when all its ESOs are floored). Absent, empty, or
// unparseable → not blocked: a driver that doesn't report capability is
// assumed able, keeping this backward-compatible with every existing driver.
func batteryDirectionBlocks(data json.RawMessage) (dischargeBlocked, chargeBlocked bool) {
	if len(data) == 0 {
		return false, false
	}
	var c struct {
		DischargeCapable *bool `json:"discharge_capable"`
		ChargeCapable    *bool `json:"charge_capable"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return false, false
	}
	dischargeBlocked = c.DischargeCapable != nil && !*c.DischargeCapable
	chargeBlocked = c.ChargeCapable != nil && !*c.ChargeCapable
	return
}

// ComputeDispatch runs one cycle of the control loop and returns the targets
// to issue. Caller is expected to pass them to drivers.
//
// driverCapacities: map of driver name → battery capacity in Wh. Only drivers
// present here are considered for battery dispatch.
//
// fuseMaxW: total site current budget (amps × volts × phases).
func ComputeDispatch(
	store *telemetry.Store,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) []DispatchTarget {
	// Each tick reports only the plan identity it actually consulted for its
	// main battery decision.
	state.controlSlotDecisionID = ""
	tickAt := state.now()
	state.updateBatteryChargeFull(store, driverCapacities)
	state.controlPlanSnapshot = controlPlanSnapshot{active: true, tickAt: tickAt}
	defer func() { state.controlPlanSnapshot = controlPlanSnapshot{} }()
	// Count delivered Wh on every path. slotDelivered misses cover-load
	// and idle. Nothing in dispatch reads the result.
	{
		now := tickAt
		var liveBatTotal float64
		for name := range driverCapacities {
			if r := store.Get(name, telemetry.DerBattery); r != nil {
				h := store.DriverHealth(name)
				if h != nil && h.CanControl() {
					liveBatTotal += r.SmoothedW
				}
			}
		}
		updateSlotDeliveryMetrics(state, liveBatTotal, now)
	}

	// The plan picks the slot. This loop picks the watts from the meter.
	// planner_self stays reactive. The other planner modes follow the
	// energy budget unless UseEnergyDispatch is off, in which case the PI
	// chases the plan's grid target.
	effectiveMode := state.Mode
	useEnergyPath := false
	// planner_self gates charge only. Discharge to cover load stays on.
	// An idle slot absorbs surplus above the gate. An export slot, and a
	// missing plan, block charge.
	plannerSelfIdleGate := false
	plannerSelfExportSurplusGate := false
	plannerSelfNoChargeStalePlan := false
	// arbitrageFamilyIdleSlot tracks "we're in planner_passive_arbitrage on an
	// idle plan-slot (BatteryEnergyWh ≈ 0)". For these slots the DP picked
	// idle deliberately; the live-export gate below uses this to suppress
	// reactive absorption when actual conditions show PV surplus the
	// forecast missed (mirror of plannerSelfExportSurplusGate, but
	// triggered by LIVE grid sign rather than planned grid — since
	// passive_arbitrage idle slots can be set with planned grid near zero).
	arbitrageFamilyIdleSlot := false
	// coverLoadDischargeSlot: planner_arbitrage discharge slot the DP
	// picked for covering load rather than peak export (PlannedGridW ≈ 0).
	// Same outer-scope lift as arbitrageFamilyIdleSlot so the post-block
	// fall-through can recognise carve-out slots and force grid_target=0
	// instead of letting PlanTarget set the planned import.
	coverLoadDischargeSlot := false
	var currentDirective SlotDirective

	// ---- Manual hold: highest-priority override ----
	// Operator pinned a fixed aggregate battery setpoint (charge /
	// discharge / idle) for a bounded duration. Skips the planner-mode
	// pre-processing, the idle/charge short-circuits, the holdoff timer,
	// and the deadband. Falls through to distribute → slew → SoC clamp
	// → fuse guard so safety bounds still apply.
	manualHold, manualHoldActive := state.GetBatteryManualHold(state.now())
	if manualHoldActive && manualHold.Driver != "" {
		valid := manualHold.DeviceID != "" && state.BatteryHoldTargetValid != nil &&
			state.BatteryHoldTargetValid(manualHold.Driver, manualHold.DeviceID)
		if !valid {
			state.ClearBatteryManualHold()
			manualHold = BatteryManualHold{}
			manualHoldActive = false
		}
	}
	if !manualHoldActive && state.Mode != ModePeakShaving {
		// Every other mode steers the battery itself, so nothing is left.
		state.holdLeftover = false
	}
	if manualHoldActive {
		state.holdLeftover = true
		// Reset PI + slot accumulators so reverting to a planner mode
		// after the hold expires doesn't read stale state — same reset
		// that the ModePlannerSelf branch performs below.
		state.PI.Reset()
		resetEnergyDispatchBookkeeping(state)
		state.PlanStale = false
		// The grid target stays as it was: nothing below reads it during a
		// hold, and the owner's own one must still be there when it ends.
		// Force the proportional distribution path. effectiveMode stays
		// SelfConsumption so the idle/charge short-circuits below don't
		// fire when state.Mode is one of those.
		effectiveMode = ModeSelfConsumption
	}
	switch {
	case manualHoldActive:
		// Already handled — leave effectiveMode at ModeSelfConsumption.
	case state.Mode == ModePlannerSelf:
		effectiveMode = ModeSelfConsumption
		decision := preparePlannerSelf(state, state.now())
		plannerSelfIdleGate = decision.idleGate
		plannerSelfExportSurplusGate = decision.exportSurplusGate
		plannerSelfNoChargeStalePlan = decision.noChargeOnStalePlan
	case state.Mode.IsPlannerMode():
		// planner_cheap / planner_arbitrage.
		if state.UseEnergyDispatch && state.SlotDirective != nil {
			if dir, ok := plannerSelfDirectiveAt(state, state.now()); ok && !dir.EVOnly {
				state.controlSlotDecisionID = dir.DecisionID
				state.controlPlanSnapshot.source = controlPlanDirective
				currentDirective = dir
				// Idle arbitrage slots use live control subject to the idle
				// charge and discharge gates. Fuse protection may still spend
				// energy reserved for a later slot.
				const idleWhGate = 50.0
				// |BatteryEnergyWh| ≤ idleWhGate — true idle only. A
				// planned-discharge slot is also ≤ idleWhGate by the
				// signed comparison alone (negative numbers satisfy
				// the inequality), and would incorrectly route the
				// live-export charge block onto a deliberate discharge
				// decision. arbitrage-family discharge slots are
				// caught by coverLoadDischargeSlot below. Codex P2 / #375
				// follow-up.
				arbitrageFamilyIdleSlot = (state.Mode == ModePlannerPassiveArbitrage ||
					state.Mode == ModePlannerArbitrage) &&
					math.Abs(dir.intentEnergyWh()) <= idleWhGate
				// planner_arbitrage cover-load discharge slots: same fallthrough.
				// The energy path's "extra export is bonus revenue" carve-out
				// (see SlotDirective.PlannedGridW doc) is correct for peak-export
				// slots where the DP picked the slot for its export price. But
				// when PlannedGridW ≈ 0 (or import), the DP picked discharge
				// to *cover load* — no export was anticipated. Locking discharge
				// at the planned rate then exports any forecast-load undershoot
				// at the spot price the operator later buys back at consumer
				// price. Reactive PI on grid=0 fixes both directions: load
				// undershoot backs off; load overshoot ramps further. The
				// passive_arbitrage variant of this carve-out already covers
				// passive cover-load discharge (BatteryEnergyWh <= idleWh
				// captures non-charge slots). Operator-report 2026-05-28.
				const coverLoadExportToleranceW = 100.0
				// Same cover-load reasoning applies in both planner_arbitrage
				// and planner_passive_arbitrage. Both modes can plan a
				// discharge slot whose purpose is to *cover load* (not to
				// export at peak price); both need reactive PI on grid=0
				// when the forecast load is wrong. The earlier (#378)
				// implementation only listed planner_arbitrage and relied
				// on the passive_arbitrage flag's loose predicate to fold
				// in the passive variant — Codex P2 / #375 follow-up
				// tightened that flag to true-idle only, so include the
				// passive mode explicitly here.
				coverLoadDischargeSlot = (state.Mode == ModePlannerArbitrage ||
					state.Mode == ModePlannerPassiveArbitrage) &&
					dir.HasPlannedGridW &&
					dir.intentEnergyWh() < -idleWhGate &&
					dir.PlannedGridW > -coverLoadExportToleranceW
				if !arbitrageFamilyIdleSlot && !coverLoadDischargeSlot {
					useEnergyPath = true
				}
				// Distribution mode is decoupled from planner strategy in
				// the energy path — the operator-selected strategy drives
				// the plan's DP, distribution is always proportional across
				// online batteries.
				effectiveMode = ModeSelfConsumption
				state.PlanStale = false
				// Carve-out slots must chase grid=0, not the legacy
				// PlanTarget's planned grid. main.go wires PlanTarget
				// alongside SlotDirective; for arbitrage cover-load,
				// PlanTarget returns ("self_consumption", planned_import),
				// and falling through to the !useEnergyPath branch below
				// would SetGridTarget(+plannedImport) — defeating the
				// reactive carve-out entirely. Force the setpoint here
				// and skip the legacy lookup. Codex P1, PR #378 follow-up.
				if arbitrageFamilyIdleSlot || coverLoadDischargeSlot {
					state.SetGridTarget(0)
					// Mirror preparePlannerSelf (dispatch.go:797-804):
					// if the slot was previously on the energy path —
					// directly or via an operator mode-hop earlier in
					// the same 15-min window — slotDelivered /
					// lastTickTs / currentDirective hold stale values.
					// A future transition back to the energy path
					// within the same slot would then read those and
					// miscompute remainingWh. Reset on every carve-out
					// tick (idempotent).
					resetEnergyDispatchBookkeeping(state)
				}
			}
		}
		if !useEnergyPath && !arbitrageFamilyIdleSlot && !coverLoadDischargeSlot {
			var modeStr, decisionID string
			var gridW float64
			ok := false
			if state.PlanTarget != nil {
				modeStr, gridW, decisionID, ok = planTargetAt(state, state.now())
			}
			if ok {
				state.controlSlotDecisionID = decisionID
				state.controlPlanSnapshot.source = controlPlanLegacyTarget
				effectiveMode = Mode(modeStr)
				state.SetGridTarget(gridW)
				state.PlanStale = false
			} else {
				if !state.PlanStale {
					slog.Warn("mpc plan stale — falling back to self_consumption")
				}
				effectiveMode = ModeSelfConsumption
				state.SetGridTarget(0)
				state.PlanStale = true
			}
		}
	}

	// ---- Idle + Charge short-circuits ----
	switch effectiveMode {
	case ModeIdle:
		// Send 0 W every tick. A battery keeps its last setpoint, and
		// Ferroamp's forced mode expires. On 2026-06-10 an EnergyHub
		// charged 2.6 kW from the grid while this mode was idle. Sungrow
		// holds. The zeros still pass the fuse saver.
		targets := holdFleetAtZero(store, driverCapacities)
		return applyDispatchSafetyPipeline(targets, store, state, driverCapacities, fuseMaxW, dispatchSafetyOptions{
			updatePrevTargets: true,
			recordDispatch:    true,
		})
	case ModeCharge:
		targets := chargeAll(store, driverCapacities, state.limits())
		return applyDispatchSafetyPipeline(targets, store, state, driverCapacities, fuseMaxW, dispatchSafetyOptions{
			updatePrevTargets: true,
			recordDispatch:    true,
		})
	}

	// ---- Holdoff ----
	// Manual holds bypass the holdoff: the operator just installed a
	// setpoint and expects immediate effect, not a 5 s wait. The fuse
	// guard at the end of the cycle still protects the site.
	// The ticker is fixed, but the work before each dispatch varies, so
	// two ticks can land just under the interval apart. The 0.25 s
	// tolerance keeps that jitter from skipping every other tick.
	if !manualHoldActive && state.LastDispatch != nil && state.MinDispatchIntervalS > state.ControlIntervalS {
		elapsed := state.now().Sub(*state.LastDispatch).Seconds()
		if elapsed < float64(state.MinDispatchIntervalS)-holdoffToleranceS {
			// Holdoff suppresses normal re-dispatch, but the
			// fuse-saver overrides — an overflow can't wait 5 s for
			// the next eligible tick.
			return fuseSaverEarlyExit(store, state, driverCapacities, fuseMaxW)
		}
	}

	// Every tick past the holdoff decides afresh whether the live-meter
	// clamp is engaged, so one that ends without it ends the episode and
	// the next engagement is reported again.
	var meterClampActive bool
	defer func() { state.meterClampLogged = meterClampActive }()

	// ---- Read site meter ----
	rawGridW := 0.0
	siteMeter := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	if siteMeter != nil {
		rawGridW = siteMeter.SmoothedW
	}
	meterHeld := state.siteMeterHeld(siteMeter)
	// A repeat that ignores FTW's own move is no new sample either.
	meterHeld = meterHeld || state.siteMeterRepeatsAfterMove(siteMeter)
	// Live EV/V2X charger readings override the manual slider on each tick —
	// hardware truth beats guesses. Positive V2X is a vehicle charging load;
	// negative V2X is kept separate so the default controller does not
	// opportunistically fill the house battery from the car.
	vehicleFlow := onlineVehiclePowerFlow(store)
	if state.ManualEVChargingW == 0 && state.liveEVChargingW == 0 && state.EVChargingW > 0 {
		state.ManualEVChargingW = state.EVChargingW
	}
	if vehicleFlow.Live {
		state.liveEVChargingW = vehicleFlow.EVChargeW + vehicleFlow.V2XChargeW
	} else {
		state.liveEVChargingW = 0
	}
	state.EVChargingW = state.ManualEVChargingW + state.liveEVChargingW
	// Self (manual) is the plain site-meter controller: EV charging stays in
	// the signal, so the battery chases raw site import/export even when
	// BatteryCoversEV is off. Planner and other manual modes keep the opt-in
	// EV policy. Surplus-only limits Self later, after PI, so charging still
	// follows real meter export while discharge stops at the house load. V2X
	// discharge keeps its old opt-in guard so Self does not fill the home
	// battery from a car by default.
	gridW := rawGridW
	if !state.BatteryCoversEV {
		gridW -= vehicleFlow.V2XDischargeW
	}
	// The car comes before battery charge: charge comes only from what the
	// meter shows left after the car. The car leaves the signal below so
	// the battery never discharges for it.
	chargeGridW := gridW
	state.evUnreportedW = 0
	if state.Mode != ModeSelfConsumption && !state.BatteryCoversEV {
		state.stepUnreportedEV(store, gridW-state.uncoveredEVChargingW())
		gridW -= state.uncoveredEVChargingW()
	}

	// ---- Gather online batteries ----
	// A planner mode keeps the owner's soc_min, with or without a plan.
	ownerFloor := !manualHoldActive && state.Mode.IsPlannerMode()
	reserveSoC := state.dischargeReserveSoC()
	batteries := make([]batteryInfo, 0, len(driverCapacities))
	for name, cap := range driverCapacities {
		r := store.Get(name, telemetry.DerBattery)
		h := store.DriverHealth(name)
		if r == nil || h == nil {
			continue
		}
		soc := 0.0
		lim := state.limits()[name]
		dischargeBlocked, chargeBlocked := batteryDirectionBlocks(r.Data)
		socMissing := r.SoC == nil
		if !socMissing {
			soc = *r.SoC
		} else {
			// Never reported SoC: do not discharge a pack we cannot
			// prove has energy. Charge-from-surplus stays allowed.
			dischargeBlocked = true
		}
		// A configured zero is a hard direction block, not the legacy
		// "use MaxCommandW" sentinel. Feed it into the allocator as well as
		// the clamps so capable siblings receive the blocked battery's share.
		belowOwnerFloor := ownerFloor && soc <= lim.socFloor() || reserveSoC > 0 && soc <= reserveSoC
		dischargeBlocked = dischargeBlocked || lim.dischargeCap() == 0 || belowOwnerFloor
		chargeBlocked = chargeBlocked || lim.chargeCap() == 0 || state.BatteryChargePaused(name)
		batteries = append(batteries, batteryInfo{
			driver:           name,
			capacityWh:       cap,
			currentW:         r.SmoothedW,
			soc:              soc,
			online:           h.CanControl(),
			group:            state.InverterGroups[name],
			maxChargeW:       lim.MaxChargeW,
			maxDischargeW:    lim.MaxDischargeW,
			maxChargeWSet:    lim.MaxChargeWSet,
			maxDischargeWSet: lim.MaxDischargeWSet,
			socMin:           lim.SoCMin,
			socMinSet:        lim.SoCMinSet,
			dischargeBlocked: dischargeBlocked,
			chargeBlocked:    chargeBlocked,
			socMissing:       socMissing,
			belowOwnerFloor:  belowOwnerFloor,
		})
	}
	onlineBats := make([]batteryInfo, 0, len(batteries))
	for _, b := range batteries {
		if b.online {
			onlineBats = append(onlineBats, b)
		}
	}
	state.expireOfflineFuseRelief(onlineBats)
	if len(onlineBats) == 0 {
		publishBatterylessEVFuseBudget(store, state, fuseMaxW)
		state.LastTargets = nil
		return nil
	}
	// Planner slots that are idle/charge-only must not leave an individual
	// battery discharging just because slew anchored from a negative live
	// reading. Plain self_consumption remains the classic grid-zero mode:
	// it may discharge to cover local load and charge from live surplus.
	// A battery boost the charger reports drawing makes the battery cover
	// the house and that car, whatever the plan's slot says (see below the
	// path switch). The plan's no-discharge rails step aside meanwhile.
	// A battery at its reserve has nothing to give: the plan goes on.
	// The live EV reading ends it a tick before the loadpoint's copy does.
	boostCover := false
	if !manualHoldActive && math.Min(state.BatteryBoostEVChargingW, state.EVChargingW) > evActiveThresholdW {
		for _, b := range onlineBats {
			if !b.dischargeBlocked {
				boostCover = true
			}
		}
	}
	planNonDischargeIntent := !manualHoldActive && !boostCover && planHasNonDischargeIntent(state)
	// planner_self gates intentionally NOT in noSelfDischarge — the
	// operator's "never import" floor takes precedence over the
	// planner's slot preference, so discharge to cover load is always
	// allowed when planner_self is the active mode. The other planner
	// modes' non-discharge intent (planner_cheap / planner_arbitrage
	// during charging slots) remains in scope.
	noSelfDischarge := planNonDischargeIntent

	// ---- Sum of battery current power (site-signed) ----
	// Used by both paths: legacy distributors take (currentTotal + correction);
	// energy path computes correction as (desired_total - currentTotal).
	var currentTotal float64
	for _, b := range onlineBats {
		currentTotal += b.currentW
	}
	// Without the car the meter may show export the car is using. Where
	// the battery would charge, it sees the meter with the car instead:
	// it charges only from the surplus after the car, and never turns to
	// discharge for it.
	noCarGridW := gridW
	if gridW < chargeGridW {
		gridW = math.Max(gridW, math.Min(chargeGridW, currentTotal))
	}
	surplus := newSurplusAccounting(rawGridW, gridW, currentTotal, state)

	// passive_arbitrage idle slot + live PV surplus: don't absorb. Forecasts
	// guide FUTURE slots; for the slot we're already in, the live meter is
	// authoritative. The DP picked idle here on purpose — when actual
	// conditions diverge upward in PV (or downward in load) such that the
	// baseline-grid-with-battery-at-zero shows export, sustain the DP's
	// "don't charge" choice rather than letting reactive PI swallow it.
	// baselineGridW removes the batteries' current contribution from the
	// live meter — same shape as planner_self's planned-baseline gate, but
	// computed from telemetry instead of the (possibly-stale) plan.
	// Extended to cover-load discharge slots too (#379 follow-up): a
	// planned-discharge slot whose forecast load doesn't materialise must
	// not turn into "absorb the live PV surplus" via reactive PI on grid=0.
	// Battery stays at 0 in both directions for the slot — neither
	// reactive charge from PV nor force-export discharge.
	arbitrageFamilyIdleLiveExportGate := false
	arbitrageFamilyIdleAbsorbCapPct := 0.0
	if arbitrageFamilyIdleSlot {
		arbitrageFamilyIdleAbsorbCapPct = pvSurplusAbsorbCap(state, currentDirective)
	}
	if arbitrageFamilyIdleSlot || coverLoadDischargeSlot {
		baselineGridW := gridW - currentTotal
		if baselineGridW < -mpc.IdleGateThresholdW && arbitrageFamilyIdleAbsorbCapPct <= 0 {
			arbitrageFamilyIdleLiveExportGate = true
		}
	}
	// CHARGE-direction safeties for planner_self. exportSurplusGate +
	// stale-plan block charge fully; idleGate applies a soft ceiling
	// computed from live PV surplus (handled below, not via this flag).
	// arbitrageFamilyIdleLiveExportGate is the live-grid mirror that
	// extends the same charge-block to planner_passive_arbitrage idle slots.
	noSelfCharge := !manualHoldActive && (plannerSelfExportSurplusGate || plannerSelfNoChargeStalePlan || arbitrageFamilyIdleLiveExportGate)

	// ---- Compute totalCorrection — paths diverge here ----
	var totalCorrection float64
	// meterClampMoveW records the direction of an absolute live-meter
	// correction. Slew may smooth an ordinary request, but it must not move a
	// target back toward the measured output after this clamp has already
	// removed that motion. A non-following battery would otherwise recreate
	// the unsafe command on every tick (#816).
	var meterClampMoveW float64
	switch {
	case manualHoldActive:
		// Drive the aggregate battery toward the operator's setpoint.
		// PI was already reset above; deadband is intentionally skipped
		// so even small setpoints are honoured exactly. Slew, SoC clamps,
		// and the fuse guard still apply downstream.
		target := manualHold.PowerW
		if manualHold.HouseOnly && target < 0 {
			// No more than the house draws, at the top of the dead band as
			// where the battery may not export. The latest meter sample
			// counts too: smoothing shows a load that stopped a tick late.
			house := currentTotal - (gridW - state.GridToleranceW)
			if meterNowW, batteryNowW, live := latestMeterAndFleetW(store, state.SiteMeterDriver, onlineBats); live {
				house = math.Max(house, batteryNowW-(meterNowW-state.GridToleranceW))
			}
			target = math.Max(target, math.Min(house, 0))
			if target > currentTotal && currentTotal < 0 {
				meterClampActive = true
				meterClampMoveW = target - currentTotal
			}
		}
		totalCorrection = target - currentTotal
	case useEnergyPath:
		// Energy-allocation path: plan's slot directive says "this many Wh
		// over this slot". Derive the instantaneous power needed to hit the
		// remaining energy in the remaining time, then pass (target - currentTotal)
		// as the correction the existing distributors expect.
		now := state.now()
		// Slot rollover: new slot → reset the delivered accumulator.
		if !currentDirective.SlotStart.Equal(state.currentDirective.SlotStart) {
			state.currentDirective = currentDirective
			state.slotDelivered = elapsedDirectiveEnergy(currentDirective, now)
			state.lastTickTs = now
		} else {
			// Accumulate energy delivered since the last tick, using live
			// battery telemetry (the truth about what the fleet is doing
			// right now). This lets the formula course-correct when the
			// commanded setpoint couldn't be met.
			dt := now.Sub(state.lastTickTs).Seconds()
			if dt > 0 && dt < 300 { // cap dt at 5min so a long pause doesn't poison accumulator
				state.slotDelivered += currentTotal * dt / 3600.0
			}
			state.lastTickTs = now
			// A reactive replan can shrink the slot's energy budget while
			// the accumulator already overshot the new (smaller) target —
			// e.g. live PV/load drift triggers replan that decides the
			// remaining slot should stop discharging, but slotDelivered
			// already exceeds the new BatteryEnergyWh. Without capping,
			// remainingWh flips sign and the dispatch tries to "buy back"
			// the discharge — exactly the trade the planner avoided.
			// Cap so remainingWh = 0 (idle for the rest of the slot)
			// instead of going positive (charge during a discharge slot).
			state.currentDirective.BatteryEnergyWh = currentDirective.BatteryEnergyWh
			state.currentDirective.SlotEnd = currentDirective.SlotEnd
			if currentDirective.BatteryEnergyWh < 0 && state.slotDelivered < currentDirective.BatteryEnergyWh {
				state.slotDelivered = currentDirective.BatteryEnergyWh
			}
			if currentDirective.BatteryEnergyWh > 0 && state.slotDelivered > currentDirective.BatteryEnergyWh {
				state.slotDelivered = currentDirective.BatteryEnergyWh
			}
			// Mirror cap for the GROW-budget case: a mid-slot replan that
			// raises the slot's energy budget (e.g. peak-price reactive
			// replan late in a low-discharge slot) makes the old
			// slotDelivered look "behind" by a large margin, and
			// remainingWh × 3600 / remainingS demands catastrophic
			// catch-up power (>> slot avg, clamped to MaxDischargeW).
			// Observed on .139 2026-05-17: slot avg in plan was −900 W
			// but dispatch held −9000 W for 70 s near slot-end after a
			// mid-slot replan; battery hit its inverter limit.
			//
			// Rebase slotDelivered toward "expected at new pace" so the
			// catch-up rate stays close to slot average. The new plan is
			// treated as if it had been active since slot start, scaled
			// by elapsed fraction. Only applied when the actual delivery
			// is BEHIND the expected pace (catch-up direction); when
			// ahead, the asymmetric cap above already handles it.
			slotH := currentDirective.SlotEnd.Sub(currentDirective.SlotStart).Seconds() / 3600.0
			if slotH > 0 {
				elapsedH := now.Sub(currentDirective.SlotStart).Seconds() / 3600.0
				if elapsedH > 0 && elapsedH < slotH {
					expectedDelivered := (elapsedH / slotH) * currentDirective.BatteryEnergyWh
					if currentDirective.BatteryEnergyWh < 0 && state.slotDelivered > expectedDelivered {
						state.slotDelivered = expectedDelivered
					}
					if currentDirective.BatteryEnergyWh > 0 && state.slotDelivered < expectedDelivered {
						state.slotDelivered = expectedDelivered
					}
				}
			}
		}
		remainingWh := currentDirective.BatteryEnergyWh - state.slotDelivered
		remainingS := currentDirective.SlotEnd.Sub(now).Seconds()
		var targetTotalW float64
		if remainingS > 0.5 {
			targetTotalW = remainingWh * 3600.0 / remainingS
		}
		// Grid target is a pure observation on this path — useful for UI
		// + legacy API, not driving PI. Use SetGridTarget so both
		// GridTargetW *and* PI.Setpoint move to 0 in lockstep: if the
		// operator later switches out of a planner mode, the legacy
		// path's PI.Update would otherwise compute error against a
		// stale setpoint while deadband/error checks use the synced
		// GridTargetW, producing wrong corrections.
		state.SetGridTarget(0)
		state.PI.Reset()

		// With BatteryCoversEV off, discharge stops at the house. Idle
		// charger noise under evActiveThresholdW must not trip this, or
		// an evening discharge is pinned to the house. The planner's
		// NoBatteryToEV rule uses the same split.
		var plannedLoadpointEnergyWh float64
		for _, wh := range currentDirective.LoadpointEnergyWh {
			if wh > 0 {
				plannedLoadpointEnergyWh += wh
			}
		}
		surplusOnlyPlannedEV := state.EVSurplusOnlyReserveW > 0 && plannedLoadpointEnergyWh > 0
		uncoveredEVW := state.uncoveredEVChargingW()
		if ((!state.BatteryCoversEV && uncoveredEVW > evActiveThresholdW) || surplusOnlyPlannedEV) && targetTotalW < 0 {
			// Protected grid excludes only unauthorised vehicle interactions.
			// A per-loadpoint lease may cover its own live watts, while other
			// EV draw and every V2X export stay outside stationary-battery
			// dispatch. The legacy site-wide toggle preserves its old scope.
			protectedGridW := rawGridW - uncoveredEVW - vehicleFlow.V2XDischargeW
			reactiveTotal := currentTotal - protectedGridW
			if targetTotalW < reactiveTotal {
				targetTotalW = reactiveTotal
			}
		}

		// Surprise export can charge the battery. It never reverses a
		// discharge plan, and the EV reserve below may take it back.
		absorbCapPct := pvSurplusAbsorbCap(state, currentDirective)
		if absorbCapPct > 0 && targetTotalW >= 0 {
			threshold := state.PVSurplusAbsorbThresholdW
			if threshold <= 0 {
				threshold = 100
			}
			headroomW := pvSurplusAbsorbHeadroomW(onlineBats, absorbCapPct, remainingS)
			if headroomW > 0 {
				// Grid level if dispatch ran the plan as-is.
				projectedGridW := gridW + (targetTotalW - currentTotal)
				extraExportW := unexpectedExportBeyondPlanW(projectedGridW, currentDirective)
				if extraExportW > threshold {
					addW := extraExportW
					if addW > headroomW {
						addW = headroomW
					}
					targetTotalW += addW
				}
			}
		}

		// Leave PV for a surplus-only EV. A planned import of at least
		// 100 W keeps its charge. Discharge is left alone.
		deliberateGridCharge := currentDirective.HasPlannedGridW && currentDirective.PlannedGridW >= 100
		if state.EVSurplusOnlyReserveW > 0 && targetTotalW > 0 && !deliberateGridCharge {
			ceiling := surplus.chargeCeilingAfterEVReserveW()
			if targetTotalW > ceiling {
				targetTotalW = ceiling
			}
		}
		// The car before battery charge: a charge the plan makes from PV
		// takes only the surplus the car leaves.
		pvCharge := currentDirective.HasPlannedGridW && !deliberateGridCharge
		if targetTotalW > 0 && pvCharge && gridW > noCarGridW {
			targetTotalW = math.Min(targetTotalW, currentTotal-gridW)
		}

		// Charge slots only. If PV drops, the energy budget would hold the
		// planned charge on grid import until the replan, about 10 minutes
		// later. Export slots stay open: backing off would undo the sale.
		// Below 100 W is meter noise.
		// A slot that buys its charge keeps it: the house drawing more than
		// its forecast does not change the price the plan chose to pay. The
		// fuse and the hour's import limit still cut it below. Where the
		// import counts toward a peak-power tariff, more import than planned
		// can set a new peak, so that slot backs off too.
		backsOff := currentDirective.HasPlannedGridW && (!deliberateGridCharge || currentDirective.PeakTariff)
		if backsOff && targetTotalW > 0 {
			const planGridDeadband = 100.0
			// As before the car came first, the projection leaves out the
			// car the battery does not cover, while the plan's grid counts
			// the car it planned. The car's draw never starts this
			// back-off.
			projectedGridW := noCarGridW + (targetTotalW - currentTotal)
			gridErr := projectedGridW - currentDirective.PlannedGridW
			if gridErr > planGridDeadband {
				adjusted := targetTotalW - gridErr
				// A planned grid charge must not flip to discharge. A surplus-soak
				// slot may. Operator report 2026-05-30.
				if adjusted < 0 && !coverLoadChargeSlot(state, currentDirective) {
					adjusted = 0
				}
				targetTotalW = adjusted
			}
		}

		totalCorrection = targetTotalW - currentTotal
	default:
		// Legacy PI-on-grid-target path. Used by:
		//   - manual modes (self_consumption, peak_shaving)
		//   - planner_self (the "participate reactively" branch — idle-gate
		//     already handled above)
		//   - planner_cheap / planner_arbitrage when UseEnergyDispatch=false

		// A battery doing what a limit forbids. The deadband exit below
		// and the held-meter exit both fall through to cut it.
		batteryBreaksLimit := (noSelfDischarge && anyBatteryDischarging(onlineBats)) ||
			anyExplicitZeroDischargeViolation(onlineBats) ||
			anyBelowOwnerFloorDischarging(onlineBats, state.PrevTargets) ||
			anyAtHardFloorDischarging(onlineBats, state.PrevTargets) ||
			anyBlockedBatteryCharging(onlineBats, noSelfCharge)

		// The PI acts on the meter alone. A held sample carries no new
		// error, so hold the targets and do not integrate it again. When
		// a battery breaks a limit, skip the PI with no correction; the
		// clamps, holdTowardZero and the safety pipeline then cut it.
		if meterHeld {
			if !batteryBreaksLimit {
				return fuseSaverEarlyExit(store, state, driverCapacities, fuseMaxW)
			}
			totalCorrection = 0
			break
		}

		// Surplus-only EV reserve (legacy/reactive path): when an EV
		// under a surplus_only loadpoint is connected, bias the grid
		// signal so the PI leaves `reserveRemaining` of export untouched
		// for the EV. Without this, the PI drives gridW→0 by absorbing
		// every kW of surplus into the battery and the EV controller
		// (which polls a separate surplus number) sees nothing left to
		// claim — flap mode. The bias is only applied to the self-
		// consumption flavour: PeakShaving has its own peak-relative
		// error, and Charge is out of scope for surplus-only semantics.
		//
		// Three regions:
		//   gridW < -reserveRemaining: exporting MORE than the reserve.
		//     Bias so PI absorbs only the excess (export beyond reserve).
		//     biasedGridW = gridW + reserveRemaining (still negative).
		//   -reserveRemaining <= gridW <= 0: exporting within the reserve.
		//     Idle the battery — let the EV claim the export. biasedGridW=0.
		//   gridW > 0: importing. Unchanged — battery still covers
		//     household imports normally (the EV isn't drawing on
		//     surplus_only, so there's no double-counting concern).
		// A naive bias of `gridW + reserve` over the whole range would
		// flip sign in the within-reserve band and tell the PI to
		// DISCHARGE battery into the EV's reserved export space — the
		// opposite of what we want.
		biasedGridW := gridW
		// Only bias the grid signal (hold export back for the EV) when the EV
		// can actually use the reserve. When it can't — stopped AND surplus
		// below its start power — leave biasedGridW = gridW so the PI sees the
		// real export and the home battery absorbs the surplus instead of
		// reserving it for an EV that can't take it. Mirrors the charge
		// ceiling's evCanUseReserve() release so both hold-backs lift together.
		if state.EVSurplusOnlyReserveW > 0 && effectiveMode == ModeSelfConsumption &&
			surplus.evCanUseReserve() {
			reserveRemaining := surplus.evReserveRemainingW
			if gridW < -reserveRemaining {
				biasedGridW = gridW + reserveRemaining
			} else if gridW < 0 {
				biasedGridW = 0
			}
			// gridW >= 0: leave biasedGridW = gridW (import behavior).
		}

		// Self-consumption follows the live grid target only. Fixed-window
		// import/export energy is observed separately by the API; accumulated
		// import must never lower this target and cause battery-fed export.
		activeGridTargetW := noExportGridAimW(state, currentTotal, biasedGridW, state.GridTargetW)

		var errW float64
		switch effectiveMode {
		case ModePeakShaving:
			// Only act when grid import exceeds peak_limit. Allow any amount of
			// export, allow import up to peak_limit.
			if gridW > state.PeakLimitW {
				errW = gridW - state.PeakLimitW
			} else if gridW < 0 {
				errW = gridW // exporting → charge with surplus
			} else if state.holdLeftover {
				// Nothing to do here, yet the battery still runs at the
				// power a hold left it at: back to rest.
				errW = currentTotal
			} else if chargeGridW > 0 && currentTotal > 0 && state.EVChargingW > evActiveThresholdW {
				// The car before battery charge: the site imports while
				// the car and the battery both charge. Take the charge
				// down by the import, to 0 at most; under the peak limit
				// the battery does not discharge.
				errW = math.Min(chargeGridW, currentTotal)
			} else {
				errW = 0
			}
			// What the battery does is this mode's own once it is at rest,
			// shaves the peak or takes the surplus.
			if math.Abs(currentTotal) < state.GridToleranceW ||
				(gridW > state.PeakLimitW && currentTotal < 0) || (gridW < 0 && currentTotal > 0) {
				state.holdLeftover = false
			}
		default:
			errW = biasedGridW - activeGridTargetW
		}

		// Deadband only applies to the legacy path — the energy formula
		// produces small corrections naturally when close to target.
		// Surplus-only EV reserve override: when reserve is active, do
		// NOT short-circuit on small error. The bias above can collapse
		// the error to zero in the within-reserve band, but the battery
		// might be running on a stale higher setpoint from before the
		// reserve kicked in. Returning nil here would leave the battery
		// stuck at that previous level, defeating the whole point of
		// the reserve. Falling through forces a fresh dispatch that
		// drives the battery toward 0 (or the post-PI cap below).
		//
		// The charge-side clause is the mirror of the discharge one on
		// the line above it, and it is here for the same reason: a
		// small grid error can be small BECAUSE the battery is doing
		// the forbidden thing. An idle arbitrage slot over a 2 kW PV
		// surplus reads -50 W at the meter while the battery absorbs
		// the other 2000 W; the error stays inside the deadband for as
		// long as the violation lasts, and no tick ever reaches
		// floorBlockedCharge to stop it. Falling through issues the 0 W
		// the block already decided. Gated on a battery MEASURED
		// charging, not on the block alone, so a tick with nothing to
		// withdraw stays quiet and no driver is handed a command it
		// could refuse. Safety does not thin out on this path: the
		// full pipeline ends in the same forceFuseDischarge the
		// early exit's fuse-saver would have run.
		surplusActive := state.EVSurplusOnlyReserveW > 0 && effectiveMode == ModeSelfConsumption
		if !surplusActive && math.Abs(errW) < state.GridToleranceW && !batteryBreaksLimit {
			// A small grid error is not a statement that the site is
			// safe. errW compares one aggregate number against one
			// aggregate target; two protections bind on numbers this
			// check never reads — an operator tariff ceiling below the
			// grid target, and a single phase over the breaker while
			// the three-phase sum sits still. Leaving here without the
			// fuse-saver skipped both, so a site inside the deadband
			// had no per-phase protection at all. Idle and holdoff
			// already do this; this exit was the one that did not.
			return fuseSaverEarlyExit(store, state, driverCapacities, fuseMaxW)
		}

		// Outer PI — drives total correction we want across all batteries.
		// Site convention: gridW positive = too much import. Modes that may
		// discharge ask batteries for negative power; planner idle/charge
		// slots floor that negative target to 0 below.
		// PI setpoint = activeGridTargetW, measurement = gridW.
		// For PeakShaving we feed a slightly different measurement so the same PI works.
		var piMeasurement float64
		if effectiveMode == ModePeakShaving {
			piMeasurement = state.GridTargetW + errW
		} else {
			piMeasurement = biasedGridW
		}
		prevPISetpoint := state.PI.Setpoint
		if effectiveMode != ModePeakShaving {
			state.PI.Setpoint = activeGridTargetW
		}
		out := state.PI.Update(piMeasurement)
		state.PI.Setpoint = prevPISetpoint
		totalCorrection = out.Output

		// The live error sets magnitude. idealTarget is currentTotal - errW.
		// A move the wrong way is integrator windup: hold and decay.
		// On 2026-05-25 that windup lasted about 3 minutes after sunrise.
		// Capping by errW alone stuck the battery at the current error
		// whenever house load exceeded it (PR #276).
		targetTotal := currentTotal + totalCorrection
		idealTarget := currentTotal - errW
		// correctionDir = sign(targetTotal − currentTotal); needs to
		// match sign(idealTarget − currentTotal) = sign(−errW). When
		// they disagree, PI is moving the wrong way (windup). Use a
		// small epsilon so PI noise near zero doesn't classify as
		// "wrong direction".
		const wrongDirEpsW = 1.0
		correctionDir := targetTotal - currentTotal
		var allowed float64
		switch {
		case errW > 0 && correctionDir > wrongDirEpsW:
			// Importing but PI wants to charge — wrong-direction windup.
			allowed = currentTotal
			// Actively unwind the integral. Without this the integral
			// stays load-bearing in the wrong direction across every
			// subsequent cycle and the controller is "stuck" until the
			// next opposite-signed error happens to drain it naturally
			// — that took ~3 min during the 2026-05-25 morning sunrise
			// after the prior evening's mode-switch windup. Decay to
			// half each cycle the clamp fires.
			state.PI.DecayIntegral(0.5)
		case errW < 0 && correctionDir < -wrongDirEpsW:
			// Exporting but PI wants to discharge — wrong-direction windup.
			allowed = currentTotal
			state.PI.DecayIntegral(0.5)
		case errW > 0 && targetTotal < idealTarget:
			// Importing: discharge needed. PI wants more than will land
			// us on target — cap so we don't punch through into export.
			allowed = idealTarget
		case errW < 0 && targetTotal > idealTarget:
			// Exporting: charge needed. PI wants more than will land us
			// on target — cap so we don't punch through into import.
			allowed = idealTarget
		default:
			allowed = targetTotal
		}
		// A battery that may not export cuts a discharge that exports, in
		// one tick and past the slew limit. The PI moves half the error a
		// tick and the slew limit, 500 W a tick from the setup guide, so
		// each drop in house load sold battery energy for half a minute.
		// The cut reads the latest samples: smoothing shows about three
		// quarters of a step on its first sample, and a meter polled once
		// a tick, as a Pixii is, showed a drop in full on the third. The
		// same floor keeps the next ticks, while the smoothed values catch
		// up, from raising the discharge again.
		//
		// The cut takes only export the meter itself shows. The signal
		// leaves out a car the battery does not cover; a discharge that
		// feeds that car keeps its ramp, which after a restart holds a
		// phase under the fuse while the car rises. The cut adds import
		// up to the grid target and stops at 0 W: charging from surplus
		// keeps the PI and the slew limit.
		if meterNowW, batteryNowW, live := latestMeterAndFleetW(store, state.SiteMeterDriver, onlineBats); live &&
			state.Mode.batteryMayNotExport() && effectiveMode == ModeSelfConsumption &&
			errW < 0 && currentTotal < 0 {
			liveErrW := errW + meterNowW - rawGridW
			meterErrW := meterNowW - activeGridTargetW
			floorW := batteryNowW - math.Max(liveErrW, meterErrW)
			allowed = math.Max(allowed, math.Min(floorW, 0))
		}
		if allowed != targetTotal {
			meterClampActive = true
			meterClampMoveW = allowed - currentTotal
			// Holding the grid at its target is normal operation, not a
			// fault: report when the clamp engages and keep the per-tick
			// detail at debug level.
			level := slog.LevelDebug
			if !state.meterClampLogged {
				level = slog.LevelInfo
			}
			slog.Log(context.Background(), level, "dispatch: meter clamp reduced battery target",
				"requested_total_w", targetTotal,
				"clamped_total_w", allowed,
				"ideal_target_w", idealTarget,
				"grid_w", gridW,
				"grid_target_w", activeGridTargetW,
				"err_w", errW,
				"current_total_w", currentTotal,
				"deadband_w", state.GridToleranceW,
				"mode", string(effectiveMode))
		}
		totalCorrection = allowed - currentTotal
		// The house alone has surplus, so a discharge would feed the
		// car. Stop it now rather than over several PI steps.
		if gridW > noCarGridW && currentTotal+totalCorrection < 0 {
			totalCorrection = -currentTotal
		}

		// Surplus-only EV reserve cap: stack on top of the meter clamp.
		// Mirror the energy-path cap so the battery target on the
		// legacy/reactive path also respects the EV reserve. The PI bias
		// above tries to steer the integrator the right way, but PI
		// windup, deadband interaction, and the slow integrator unwind
		// would otherwise leave the battery on a stale charge command
		// for tens of seconds — long enough to starve the EV. The meter
		// clamp above caps "don't overshoot GridTargetW"; this cap is
		// tighter when EV reserve is active: "don't charge past
		// pvSurplus minus reserveRemaining" so the EV's promised PV
		// slice stays unspent.
		if surplusActive {
			targetTotal2 := currentTotal + totalCorrection
			if targetTotal2 > 0 {
				ceiling := surplus.chargeCeilingAfterEVReserveW()
				if targetTotal2 > ceiling {
					totalCorrection = ceiling - currentTotal
				}
			} else if targetTotal2 < 0 && state.Mode == ModeSelfConsumption {
				// Self sees the raw meter, but surplus-only must not turn its EV
				// import into home-battery discharge. Exclude only the protected
				// EV draw: house load and regular EVs remain coverable. If PV
				// already covers those loads, stop at idle.
				coverableGridW := gridW - state.EVSurplusOnlyChargingW
				maxDischargeTargetW := currentTotal - coverableGridW
				if maxDischargeTargetW > 0 {
					maxDischargeTargetW = 0
				}
				if targetTotal2 < maxDischargeTargetW {
					totalCorrection = maxDischargeTargetW - currentTotal
				}
			} else if targetTotal2 < 0 && gridW <= 0 {
				// No-discharge floor: while the EV reserve is active the
				// battery must never DISCHARGE into an exporting/balanced grid
				// — that only drains the pack to grid (observed: PI windup +
				// the reserve bias drove a 7.5 kW discharge exporting ~4 kW
				// while PV was <1 kW). Fires only when gridW <= 0; household-
				// import load coverage (gridW > 0) is left untouched, so this
				// never blocks the battery from covering house load — only
				// discharge-to-export. NOT gated on evCanUseReserve: the drain
				// must be caught whenever the reserve is active. The CHARGE
				// side (battery absorbs surplus the EV can't use) is handled
				// separately by the bias/ceiling evCanUseReserve release.
				totalCorrection = -currentTotal
			}
		}
		if noSelfDischarge {
			targetTotal2 := currentTotal + totalCorrection
			if targetTotal2 < 0 {
				totalCorrection = -currentTotal
			}
		}
		if noSelfCharge {
			targetTotal2 := currentTotal + totalCorrection
			if targetTotal2 > 0 {
				totalCorrection = -currentTotal
			}
		}
		// planner_self idle slot: cap charge to the threshold-filtered
		// PV surplus. Reactive PI may have commanded any positive
		// number from live near-balanced grid noise — only allow
		// absorption when there's genuine surplus that the planner
		// would also have chosen to capture. Discharge stays unconstrained
		// so live import is still covered.
		if plannerSelfIdleGate {
			chargeCeiling := plannerSelfIdleDesiredTotal(surplus, state)
			targetTotal2 := currentTotal + totalCorrection
			if targetTotal2 > chargeCeiling {
				totalCorrection = chargeCeiling - currentTotal
			}
		}
		// Economically replaceable arbitrage idle slot: unlike the default
		// idle gate, allow reactive PI to absorb a genuine live PV surplus,
		// but never beyond the energy-derived SoC cap the plan supplied. The
		// same branch still permits discharge when live load is importing.
		if arbitrageFamilyIdleSlot && arbitrageFamilyIdleAbsorbCapPct > 0 {
			threshold := state.PVSurplusAbsorbThresholdW
			if threshold <= 0 {
				threshold = 100
			}
			chargeCeiling := unexpectedIdleExportBeyondPlanW(surplus, currentDirective, threshold)
			remainingS := currentDirective.SlotEnd.Sub(state.now()).Seconds()
			headroomW := pvSurplusAbsorbHeadroomW(onlineBats, arbitrageFamilyIdleAbsorbCapPct, remainingS)
			if chargeCeiling > headroomW {
				chargeCeiling = headroomW
			}
			targetTotal2 := currentTotal + totalCorrection
			if targetTotal2 > chargeCeiling {
				totalCorrection = chargeCeiling - currentTotal
			}
		}
	}

	// Battery boost: discharge at least down to grid zero for the house and
	// the boosted car. gridW leaves out car draw the boost does not cover,
	// so the battery never exports for it. A plan that discharges further
	// keeps its target on the energy path; reserve, limits and the fuse
	// apply downstream. A battery that may not export aims at the top of
	// its dead band instead of 0 W, as the reactive path does, and covers
	// no more than the latest meter sample shows: smoothing shows a car
	// that stopped a tick or two late.
	//
	// The plan's reactive controller moves from the battery's live output,
	// so after the car slows or stops it eased down from the boost's
	// discharge by about 1 kW a tick, exporting the rest. During a boost and
	// for boostCoverHold after the car stops, a planner mode's reactive path
	// goes straight to its grid target instead; the energy path sets an
	// absolute target. Meanwhile a cut of discharge passes the slew limit,
	// as the meter clamp's does, so the battery follows the car down as
	// fast as the target moves. More discharge keeps the ramp.
	if boostCover {
		state.boostCoverUntil = tickAt.Add(boostCoverHold)
	}
	if !manualHoldActive && tickAt.Before(state.boostCoverUntil) {
		target := currentTotal + totalCorrection
		boostAimW := noExportGridAimW(state, currentTotal, gridW, 0)
		gridAimW := noExportGridAimW(state, currentTotal, gridW, state.GridTargetW)
		newTarget := target
		if boostTotal := currentTotal - (gridW - boostAimW); boostCover && target > boostTotal {
			newTarget = boostTotal
			if meterNowW, batteryNowW, live := latestMeterAndFleetW(store, state.SiteMeterDriver, onlineBats); live &&
				state.Mode.batteryMayNotExport() {
				newTarget = math.Max(newTarget, math.Min(batteryNowW-(meterNowW-boostAimW), target))
			}
		} else if gridTotal := currentTotal - (gridW - gridAimW); !useEnergyPath &&
			state.Mode.IsPlannerMode() && target < gridTotal {
			newTarget = gridTotal
		}
		totalCorrection = newTarget - currentTotal
		if newTarget > currentTotal && currentTotal < 0 {
			meterClampActive = true
			meterClampMoveW = totalCorrection
		}
	}

	// Share the site ceiling between EV and battery charge. An accepted
	// EV plan reserves its demand before optional battery charge, including
	// while the car ramps up. Unscheduled EV draw retains proportional sharing.
	// Infer house net power from measured EV draw, never from planned demand.
	// The ceiling gives up the worst phase's imbalance: a charger's own load
	// balancer cuts the car on that phase while the total still fits.
	state.FuseEVMaxW = 0
	state.FuseSaturated, state.FuseSaturatedByImport = false, false
	plannedEVW := scheduledEVPowerW(state)
	evInMeterW := state.evInMeterW()
	if fuseMaxW > 0 && math.Max(evInMeterW, plannedEVW) > 0 {
		// Use the effective import ceiling (fuse minus safety margin,
		// or the hour's import limit when tighter) so PeakImportCeilingW
		// throttles the EV through the same surface as the fuse. Steady-state
		// with peak active and BatteryCoversEV=false: the EV settles
		// at this scaled rate; the battery's transient discharge to
		// bridge the ramp-down is handled by forceFuseDischarge below.
		ceilingW := state.phaseImportCeilingW(fuseMaxW, siteMeter)
		targetTotal := currentTotal + totalCorrection
		B := math.Max(0, targetTotal)
		Bn := math.Min(0, targetTotal)
		E := math.Max(evInMeterW, plannedEVW)
		H := rawGridW - currentTotal - evInMeterW
		projectedGrid := H + targetTotal + E
		if projectedGrid > ceilingW && (B+E) > 0 {
			if plannedEVW > 0 {
				// A timed EV goal takes its share before optional battery charge.
				available := evHeadroomW(ceilingW, rawGridW-currentTotal+Bn, evInMeterW)
				state.FuseEVMaxW = math.Min(E, available)
				newBattery := Bn + math.Min(B, math.Max(0, available-state.FuseEVMaxW))
				totalCorrection = newBattery - currentTotal
			} else {
				scale := math.Max(0, math.Min(1, (ceilingW-H-Bn)/(B+E)))
				totalCorrection = Bn + B*scale - currentTotal
				state.FuseEVMaxW = E * scale
			}
			state.FuseSaturated, state.FuseSaturatedByImport = true, state.importLimitSets(ceilingW)
		}
	}

	// ---- Per-group PV surplus for DC-local charge routing (#143) ----
	// Empty when no drivers carry an inverter-group tag → distributeProportional
	// falls through to its capacity-only split (today's behavior).
	groupPV := map[string]float64{}
	if len(state.InverterGroups) > 0 {
		for _, r := range store.ReadingsByType(telemetry.DerPV) {
			h := store.DriverHealth(r.Driver)
			if h == nil || !h.IsOnline() {
				continue
			}
			group := state.InverterGroups[r.Driver]
			if group == "" {
				continue // untagged PV: no locality signal, treat as AC-bus
			}
			if r.SmoothedW >= 0 {
				continue // not generating right now
			}
			// PV is site-signed (negative = generating). Magnitude = surplus
			// potentially routable DC-direct to the same-group battery.
			groupPV[group] += -r.SmoothedW
		}
	}

	// ---- Distribute across batteries ----
	var raw []DispatchTarget
	if manualHoldActive && manualHold.Driver != "" {
		raw = distributeScopedManualHold(onlineBats, manualHold.Driver, currentTotal+totalCorrection)
	} else if allocated, ok := distributePlannedStorages(state, onlineBats, currentTotal+totalCorrection, manualHoldActive); ok {
		raw = allocated
	} else {
		switch effectiveMode {
		case ModeSelfConsumption, ModePeakShaving:
			raw = distributeProportional(onlineBats, totalCorrection, groupPV)
		}
	}

	// ---- Slew rate limit per driver ----
	//
	// Slew FROM the battery's actual measured output (SmoothedW), not
	// from the previous command. When the battery can't meet a command
	// (e.g. SoC at min and commanded to discharge, SoC at max and
	// commanded to charge, or driver offline), the command stays pinned
	// far from reality. Using the stored command as the slew anchor then
	// forces `|target - stale_command| / slew_rate` cycles of ramping
	// before the direction reverses — a 5 kW stale command with a 500
	// W/cycle slew at 5 s interval means 50 s of wasted export before
	// the surplus-absorb starts.
	//
	// Using actual-smoothed-W is the truth about where the battery is,
	// and lets the dispatch pivot immediately when the setpoint reverses.
	// Falls back to the previous command if no reading is available
	// (driver just started, or stale telemetry).
	slewPoints := make([]slewFleetPoint, 0, len(raw))
	for i := range raw {
		preSlewTarget := raw[i].TargetW
		anchor, hasAnchor := state.PrevTargets[raw[i].Driver]
		if r := store.Get(raw[i].Driver, telemetry.DerBattery); r != nil {
			anchor = r.SmoothedW
			hasAnchor = true
		}
		if !hasAnchor {
			slewPoints = append(slewPoints, slewFleetPoint{
				index: i,
				liveW: preSlewTarget, preSlewW: preSlewTarget, ordinaryW: preSlewTarget,
			})
			continue
		}
		point := slewFleetPoint{
			index: i,
			liveW: anchor, preSlewW: preSlewTarget, ordinaryW: preSlewTarget,
		}
		// Planned PV-export slots are explicitly trying to stop battery
		// motion and let the surplus cross the meter. Slew-limiting that
		// stop keeps a charging battery absorbing PV for multiple control
		// cycles, which visibly violates the smart self-consumption plan.
		// A direct move to 0 W is safe here: it only removes battery load /
		// discharge, and the fuse overflow guard below can still force
		// discharge if the site actually needs it.
		scopedSiblingStanddown := manualHoldActive && manualHold.Driver != "" && raw[i].Driver != manualHold.Driver
		if (plannerSelfExportSurplusGate || scopedSiblingStanddown ||
			(manualHoldActive && math.Abs(manualHold.PowerW) < 1)) &&
			math.Abs(raw[i].TargetW) < 1 {
			raw[i].TargetW = 0
			point.ordinaryW = 0
			slewPoints = append(slewPoints, point)
			continue
		}
		// Slew limiter is opt-out. Both inverter families ramp internally;
		// disabling the external slew lets PI's computed target reach the
		// inverter in one cycle, which the inverter then ramps at its own
		// safe rate. Saves the windup-recovery delay we observed on
		// 2026-05-25.
		//
		// A non-positive rate is the same instruction. It cannot be a ramp
		// limit: the anchor is the battery's measured power, so a 0 W/cycle
		// budget snaps every target back to what the battery is already
		// doing and the site holds that power for good. Settings → Control
		// offers a bare "Slew rate (W/cycle)" number field with no
		// slew_enabled toggle beside it, so 0 is the obvious way to ask for
		// "no limit" — and POST /api/config does not run applyDefaults, so
		// the 0 reaches the controller as written.
		if !state.SlewEnabled || state.SlewRateW <= 0 {
			slewPoints = append(slewPoints, point)
			continue
		}
		delta := raw[i].TargetW - anchor
		if math.Abs(delta) > state.SlewRateW {
			sign := 1.0
			if delta < 0 {
				sign = -1.0
			}
			raw[i].TargetW = anchor + sign*state.SlewRateW
			point.ordinaryW = raw[i].TargetW
			// The meter clamp above chose an absolute correction from the
			// same live reading used as this slew anchor. Start by snapping
			// a command that reopens the side the clamp removed. The fleet
			// projection below restores only the watts needed when several
			// local snaps would cross the aggregate target.
			if meterClampMoveW < 0 && raw[i].TargetW > preSlewTarget {
				raw[i].TargetW = preSlewTarget
			} else if meterClampMoveW > 0 && raw[i].TargetW < preSlewTarget {
				raw[i].TargetW = preSlewTarget
			}
			raw[i].Clamped = true
		}
		slewPoints = append(slewPoints, point)
	}
	if meterClampActive {
		raw = projectSlewToFleetClamp(raw, slewPoints)
	}

	// ---- Re-clamp after slew ----
	// The slew anchor is the battery's actual output (SmoothedW). If the
	// battery was already beyond its per-command cap (e.g. after a
	// manual restart, external control, or driver returning an out-of-range
	// reading), the slewed target inherits the overshoot. Re-apply the
	// per-driver cap (DriverLimits, falling back to MaxCommandW) so we
	// never issue a command outside safe bounds.
	raw = clampTargetsToPowerLimits(raw, state.limits())
	if meterHeld {
		raw = holdTowardZero(raw, state.PrevTargets)
	}

	// ---- Fuse guard (bidirectional, #145) ----
	return applyDispatchSafetyPipeline(raw, store, state, driverCapacities, fuseMaxW, dispatchSafetyOptions{
		manualHoldActive:  manualHoldActive,
		boostCover:        boostCover,
		noSelfDischarge:   noSelfDischarge,
		noSelfCharge:      noSelfCharge,
		chargeBlocked:     chargeBlockedDrivers(onlineBats),
		floorBlocked:      belowOwnerFloorDrivers(onlineBats),
		updatePrevTargets: true,
		recordDispatch:    true,
	})
}

type slewFleetPoint struct {
	index     int
	liveW     float64
	preSlewW  float64
	ordinaryW float64
}

// projectSlewToFleetClamp keeps a per-driver safety snap from crossing the
// aggregate live-meter target. Mixed fleets can need opposite per-driver
// moves while their total moves in one direction. Snapping every driver to
// its own allocation can then carry the sum past the upstream target even
// though each command is locally between its live value and target.
//
// Restore only enough of the ordinary slew vector to land on the nearest
// fleet boundary. Interpolation follows each driver's ordinary slew by the
// same fraction, so input order cannot change the allocation. Both endpoints
// lie inside each driver's live-to-target interval, so the result does too.
func projectSlewToFleetClamp(targets []DispatchTarget, points []slewFleetPoint) []DispatchTarget {
	if len(targets) == 0 || len(points) == 0 {
		return targets
	}
	var liveTotalW, preSlewTotalW, targetTotalW float64
	for _, point := range points {
		liveTotalW += point.liveW
		preSlewTotalW += point.preSlewW
		targetTotalW += targets[point.index].TargetW
	}
	lowerW := math.Min(liveTotalW, preSlewTotalW)
	upperW := math.Max(liveTotalW, preSlewTotalW)
	const epsilonW = 1e-6
	if targetTotalW >= lowerW-epsilonW && targetTotalW <= upperW+epsilonW {
		return targets
	}
	boundaryW := lowerW
	if targetTotalW > upperW {
		boundaryW = upperW
	}

	var ordinaryTotalW float64
	for _, point := range points {
		ordinaryTotalW += point.ordinaryW
	}
	denominatorW := ordinaryTotalW - targetTotalW
	fraction := 0.0
	useEndpoint := math.Abs(denominatorW) <= epsilonW
	if !useEndpoint {
		fraction = (boundaryW - targetTotalW) / denominatorW
		useEndpoint = fraction < 0 || fraction > 1
	}
	if useEndpoint {
		// Defensive fallback: the ordinary vector should bracket the fleet
		// boundary. If another safety stage changes that relation, the live or
		// pre-slew endpoint whose sum is the boundary remains a valid projection.
		fraction = 1
	}
	for _, point := range points {
		currentW := targets[point.index].TargetW
		restoreW := point.ordinaryW
		if useEndpoint {
			if math.Abs(boundaryW-liveTotalW) <= epsilonW {
				restoreW = point.liveW
			} else {
				restoreW = point.preSlewW
			}
		}
		targets[point.index].TargetW = currentW + fraction*(restoreW-currentW)
		targets[point.index].Clamped = true
	}
	return targets
}

// chargeBlockedDrivers is the set of online batteries that told us this tick
// they cannot charge. distributeProportional already parks them at 0; this
// carries the same fact past the slew limiter, which anchors on measured
// power and knows nothing about capability.
func chargeBlockedDrivers(bats []batteryInfo) map[string]bool {
	var out map[string]bool
	for _, b := range bats {
		if !b.chargeBlocked {
			continue
		}
		if out == nil {
			out = make(map[string]bool, len(bats))
		}
		out[b.driver] = true
	}
	return out
}

// belowOwnerFloorDrivers is the set of online batteries at or under the
// owner SoC floor. Slew anchors on measured power and would hand back part
// of a discharge the allocator already withdrew.
func belowOwnerFloorDrivers(bats []batteryInfo) map[string]bool {
	var out map[string]bool
	for _, b := range bats {
		if !b.belowOwnerFloor {
			continue
		}
		if out == nil {
			out = make(map[string]bool, len(bats))
		}
		out[b.driver] = true
	}
	return out
}

// floorStandbyW is the largest draw a pack parked at its floor may read
// without counting as a discharge. Packs report tens of watts of standby
// draw there; treating that as a discharge sent an order every tick.
const floorStandbyW = 50.0

// dischargingAtFloor reports a real discharge on a pack at its floor: past
// standby draw, or any measured discharge after FTW's own last order to it
// was a discharge, which the driver would otherwise hold.
func dischargingAtFloor(b batteryInfo, prev map[string]float64) bool {
	return b.currentW < -floorStandbyW || b.currentW < -1 && prev[b.driver] < 0
}

// anyBelowOwnerFloorDischarging reports a battery at or under the owner
// floor that is discharging. The deadband exit returns no targets, and a
// driver keeps its last setpoint, so such a battery would drain on.
func anyBelowOwnerFloorDischarging(bats []batteryInfo, prev map[string]float64) bool {
	for _, b := range bats {
		if b.belowOwnerFloor && dischargingAtFloor(b, prev) {
			return true
		}
	}
	return false
}

// anyAtHardFloorDischarging reports a battery at or under Core's own floor
// that is discharging, in any mode. The deadband exit would leave the
// driver on its last discharge setpoint.
func anyAtHardFloorDischarging(bats []batteryInfo, prev map[string]float64) bool {
	for _, b := range bats {
		if !b.socMissing && b.soc <= b.hardSoCFloor() && dischargingAtFloor(b, prev) {
			return true
		}
	}
	return false
}

// floorBelowOwnerFloorDischarge moves a discharge target to 0 W for each
// battery at or under the owner floor. Fuse relief runs later and stops at
// the same floor, so it cannot reopen the discharge.
func floorBelowOwnerFloorDischarge(targets []DispatchTarget, blocked map[string]bool) []DispatchTarget {
	if len(blocked) == 0 {
		return targets
	}
	for i := range targets {
		if targets[i].TargetW < 0 && blocked[targets[i].Driver] {
			targets[i].TargetW = 0
			targets[i].Clamped = true
		}
	}
	return targets
}

type dispatchSafetyOptions struct {
	manualHoldActive  bool
	boostCover        bool // a battery boost covers a car the charger reports drawing
	noSelfDischarge   bool
	noSelfCharge      bool
	chargeBlocked     map[string]bool
	floorBlocked      map[string]bool
	updatePrevTargets bool
	recordDispatch    bool
}

func applyDispatchSafetyPipeline(
	targets []DispatchTarget,
	store *telemetry.Store,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
	opts dispatchSafetyOptions,
) []DispatchTarget {
	if state != nil {
		state.updateBatteryChargeFull(store, driverCapacities)
	}
	// ---- Fuse guard (bidirectional, #145) ----
	targets = applyFuseGuard(targets, store, state, fuseMaxW)
	targets = fitBatteryRisesToFuse(targets, store, state)

	// ---- Plan/exec sign-mismatch floor (energy planner modes only) ----
	// Operator-report 2026-04-28 (08:00-08:15 CEST): planner_arbitrage
	// peak slot wanted battery_w = -2400 W (discharge to export at peak),
	// dispatch produced +1640..+1860 W (charged from PV surplus). PV got
	// swallowed by the battery instead of sold at 334 ore/kWh.
	//
	// Root cause was a code-path divergence elsewhere; this is the rail that
	// makes that whole class of bug a no-op:
	//
	//   plan says discharge, exec produces charge -> idle this tick
	//   plan says charge,    exec produces discharge -> idle this tick
	//
	// Only applied in the energy planner modes. Manual modes have no plan to
	// disagree with, and manual holds intentionally override planner intent.
	if !opts.manualHoldActive && !opts.boostCover {
		targets = applyPlanSignFloor(targets, state)
	}
	if opts.noSelfDischarge {
		targets = floorNegativeTargets(targets)
	}
	targets = floorBlockedCharge(targets, opts.noSelfCharge, opts.chargeBlocked)
	targets = floorBelowOwnerFloorDischarge(targets, opts.floorBlocked)
	targets = floorBlockedDischarge(targets, store, state, driverCapacities, fuseMaxW)

	// A battery-boost lease may never draw the stationary fleet below its
	// explicit reserve. Apply this immediately before forceFuseDischarge:
	// normal planning/operator intent is constrained, while the physical fuse
	// emergency remains superior and may still discharge to prevent a trip.
	// The hour's import limit is not a fuse and keeps the reserve.
	targets = applyBatteryBoostReserve(targets, store, state, driverCapacities)
	// A band's maximum stops charge the way its minimum stops discharge.
	// It does not force a discharge: with no plan the tick must not take
	// energy from the house to get under the ceiling.
	targets = applySocBandCeiling(targets, store, state, driverCapacities)

	// forceFuseDischarge runs after the normal policy rails. A fuse overflow can
	// demand a battery target far beyond what slew would allow in one tick;
	// slew-limiting that response would leave the fuse violated for multiple ticks.
	beforeRelief := append([]DispatchTarget(nil), targets...)
	targets = forceFuseDischarge(targets, store, state, driverCapacities, fuseMaxW)
	// Keep the hardware direction contract last. forceFuseDischarge already
	// allocates within the discharge cap, but this final check also covers any
	// future safety stage and callers that enter the pipeline directly.
	if state != nil {
		targets = clampTargetsToPowerLimits(targets, state.limits())
	}
	targets = floorMissingSoCDischarge(targets, store)
	targets = clampEVBatteryHeadroom(targets, store, state, fuseMaxW)
	targets = state.applyEVBatteryYield(targets)
	targets = state.floorFullBatteryCharge(targets)
	republishFuseEVCapAfterFuseDischarge(targets, store, state, fuseMaxW)
	recordDispatchTargets(targets, state, opts.updatePrevTargets, opts.recordDispatch)
	if opts.recordDispatch {
		state.recordFuseRelief(beforeRelief, targets)
		state.recordBatteryReadings(targets, store)
	}
	return targets
}

// recordFuseRelief keeps, per battery, the discharge in the final command
// that the fuse guard added: below both the command before forceFuseDischarge
// and 0 W. Planner or operator discharge is not relief. An offline battery
// gets no command, so its relief carries over until
// expireOfflineFuseRelief ends it.
func (s *State) recordFuseRelief(before, after []DispatchTarget) {
	if s == nil {
		return
	}
	pre := make(map[string]float64, len(before))
	for _, t := range before {
		pre[t.Driver] += t.TargetW
	}
	post := make(map[string]float64, len(after))
	for _, t := range after {
		post[t.Driver] += t.TargetW
	}
	relief := make(map[string]float64)
	for driver, w := range post {
		if r := math.Min(pre[driver]-w, -w); r > 0 {
			relief[driver] = r
		}
	}
	for driver := range s.batteriesOfflineSince {
		if _, ok := post[driver]; !ok && s.batteryFuseRelief[driver] > 0 {
			relief[driver] = s.batteryFuseRelief[driver]
		}
	}
	s.batteryFuseRelief = relief
}

// Unknown battery energy cannot support a discharge command, even during
// fuse relief. Check the final targets so slew cannot restore live discharge
// and EV headroom reflects only the battery commands we can actually send.
func floorMissingSoCDischarge(targets []DispatchTarget, store *telemetry.Store) []DispatchTarget {
	for i := range targets {
		if targets[i].TargetW >= 0 {
			continue
		}
		if store != nil {
			r := store.Get(targets[i].Driver, telemetry.DerBattery)
			if r != nil && r.SoC != nil {
				continue
			}
		}
		targets[i].TargetW = 0
		targets[i].Clamped = true
	}
	return targets
}

func republishFuseEVCapAfterFuseDischarge(targets []DispatchTarget, store *telemetry.Store, state *State, fuseMaxW float64) {
	// The joint allocator computes FuseEVMaxW assuming the battery target it
	// produced is what gets dispatched. forceFuseDischarge may flip that target
	// from charge to discharge, freeing additional fuse headroom for the EV.
	if state == nil || !state.FuseSaturated || state.EVChargingW <= 0 || fuseMaxW <= 0 {
		return
	}
	peakBindingW := fuseMaxW - state.fuseSafetyMarginW()
	if state.effectiveImportCeilingW(fuseMaxW) < peakBindingW {
		return
	}

	var currentBat, postBat float64
	seen := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if _, ok := seen[t.Driver]; ok {
			continue
		}
		seen[t.Driver] = struct{}{}
		postBat += t.TargetW
		if r := store.Get(t.Driver, telemetry.DerBattery); r != nil {
			currentBat += r.SmoothedW
		}
	}

	siteMeter := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	ceilingW := state.phaseImportCeilingW(fuseMaxW, siteMeter)
	var rawGridW float64
	if siteMeter != nil {
		rawGridW = siteMeter.SmoothedW
	}
	H := rawGridW - currentBat - state.EVChargingW
	headroom := ceilingW - H - postBat
	if headroom < 0 {
		headroom = 0
	}
	newCap := headroom
	if demand := math.Max(state.EVChargingW, scheduledEVPowerW(state)); newCap > demand {
		newCap = demand
	}
	state.FuseEVMaxW = newCap
}

func recordDispatchTargets(targets []DispatchTarget, state *State, updatePrevTargets, recordDispatch bool) {
	if state == nil {
		return
	}
	if recordDispatch {
		now := state.now()
		state.LastDispatch = &now
		if state.batteryCommands == nil {
			state.batteryCommands = map[string]commandLog{}
		}
		for _, t := range targets {
			state.batteryCommands[t.Driver] = state.batteryCommands[t.Driver].add(now, t.TargetW)
		}
	}
	if updatePrevTargets {
		for _, t := range targets {
			state.PrevTargets[t.Driver] = t.TargetW
		}
	}
	state.LastTargets = targets
}

func (s *State) coveredEVChargingW() float64 {
	if s == nil {
		return 0
	}
	if s.BatteryCoversEV {
		return s.EVChargingW
	}
	w := s.BatteryBoostEVChargingW
	if w < 0 {
		return 0
	}
	if w > s.EVChargingW {
		return s.EVChargingW
	}
	return w
}

func (s *State) uncoveredEVChargingW() float64 {
	if s == nil || s.BatteryCoversEV {
		return 0
	}
	w := s.EVChargingW - s.coveredEVChargingW()
	if w < 0 {
		w = 0
	}
	return w + s.evUnreportedW
}

func (s *State) batteryMayCoverEV() bool {
	return s != nil && (s.BatteryCoversEV || s.BatteryBoostEVChargingW > evActiveThresholdW)
}

// dischargeReserveSoC is the SoC no battery is discharged under but by fuse
// protection: the higher of a boost lease's reserve, the owner's backup
// reserve and an active band's minimum. Zero is none.
func (s *State) dischargeReserveSoC() float64 {
	if s == nil {
		return 0
	}
	reserve := 0.0
	for _, soc := range []float64{s.BatteryBoostReserveSoC, s.BackupReserveSoC, s.SocBandFloorSoC} {
		if soc > reserve && soc <= 1 && !math.IsNaN(soc) {
			reserve = soc
		}
	}
	return reserve
}

func applySocBandCeiling(targets []DispatchTarget, store *telemetry.Store, state *State, driverCapacities map[string]float64) []DispatchTarget {
	if state == nil || store == nil || state.SocBandCeilingSoC <= 0 || state.SocBandCeilingSoC > 1 {
		return targets
	}
	out := make([]DispatchTarget, len(targets))
	copy(out, targets)
	for i := range out {
		if out[i].TargetW <= 0 {
			continue
		}
		r := store.Get(out[i].Driver, telemetry.DerBattery)
		if upper := socBandCeilingUpperW(r, driverCapacities[out[i].Driver], state); out[i].TargetW > upper {
			out[i].TargetW = upper
			out[i].Clamped = true
		}
	}
	return out
}

// socBandCeilingUpperW is the highest charge that keeps a battery under the
// band's maximum until the next tick. Without a ceiling it is +Inf.
func socBandCeilingUpperW(r *telemetry.DerReading, capacityWh float64, state *State) float64 {
	ceiling := state.SocBandCeilingSoC
	if ceiling <= 0 || ceiling > 1 {
		return math.Inf(1)
	}
	if r == nil || r.SoC == nil || capacityWh <= 0 || *r.SoC >= ceiling {
		return 0
	}
	dtS := float64(state.MinDispatchIntervalS)
	if dtS <= 0 {
		dtS = 5
	}
	headroomWh := (ceiling - *r.SoC) * capacityWh
	return headroomWh * 0.9 * 3600 / dtS
}

func applyBatteryBoostReserve(targets []DispatchTarget, store *telemetry.Store, state *State, driverCapacities map[string]float64) []DispatchTarget {
	if state == nil || store == nil || state.dischargeReserveSoC() <= 0 {
		return targets
	}
	out := make([]DispatchTarget, len(targets))
	copy(out, targets)
	for i := range out {
		if out[i].TargetW >= 0 {
			continue
		}
		r := store.Get(out[i].Driver, telemetry.DerBattery)
		if lower := boostReserveLowerW(r, driverCapacities[out[i].Driver], state); out[i].TargetW < lower {
			out[i].TargetW = lower
			out[i].Clamped = true
		}
	}
	return out
}

// boostReserveLowerW is the lowest target that keeps a battery above the
// battery-boost or backup reserve (dischargeReserveSoC) until the next tick.
// Without a reserve it is -Inf.
func boostReserveLowerW(r *telemetry.DerReading, capacityWh float64, state *State) float64 {
	reserve := state.dischargeReserveSoC()
	if reserve <= 0 {
		return math.Inf(-1)
	}
	if r == nil || r.SoC == nil || capacityWh <= 0 || *r.SoC <= reserve {
		return 0
	}
	// Bound the next control interval's discharge energy to the SoC
	// headroom above reserve. A 0.9 discharge-efficiency factor is
	// deliberately conservative: delivering 1 Wh to the AC bus costs
	// more than 1 Wh inside the pack. This closes the between-ticks
	// overshoot that a threshold-only clamp would permit.
	dtS := float64(state.MinDispatchIntervalS)
	if dtS <= 0 {
		dtS = 5
	}
	headroomWh := (*r.SoC - reserve) * capacityWh
	return -headroomWh * 0.9 * 3600 / dtS
}

// protectiveCurtailLimitW caps PV at live load plus margin when SoC is
// high and surplus exceeds that margin. (0, false) means leave PV alone.
func protectiveCurtailLimitW(state *State, store *telemetry.Store) (float64, bool) {
	if state == nil || store == nil || !state.DCLinkProtectionEnabled {
		return 0, false
	}
	socThresh := state.DCLinkProtectionSoCThreshold
	if socThresh <= 0 {
		socThresh = 0.80
	}
	margin := state.DCLinkProtectionMarginW
	if margin <= 0 {
		margin = 1000
	}

	// Aggregate-SoC gate: protect only when batteries can no longer
	// absorb the surplus themselves. Average across online batteries
	// weighted by capacity, mirroring how the rest of dispatch
	// reasons about the fleet.
	var sumSoCWh, totalCap float64
	for _, r := range store.ReadingsByType(telemetry.DerBattery) {
		h := store.DriverHealth(r.Driver)
		if h == nil || !h.CanControl() || r.SoC == nil {
			continue
		}
		// Capacity must come from the per-driver map passed into
		// dispatch — but ComputePVCurtail is called without it.
		// Use a flat weight (1.0 per battery) here as the SoC-
		// average proxy; in practice the operator's batteries are
		// comparable in size, and the threshold check is coarse-
		// grained anyway (80 % vs 70 % SoC isn't a precision call).
		sumSoCWh += *r.SoC
		totalCap += 1
	}
	if totalCap == 0 {
		return 0, false
	}
	avgSoC := sumSoCWh / totalCap
	if avgSoC < socThresh {
		return 0, false
	}

	// PV-vs-load gate: only meaningful when PV is producing more
	// than the household consumes — otherwise there's no surplus
	// to curtail.
	var pvAbs float64
	for _, r := range store.ReadingsByType(telemetry.DerPV) {
		h := store.DriverHealth(r.Driver)
		if h == nil || !h.IsOnline() {
			continue
		}
		if r.SmoothedW < 0 {
			pvAbs += -r.SmoothedW
		}
	}
	loadW := siteLoadW(state, store)
	if pvAbs < loadW+2*margin {
		// Surplus already inside the safe margin — no need to engage.
		return 0, false
	}
	return loadW + margin, true
}

// siteLoadW reads the household load (W) from the site meter when
// available. Mirrors the formula main.go uses for status: load =
// gridW - battery - PV - EV - V2X (site convention). Battery and PV
// follow SumOnlineEVW: watchdog-offline last-known watts are ignored
// so a dead inverter cannot inflate load and skip export protection.
// Falls back to 0 on missing telemetry, which makes
// protectiveCurtailLimitW degrade safely to "don't engage" rather than
// to a bogus tiny limit.
func siteLoadW(state *State, store *telemetry.Store) float64 {
	if state == nil || store == nil || state.SiteMeterDriver == "" {
		return 0
	}
	mtr := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	if mtr == nil {
		return 0
	}
	gridW := mtr.SmoothedW
	load := gridW -
		sumOnlineSignedW(store, telemetry.DerBattery) -
		sumOnlineSignedW(store, telemetry.DerPV) -
		store.SumOnlineEVW() -
		store.SumOnlineV2XW()
	if load < 0 {
		return 0
	}
	return load
}

// sumOnlineSignedW mirrors telemetry.SumOnlineEVW for one DER type:
// last-known watts from a watchdog-offline driver do not enter load math.
func sumOnlineSignedW(store *telemetry.Store, t telemetry.DerType) float64 {
	if store == nil {
		return 0
	}
	var sum float64
	for _, r := range store.ReadingsByType(t) {
		if !store.DriverHealth(r.Driver).TelemetryLive() {
			continue
		}
		sum += r.SmoothedW
	}
	return sum
}

// ComputePVCurtail returns one cap per driver this tick, and a release
// for a driver that was capped last tick and is no longer. Nil when
// neither is needed.
func ComputePVCurtail(state *State, store *telemetry.Store) []CurtailTarget {
	if state == nil {
		return nil
	}

	now := state.now()
	var plannedCap *SlotDirective

	// Operator-installed manual hold takes precedence over the planner
	// directive. Driver-scoped → cap only that driver. Site-aggregate
	// (Driver=="") → use LimitW as the site-wide cap and fall into the
	// same proportional allocation the planner path uses.
	hold, holdActive := state.GetPVManualHold(now)
	// A hold that may only lower leaves the limits below as they are and
	// takes more away once they are known (lowerPVCaps).
	lowerActive := holdActive && hold.LowerOnly
	if lowerActive {
		holdActive = false
	}
	scopedDriver := ""

	var limit float64
	if holdActive {
		// Operator override — verbatim, no live recomputation.
		limit = hold.LimitW
		scopedDriver = hold.Driver
	} else if state.SlotDirective != nil {
		// The planner's PVLimitW is the GATING decision: > 0 means
		// curtail is economically warranted (negative export price,
		// PV exceeds planner's forecast consumption). The VALUE is a
		// stale 15-min forecast — recompute the cap live so it follows
		// load rises (self-consumption preserved when load grows mid-
		// slot) and dynamic absorption opportunities (battery SoC
		// headroom, EVs on PV charging mode). When live absorbable W
		// covers everything PV can produce, the curtail effectively
		// suppresses itself.
		if dir, ok := state.SlotDirective(now); ok && PlanningPVDirectiveValid(state, store, dir) {
			if dir.PVLimitW > 0 {
				if live, ok := liveCurtailLimitW(state, store); ok {
					limit = live
				} else {
					// Live state incomplete (e.g. meter offline) — fall
					// back to the planner's static cap.
					limit = dir.PVLimitW
				}
				if dir.PVCurtailActive {
					limit = dir.PVLimitW
					plannedCap = &dir
				}
			}
		}
	}

	// DC-link protective curtail layered on top of any planner /
	// manual-hold limit. Engages independently of the planner when
	// SoC is near full + PV >> load. Honoured only when the operator
	// hasn't pinned a driver-scoped hold (which is an explicit
	// override), otherwise it composes as min(existing, protective)
	// so we never relax a stronger cap.
	if scopedDriver == "" {
		if protLimit, protActive := protectiveCurtailLimitW(state, store); protActive {
			if !holdActive && limit == 0 {
				// No other curtail source — protection is the trigger.
				limit = protLimit
			} else if protLimit < limit {
				// Existing curtail less restrictive than protection;
				// tighten to the protective value.
				limit = protLimit
			}
		}
	}

	guard := computePVExportGuard(state, store)

	// Decide which drivers should be curtailed this tick. A hold with
	// LimitW == 0 is still a cap — only release entirely when there is no
	// active hold AND the planner isn't asking for curtail.
	next := map[string]float64{}
	baseCurtailActive := holdActive || limit > 0
	wantCurtail := baseCurtailActive || lowerActive || guard.active
	if baseCurtailActive && store != nil && len(state.SupportsPVCurtail) > 0 {
		if scopedDriver != "" {
			// Driver-scoped hold: cap that one driver only, regardless
			// of its live |PV| (operator may want to force a verified-
			// off check even when the inverter is producing nothing).
			if state.SupportsPVCurtail[scopedDriver] {
				next[scopedDriver] = limit
			}
		} else {
			// Allocate the site-wide limit proportionally to each PV-
			// supporting driver's live |PV|. A driver currently producing
			// nothing gets nothing (no point asking it to cap output it
			// isn't producing).
			type pvD struct {
				name string
				abs  float64
			}
			var drivers []pvD
			var total float64
			for _, r := range store.ReadingsByType(telemetry.DerPV) {
				h := store.DriverHealth(r.Driver)
				if h == nil || !h.IsOnline() {
					continue
				}
				if !state.SupportsPVCurtail[r.Driver] {
					continue
				}
				if r.RawW >= 0 {
					continue // not generating right now
				}
				abs := -r.RawW
				drivers = append(drivers, pvD{name: r.Driver, abs: abs})
				total += abs
			}
			// If the (live) limit comfortably covers all curtail-capable
			// PV, the cap doesn't actually bind anything — skip emitting
			// any curtail target. The release path below will translate
			// previously-curtailed drivers to curtail_disable. Only
			// applies to planner-driven curtail; manual holds still go
			// out verbatim above.
			if !holdActive && total > 0 && limit >= total {
				// fall through with next stays empty.
			} else if total > 0 {
				for _, d := range drivers {
					next[d.name] = limit * (d.abs / total)
				}
			}
		}
		// A driver reads 0 W as no limit and the send loop drops shares
		// under 1 W, so a hold sends at least the floor.
		if holdActive {
			for d, w := range next {
				next[d] = math.Max(w, reactivePVCurtailFloorW)
			}
		}
	}

	if plannedCap != nil && !holdActive {
		if caps, ok := plannedPVCaps(state, store, *plannedCap, limit); ok {
			next = caps
		}
	}
	if lowerActive {
		lowerPVCaps(state, store, hold, next)
	}
	// The live export guard is a safety overlay, not another planner. Merge
	// its per-driver caps after the economic/manual allocation and keep the
	// tighter positive cap. An existing zero cannot win here: it is not an
	// active zero cap in today's wire contract and would be filtered below.
	for driver, limitW := range guard.caps {
		current, ok := next[driver]
		if !ok || current <= 0 || limitW < current {
			next[driver] = limitW
		}
	}
	guard.residualW = pvExportResidualAfterCaps(guard.overageW, state, store, next)
	previousResidualW := state.PVExportResidualW
	state.PVExportGuardActive = guard.active
	state.PVExportResidualW = guard.residualW
	if guard.residualW > 0 && previousResidualW <= 0 {
		slog.Warn("pv export guard left an uncontrollable residual",
			"pv_export_w", guard.exportW,
			"export_ceiling_w", guard.ceilingW,
			"residual_w", guard.residualW)
	} else if guard.residualW <= 0 && previousResidualW > 0 {
		slog.Info("pv export guard residual cleared")
	}

	// Release path. A previously-curtailed driver gets an explicit
	// `curtail_disable` (LimitW: 0) only when one of the following is
	// true:
	// the directive cleared, the driver left SupportsPVCurtail, or it
	// went offline. Do not release because live PV fell to 0. That is
	// often the cap we just sent, and Ferroamp reads pplim 0 as a sticky
	// lock (2026-05-27, #367).
	var out []CurtailTarget
	suppressedTrack := map[string]bool{}
	for d := range state.LastCurtailedDrivers {
		if _, stillActive := next[d]; stillActive {
			continue
		}
		if !wantCurtail {
			out = append(out, CurtailTarget{Driver: d, LimitW: 0})
			continue
		}
		if !state.SupportsPVCurtail[d] {
			out = append(out, CurtailTarget{Driver: d, LimitW: 0})
			continue
		}
		if store != nil {
			if h := store.DriverHealth(d); h == nil || !h.IsOnline() {
				out = append(out, CurtailTarget{Driver: d, LimitW: 0})
				continue
			}
		}
		// Online + supported + curtail still active + dropped from
		// allocation. Don't release — the inverter is presumably at
		// or near the previously-commanded cap and re-publishing 0
		// would trip the sticky-pplim trap. Keep the driver in
		// LastCurtailedDrivers so the next cycle's allocation decision
		// is taken against an accurate baseline.
		suppressedTrack[d] = true
	}
	for d, w := range next {
		// Skip vanishingly-small per-driver shares. Proportional
		// allocation can round a driver's share to ~0 when its live
		// |PV| is small relative to the site total, and a curtail
		// with power_w <= ~1 W lands at the driver as `pplim arg=0`
		// on Ferroamp — the same sticky-lock trap. Better to leave
		// the previous pplim in place for one cycle than risk it.
		if w <= curtailMinPerDriverW {
			continue
		}
		out = append(out, CurtailTarget{Driver: d, LimitW: w})
	}

	// Update LastCurtailedDrivers to include every driver that either
	// got a fresh non-zero target this tick OR was tracked through a
	// suppressed-release decision above.
	if len(out) == 0 && len(suppressedTrack) == 0 {
		state.LastCurtailedDrivers = nil
	} else {
		updated := make(map[string]bool, len(out)+len(suppressedTrack))
		for _, t := range out {
			if t.LimitW > 0 {
				updated[t.Driver] = true
			}
		}
		for d := range suppressedTrack {
			updated[d] = true
		}
		if len(updated) == 0 {
			state.LastCurtailedDrivers = nil
		} else {
			state.LastCurtailedDrivers = updated
		}
	}
	return out
}

// lowerPVCaps lays a hold that may only lower over the caps in next. A hold
// on one inverter caps that one; a site hold shares its limit over what each
// inverter that can be limited makes now, or may make under its cap. No
// cap rises. A share below reactivePVCurtailFloorW is sent as that floor,
// since a driver reads 0 W as no limit: a hold at 0 W leaves 2 W an inverter.
func lowerPVCaps(state *State, store *telemetry.Store, hold PVManualHold, next map[string]float64) {
	lower := func(driver string, w float64) {
		w = math.Max(w, reactivePVCurtailFloorW)
		if cur, ok := next[driver]; !ok || cur <= 0 || w < cur {
			next[driver] = w
		}
	}
	if hold.Driver != "" {
		if state.SupportsPVCurtail[hold.Driver] {
			lower(hold.Driver, hold.LimitW)
		}
		return
	}
	if store == nil {
		return
	}
	makes := map[string]float64{}
	var total float64
	for driver, pvW := range store.OnlineRawWByType(telemetry.DerPV) {
		// An inverter with a fault takes no limit, so it gets no share.
		h := store.DriverHealth(driver)
		if h == nil || !h.IsOnline() || !state.SupportsPVCurtail[driver] || pvW >= 0 {
			continue
		}
		w := -pvW
		if cur, ok := next[driver]; ok && cur > 0 {
			w = math.Min(w, cur)
		}
		makes[driver] = w
		total += w
	}
	if total <= 0 {
		return
	}
	for driver, w := range makes {
		lower(driver, hold.LimitW*w/total)
	}
}

// curtailMinPerDriverW is the lower bound on a per-driver curtail
// allocation. Anything at or below this is suppressed so we never
// publish a near-zero pplim that some inverters (Ferroamp) treat as a
// hard "limit to 0 W" sticky lock. Tuned conservatively — well below
// any realistic curtail target operators actually want.
const curtailMinPerDriverW = 1.0

// pvCurtailBatterySoCMax is the fractional SoC ceiling above which a battery
// is treated as having no curtail-absorption headroom. Below it, the
// battery's MaxChargeW (or MaxCommandW default) is added to the live
// curtail limit so PV stays uncapped while the battery can still take
// the energy. An explicit zero adds no headroom. Hard-coded conservatively:
// the goal is to err on the side of preserving PV generation when there's
// anywhere meaningful to put it.
const pvCurtailBatterySoCMax = 0.99

// liveMeterMaxAge is the inner freshness window for liveCurtailLimitW.
// Matches the PV generation proof window in pv_plan.go. The main-loop
// watchdog still gates dispatch; this catches callers that skipped it.
const liveMeterMaxAge = 90 * time.Second

// liveCurtailLimitW computes the cap PV may produce *right now* given
// the planner's decision that curtail is economically warranted for
// this slot. It rolls together three runtime quantities the planner
// itself doesn't see:
//
//  1. Live household load — load = grid - pv - battery (site sign).
//     If load grew beyond the planner's forecast (resistive heater,
//     midslot EV plug-in), the cap grows with it so self-consumption
//     stays the priority.
//
//  2. Battery absorption headroom — for every online battery with
//     SoC below `pvCurtailBatterySoCMax`, the per-driver MaxChargeW
//     (or MaxCommandW default) is added. PV can keep producing because
//     the dispatch loop will route the surplus into the battery.
//
//  3. EV PV-charging demand — state.EVSurplusOnlyReserveW carries the
//     aggregate W that surplus_only loadpoints are willing to take
//     from PV. Added directly.
//
// Returns (limit_w, ok). ok=false means the live state was too
// incomplete to make a decision (notably: no fresh site-meter
// reading), so the caller should fall back to the planner's static
// PVLimitW. When ok=true and the limit exceeds total live PV the
// curtail dispatch upstream skips curtail entirely (the cap doesn't
// bind anything).
func liveCurtailLimitW(state *State, store *telemetry.Store) (float64, bool) {
	m, ok := liveSiteMeter(state, store)
	if !ok {
		return 0, false
	}
	gridW := m.RawW

	// Live PV (positive watts of generation).
	var pvW float64
	for _, r := range store.ReadingsByType(telemetry.DerPV) {
		h := store.DriverHealth(r.Driver)
		if h == nil || !h.IsOnline() {
			continue
		}
		if r.RawW < 0 {
			pvW += -r.RawW
		}
	}

	// Live battery aggregate (charge positive, discharge negative —
	// site sign, summed across all online batteries).
	var batW float64
	for _, r := range store.ReadingsByType(telemetry.DerBattery) {
		h := store.DriverHealth(r.Driver)
		if h == nil || !h.CanControl() {
			continue
		}
		batW += r.RawW
	}

	// Power balance at the home node (all site-signed):
	//   load = grid - pv - battery
	// Where pv contributes generation (negative → adds to load),
	// battery contributes either as load (charging, +) or source
	// (discharging, −).
	liveLoadW := gridW - (-pvW) - batW
	if liveLoadW < 0 {
		liveLoadW = 0
	}

	// Battery headroom: for each online battery with SoC below the
	// ceiling, allow up to its per-driver MaxChargeW (falls back to
	// the global MaxCommandW default when no override is configured).
	var batHeadroomW float64
	for _, r := range store.ReadingsByType(telemetry.DerBattery) {
		h := store.DriverHealth(r.Driver)
		if h == nil || !h.CanControl() {
			continue
		}
		if r.SoC == nil || *r.SoC >= pvCurtailBatterySoCMax {
			continue
		}
		batHeadroomW += state.limits()[r.Driver].chargeCap()
	}

	// EV reserve: prefer the curtail-specific value (counts plugged-
	// but-stopped EVs with SoC headroom) over the dispatch reserve
	// (which excludes them on purpose). Falls back to the dispatch
	// reserve if main.go hasn't wired the new field yet.
	evReserveW := state.EVCurtailHeadroomW
	if evReserveW <= 0 {
		evReserveW = state.EVSurplusOnlyReserveW
	}
	if evReserveW < 0 {
		evReserveW = 0
	}

	return liveLoadW + batHeadroomW + evReserveW, true
}

// liveSiteMeter returns the configured site meter's live reading.
// Missing, watchdog-offline, or older-than-liveMeterMaxAge → ok=false.
// DerBattery is accepted only for that same configured driver when it
// has no DerMeter channel (Ferroamp combined owner). Any other battery
// is not the grid.
func liveSiteMeter(state *State, store *telemetry.Store) (*telemetry.DerReading, bool) {
	if state == nil || store == nil || state.SiteMeterDriver == "" {
		return nil, false
	}
	m := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	if m == nil {
		m = store.Get(state.SiteMeterDriver, telemetry.DerBattery)
	}
	if m == nil {
		return nil, false
	}
	if !store.DriverHealth(state.SiteMeterDriver).TelemetryLive() {
		return nil, false
	}
	now := state.now()
	age := now.Sub(m.UpdatedAt)
	if m.UpdatedAt.IsZero() || age < 0 || age > liveMeterMaxAge {
		return nil, false
	}
	return m, true
}

func distributeScopedManualHold(bats []batteryInfo, driver string, powerW float64) []DispatchTarget {
	out := make([]DispatchTarget, 0, len(bats))
	for _, b := range bats {
		targetW := 0.0
		if b.driver == driver {
			targetW = powerW
		}
		clamped, wasClamped := clampWithSoC(targetW, b)
		out = append(out, DispatchTarget{Driver: b.driver, TargetW: clamped, Clamped: wasClamped})
	}
	return out
}

// distributeProportional splits the total desired battery power across the
// available batteries by capacity. Each battery gets its share of the TOTAL
// desired site battery power — not its share of the delta. This prevents the
// "drift" bug where each battery drifts independently under prolonged error.
//
// When `groupPV` is non-empty AND the fleet is charging (desiredTotal > 0),
// the algorithm first routes up to `min(desiredTotal, ΣPV_g)` preferentially
// to batteries whose inverter-group also reports live PV output — keeping
// the flow DC-coupled on the same inverter avoids the ~3-4 pp round-trip
// loss of cross-inverter AC routing. Any remaining correction is then
// spread proportionally across all batteries (capacity-weighted), identical
// to today. With no `groupPV` info or during discharge, the algorithm
// collapses to a single capacity-proportional split. Issue #143.
func distributeProportional(bats []batteryInfo, totalCorrection float64, groupPV map[string]float64) []DispatchTarget {
	var currentTotal float64
	for _, b := range bats {
		currentTotal += b.currentW
	}
	desiredTotal := currentTotal + totalCorrection

	// Capability-aware reallocation. A battery that can't move in the
	// demanded direction this cycle (discharge when desiredTotal < 0, charge
	// when > 0) is excluded from the split and parked at 0; the split runs
	// over the capable subset only, so its share is absorbed by capable
	// siblings instead of leaking to the grid. No-op when every battery is
	// capable (the common case — all existing drivers report capable). When
	// NONE are capable, splitByCapacityAndPV(nil) returns nil and every
	// battery stays parked at 0 — an honest target (the residual goes to the
	// grid regardless, but we don't command a discharge no driver can honour).
	if desiredTotal != 0 {
		capable := make([]batteryInfo, 0, len(bats))
		parked := make([]DispatchTarget, 0)
		for _, b := range bats {
			blocked := b.dischargeBlocked
			if desiredTotal > 0 {
				blocked = b.chargeBlocked
			}
			if blocked {
				parked = append(parked, DispatchTarget{Driver: b.driver, TargetW: 0, Clamped: true})
			} else {
				capable = append(capable, b)
			}
		}
		if len(parked) > 0 {
			return append(splitByCapacityAndPV(capable, desiredTotal, groupPV), parked...)
		}
	}
	return splitByCapacityAndPV(bats, desiredTotal, groupPV)
}

// splitByCapacityAndPV distributes desiredTotal across bats: charging with
// PV-locality info prefers DC-local routing (#143); discharge, idle, or no
// PV locality falls back to a pure capacity-proportional split. Extracted
// from distributeProportional so the capability-aware path can run the exact
// same split over a subset of batteries.
func splitByCapacityAndPV(bats []batteryInfo, desiredTotal float64, groupPV map[string]float64) []DispatchTarget {
	var totalCap float64
	capByGroup := map[string]float64{}
	for _, b := range bats {
		totalCap += b.capacityWh
		capByGroup[b.group] += b.capacityWh
	}
	if totalCap <= 0 {
		return nil
	}

	// Discharge, idle, or no PV locality info → capacity-only split.
	// Discharge energy flows to the AC bus regardless of where it
	// originated, so DC-locality has no win for the negative branch.
	// PV in a group with no battery here (offline, faulted or unable to
	// charge) is not DC-local to any of them; it reaches them over the
	// AC bus, so it stays out of the local pool. Counting it would hand
	// its share of the total to no battery.
	var totalPV float64
	for g, w := range groupPV {
		if capByGroup[g] > 0 {
			totalPV += w
		}
	}
	if desiredTotal <= 0 || totalPV <= 0 {
		return distributeByCapacity(bats, desiredTotal, totalCap)
	}

	// Charging with PV locality info: prefer DC-local routing.
	//   localCap  = min(desiredTotal, totalPV)  — how much of the total
	//               fleet charge can be kept DC-coupled
	//   overflow  = desiredTotal - localCap     — excess that has to cross
	//               inverters via the AC bus; no locality benefit, so
	//               it's allocated by capacity like today.
	//
	// Within the local pool, each group gets a share of localCap
	// proportional to its PV output; within a group, that share is split
	// by capacity (same rule as the fleet-wide split).
	localCap := math.Min(desiredTotal, totalPV)
	overflow := desiredTotal - localCap

	out := make([]DispatchTarget, 0, len(bats))
	for _, b := range bats {
		var localShare float64
		if capG := capByGroup[b.group]; capG > 0 && groupPV[b.group] > 0 {
			localShare = (groupPV[b.group] / totalPV) * localCap * (b.capacityWh / capG)
		}
		overflowShare := overflow * (b.capacityWh / totalCap)
		target := localShare + overflowShare
		clamped, was := clampWithSoC(target, b)
		out = append(out, DispatchTarget{Driver: b.driver, TargetW: clamped, Clamped: was})
	}
	return out
}

// distributeByCapacity is the legacy capacity-proportional split, extracted
// so both the discharge path and the no-groupPV fallback share the same code.
func distributeByCapacity(bats []batteryInfo, desiredTotal, totalCap float64) []DispatchTarget {
	out := make([]DispatchTarget, 0, len(bats))
	for _, b := range bats {
		target := desiredTotal * (b.capacityWh / totalCap)
		clamped, was := clampWithSoC(target, b)
		out = append(out, DispatchTarget{Driver: b.driver, TargetW: clamped, Clamped: was})
	}
	return out
}

func anyBatteryDischarging(bats []batteryInfo) bool {
	for _, b := range bats {
		if b.currentW < -1 {
			return true
		}
	}
	return false
}

// anyExplicitZeroDischargeViolation reports a live discharge that conflicts
// with a configured hard zero. This is narrower than dischargeBlocked: a
// driver's transient discharge_capable=false report does not bypass the
// reactive deadband. The config limit does, because returning no target would
// leave the driver's previous negative setpoint active on every quiet tick.
func anyExplicitZeroDischargeViolation(bats []batteryInfo) bool {
	for _, b := range bats {
		if b.maxDischargeWSet && b.maxDischargeW == 0 && b.currentW < -1 {
			return true
		}
	}
	return false
}

// anyBlockedBatteryCharging reports whether a battery whose charge direction
// this tick has closed is measured charging right now. It is the charge-side
// twin of anyBatteryDischarging, and it exists for the deadband exit: an
// exit that issues no target withdraws nothing, because the control tick
// only sends commands for targets ComputeDispatch returned and a driver
// holds its last accepted setpoint until it gets another one.
//
// Both authorities that floorBlockedCharge honours are read here, so the two
// cannot drift apart:
//
//   - noSelfCharge — the site-wide block, already computed above.
//   - chargeBlocked — the driver's own capability report.
//
// MEASURED charge, not the previous command, decides. That mirrors
// anyBatteryDischarging's ±1 W test and keeps the predicate honest: a
// battery that is not actually charging has nothing to withdraw, so the
// tick stays quiet and no driver is handed a command it could refuse. The
// cost is that a fresh charge command not yet visible at the meter waits one
// tick, which is the same latency the discharge side has always accepted.
func anyBlockedBatteryCharging(bats []batteryInfo, noSelfCharge bool) bool {
	for _, b := range bats {
		if b.currentW <= 1 {
			continue
		}
		if noSelfCharge || b.chargeBlocked {
			return true
		}
	}
	return false
}

type surplusAccounting struct {
	rawGridW            float64
	effectiveGridW      float64
	currentBatteryW     float64
	evReserveRemainingW float64
	evActive            bool // EV is actually drawing current (not just plugged)
}

func newSurplusAccounting(rawGridW, effectiveGridW, currentBatteryW float64, state *State) surplusAccounting {
	return surplusAccounting{
		rawGridW:            rawGridW,
		effectiveGridW:      effectiveGridW,
		currentBatteryW:     currentBatteryW,
		evReserveRemainingW: evReserveRemainingW(state),
		evActive:            state != nil && state.EVSurplusOnlyChargingW > evActiveThresholdW,
	}
}

func evReserveRemainingW(state *State) float64 {
	if state == nil || state.EVSurplusOnlyReserveW <= 0 {
		return 0
	}
	remaining := state.EVSurplusOnlyReserveW - state.EVSurplusOnlyChargingW
	if remaining < 0 {
		return 0
	}
	return remaining
}

func (a surplusAccounting) rawMeterWWithoutBattery() float64 {
	return a.rawGridW - a.currentBatteryW
}

func (a surplusAccounting) trueMeterExportWithoutBatteryW() float64 {
	exportW := -a.rawMeterWWithoutBattery()
	if exportW < 0 {
		return 0
	}
	return exportW
}

func (a surplusAccounting) idleChargeOnlySurplusW(thresholdW float64) float64 {
	chargeW := a.trueMeterExportWithoutBatteryW() - a.evReserveRemainingW
	if chargeW <= thresholdW {
		return 0
	}
	return chargeW
}

func (a surplusAccounting) effectiveChargeSurplusW() float64 {
	surplusW := -a.effectiveGridW + a.currentBatteryW
	if surplusW < 0 {
		return 0
	}
	return surplusW
}

// evCanUseReserve reports whether the surplus-only EV can actually consume
// the reserved export right now: either it's already drawing (evActive), or
// the available PV surplus is at least the reserved amount so the EV could
// start on it. When false (EV stopped AND surplus below its start power) the
// reserve is futile — holding it back would just export surplus the EV can't
// take — so callers release it and let the home battery absorb the surplus.
// This is what makes "surplus flows into the home battery when the EV can't
// assimilate it" work; the difference the EV DOES take is handled by the
// reserve tracking its actual draw (evReserveRemainingW shrinks as it ramps).
func (a surplusAccounting) evCanUseReserve() bool {
	if a.evReserveRemainingW <= 0 {
		return false
	}
	return a.evActive || a.effectiveChargeSurplusW() >= a.evReserveRemainingW
}

func (a surplusAccounting) chargeCeilingAfterEVReserveW() float64 {
	surplus := a.effectiveChargeSurplusW()
	if !a.evCanUseReserve() {
		return surplus // EV can't use the reserve → battery absorbs it all
	}
	ceiling := surplus - a.evReserveRemainingW
	if ceiling < 0 {
		return 0
	}
	return ceiling
}

func plannerSelfIdleDesiredTotal(surplus surplusAccounting, state *State) float64 {
	threshold := mpc.IdleGateThresholdW
	if state != nil && state.PVSurplusAbsorbThresholdW > 0 {
		threshold = state.PVSurplusAbsorbThresholdW
	}
	return surplus.idleChargeOnlySurplusW(threshold)
}

// unexpectedExportBeyondPlanW is the export runtime may redirect without
// replacing export already present in the plan. A missing grid forecast keeps
// the original absorber behavior and treats all projected export as surprise.
func unexpectedExportBeyondPlanW(projectedGridW float64, dir SlotDirective) float64 {
	plannedExportW := 0.0
	if dir.HasPlannedGridW && dir.PlannedGridW < 0 {
		plannedExportW = -dir.PlannedGridW
	}
	unexpectedW := -projectedGridW - plannedExportW
	if unexpectedW < 0 {
		return 0
	}
	return unexpectedW
}

func unexpectedIdleExportBeyondPlanW(surplus surplusAccounting, dir SlotDirective, thresholdW float64) float64 {
	unexpectedW := unexpectedExportBeyondPlanW(-surplus.trueMeterExportWithoutBatteryW(), dir)
	unexpectedW -= surplus.evReserveRemainingW
	if unexpectedW <= thresholdW {
		return 0
	}
	return unexpectedW
}

func pvSurplusAbsorbCap(state *State, dir SlotDirective) float64 {
	if state == nil {
		return 0
	}
	operatorCap := units.ClampFraction(state.PVSurplusAbsorbSoCCap)
	plannerCap := units.ClampFraction(dir.LivePVSurplusSoCCap)
	var cap float64
	switch {
	case operatorCap > 0:
		cap = operatorCap
	case plannerCap > 0:
		cap = plannerCap
	}
	return cap
}

// pvSurplusAbsorbHeadroomW converts the fleet's quantified SoC headroom into
// a charge-power ceiling over the remainder of the slot. The 60 s floor keeps
// a late-slot call from turning a few Wh of headroom into an implausible power
// spike; per-driver, fuse, and slew clamps still apply downstream.
func pvSurplusAbsorbHeadroomW(batteries []batteryInfo, capPct, remainingS float64) float64 {
	if capPct <= 0 {
		return 0
	}
	var storedWh, totalCapWh float64
	for _, b := range batteries {
		storedWh += b.soc * b.capacityWh
		totalCapWh += b.capacityWh
	}
	if totalCapWh <= 0 {
		return 0
	}
	headroomWh := capPct*totalCapWh - storedWh
	if headroomWh <= 0 {
		return 0
	}
	if remainingS < 60 {
		remainingS = 60
	}
	return headroomWh * 3600 / remainingS
}

func floorNegativeTargets(targets []DispatchTarget) []DispatchTarget {
	for i := range targets {
		if targets[i].TargetW < 0 {
			targets[i].TargetW = 0
			targets[i].Clamped = true
		}
	}
	return targets
}

// floorBlockedCharge stops slew from reopening a charge this tick closed.
// Slew anchors on measured watts, so a battery at +2000 W is pulled back
// toward charge after noSelfCharge set 0. The snap-to-zero list inside
// slew never grew the later charge gates, which is how an idle slot
// commanded +1500 W. This only moves a target toward zero. Discharge
// has its own twin, floorBlockedDischarge, which yields to the fuse.
func floorBlockedCharge(targets []DispatchTarget, noSelfCharge bool, chargeBlocked map[string]bool) []DispatchTarget {
	if !noSelfCharge && len(chargeBlocked) == 0 {
		return targets
	}
	for i := range targets {
		if targets[i].TargetW <= 0 {
			continue
		}
		if noSelfCharge || chargeBlocked[targets[i].Driver] {
			targets[i].TargetW = 0
			targets[i].Clamped = true
		}
	}
	return targets
}

// floorBlockedDischarge is the discharge twin of floorBlockedCharge. Slew
// anchors on measured watts, so a pack the distributor parked at 0 W (SoC
// below the floor, discharge_capable=false) is walked back toward its live
// discharge. Stop it at 0 W. If the stop would put the site or one phase
// over the fuse or import limit, the blocked packs keep only the discharge
// the capable packs cannot cover, and never more than their slewed ramp.
// forceFuseDischarge then takes the rest from the capable packs.
func floorBlockedDischarge(
	targets []DispatchTarget,
	store *telemetry.Store,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) []DispatchTarget {
	if store == nil || state == nil {
		return targets
	}
	var out []DispatchTarget
	var rampW float64 // discharge the slewed ramp still asks of blocked packs
	blocked := make([]bool, len(targets))
	readings := make(map[string]*telemetry.DerReading, len(targets))
	for i, t := range targets {
		r := store.Get(t.Driver, telemetry.DerBattery)
		readings[t.Driver] = r
		if t.TargetW >= 0 || r == nil {
			continue
		}
		if !dischargeParked(r, state.limits()[t.Driver]) {
			continue
		}
		if out == nil {
			out = append([]DispatchTarget(nil), targets...)
		}
		blocked[i] = true
		rampW -= t.TargetW
		out[i].TargetW = 0
		out[i].Clamped = true
	}
	if out == nil {
		return targets
	}
	if fuseMaxW <= 0 {
		return out
	}
	meter := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	keepW := blockedDischargeKeepW(store, out, blocked, readings, meter, state, driverCapacities, fuseMaxW)
	if keepW <= 0 {
		return out
	}
	if keepW >= rampW {
		return targets
	}
	for i, t := range targets {
		if blocked[i] {
			out[i].TargetW = t.TargetW * keepW / rampW
		}
	}
	return out
}

// dischargeParked reports whether the distributor parks a pack's discharge
// at 0 W: no SoC, SoC at or under Core's own floor, discharge_capable=false
// or a zero discharge limit. The owner's soc_min is a planner rule; the
// owner floor applies it separately (floorBelowOwnerFloorDischarge).
func dischargeParked(r *telemetry.DerReading, lim PowerLimits) bool {
	dischargeBlocked, _ := batteryDirectionBlocks(r.Data)
	return r.SoC == nil || *r.SoC <= lim.hardSoCFloor() || dischargeBlocked || lim.dischargeCap() == 0
}

// blockedDischargeKeepW is the discharge the blocked packs must keep after
// floorBlockedDischarge set them to 0 W. forceFuseDischarge covers the
// aggregate overage from capable packs, so only the part beyond their room
// stays with the blocked packs. Both read the phases as the stop leaves
// them (phaseReliefForTargets), so a phase that only the stop puts over the
// line is covered the same way.
func blockedDischargeKeepW(
	store *telemetry.Store,
	out []DispatchTarget,
	blocked []bool,
	readings map[string]*telemetry.DerReading,
	meter *telemetry.DerReading,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) float64 {
	reliefW := math.Max(0, fuseReliefFromSnapshot(out, readings, meter, livePhaseSample(store, state.SiteMeterDriver, meter), state, fuseMaxW))
	var roomW float64
	for i, t := range out {
		r := readings[t.Driver]
		if blocked[i] || r == nil || driverCapacities[t.Driver] <= 0 {
			continue
		}
		lower, _ := fuseTargetBounds(r, state.limits()[t.Driver])
		roomW += math.Max(0, t.TargetW-lower)
	}
	_, _, predicted := predictedGridFromSnapshot(out, readings, meter)
	roomW = math.Min(roomW, math.Max(0, predicted+state.effectiveExportCeilingW(fuseMaxW)))
	return reliefW - roomW
}

// coverLoadChargeSlot reports whether the current plan slot is a charge-from-
// PV-surplus slot: the DP meant to soak surplus (PlannedGridW below the
// grid-charge import band), NOT buy from the grid. Such a slot carries no hard
// charge commitment — when the forecast load is wrong and the site is
// importing, the battery may reactively discharge to cover it (the charge-side
// mirror of the discharge-slot cover-load carve-out).
//
// planner_arbitrage always gets this carve-out. planner_passive_arbitrage gets
// it only when BatteryCoversEV is explicitly enabled and the EV is really
// drawing current: that resolves the EV-cover contract without changing passive
// arbitrage's default "do not discharge in charge slots" behaviour.
//
// Three rails consult this so a legitimate cover-load discharge isn't undone:
//   - the soft cap (ComputeDispatch) lets the back-off go negative,
//   - planHasNonDischargeIntent doesn't block the reactive discharge,
//   - applyPlanSignFloor (via planSignIntent) doesn't treat it as a
//     plan/exec sign mismatch.
//
// A deliberate grid-charge slot (PlannedGridW ≥ band) is excluded: its
// realisable refill intent is preserved. Operator report 2026-05-30.
func coverLoadChargeSlot(state *State, dir SlotDirective) bool {
	const idleWhGate = 50.0         // a near-zero per-slot energy is idle, not charge
	const gridChargeImportW = 100.0 // PlannedGridW ≥ this ⇒ deliberate grid-charge
	if state == nil ||
		!dir.HasPlannedGridW ||
		dir.intentEnergyWh() <= idleWhGate ||
		dir.PlannedGridW >= gridChargeImportW {
		return false
	}
	if state.Mode == ModePlannerArbitrage {
		return true
	}
	return state.Mode == ModePlannerPassiveArbitrage &&
		state.batteryMayCoverEV() &&
		state.EVChargingW > evActiveThresholdW
}

func planHasNonDischargeIntent(state *State) bool {
	if state == nil || !state.Mode.IsPlannerMode() {
		return false
	}
	// planner_self is pure reactive PI on grid=0 in non-idle slots —
	// the plannerSelfIdleGate ALONE decides whether to discharge. The
	// plan's per-slot charge intent (BatteryEnergyWh > 0) must NOT
	// gate discharge here: SC mode's contract is "always chase
	// grid=0" so a forecast miss that leaves the meter importing has
	// to be covered by the battery. Without this exemption, a slot
	// the planner forecast as +675 W of PV absorption would refuse to
	// discharge even when the cloud rolled in and the live meter is
	// importing 500 W — the symptom the operator hit on v0.79.5
	// before this carve-out.
	//
	// planner_passive_arbitrage was previously NOT in the carve-out to
	// protect deliberate grid-charge decisions: when the DP picks cheap
	// hours for refilling, a plan slot of "charge X Wh" is realisable
	// intent (not just a forecast that happened to land positive), and
	// overriding it with reactive discharge would undo that decision.
	// Operators who want strict "never grid-charge regardless of price"
	// should keep planner_self.
	// Idle in an arbitrage plan preserves energy for later. A forecast miss
	// requests a new plan; it must not silently spend that stored energy.
	if state.Mode == ModePlannerSelf {
		return false
	}
	const idleWh = 50.0
	const idleGridW = 100.0
	if state.SlotDirective != nil {
		if dir, ok := planDirectiveForIntent(state); ok {
			if state.Mode == ModePlannerPassiveArbitrage || state.Mode == ModePlannerArbitrage {
				if coverLoadChargeSlot(state, dir) {
					return false
				}
				return dir.intentEnergyWh() >= -idleWh
			}
			// planner_cheap (and any other planner mode): idle slots keep the
			// non-discharge block; only deliberate discharge slots are exempt.
			return dir.intentEnergyWh() >= -idleWh
		}
	}
	if state.PlanTarget != nil {
		if modeStr, gridW, ok := planTargetForIntent(state); ok {
			switch Mode(modeStr) {
			case ModeCharge:
				return true
			case ModeSelfConsumption:
				// passive_arbitrage on a self_consumption slot: only block
				// reactive discharge when the plan's grid target is
				// import-directed (i.e. a deliberate grid-charge). Idle
				// export slots (gridW near zero or negative) are free.
				if state.Mode == ModePlannerPassiveArbitrage {
					return gridW > idleGridW
				}
				return gridW >= -idleGridW
			}
		}
	}
	return false
}

// chargeAll forces every online battery to its per-driver MaxChargeW
// (or MaxCommandW default when the driver doesn't override). Used by
// the "Charge" manual mode as a sanity-check / pre-peak-fill knob.
// Issue #145 — previously hardcoded at +5 kW regardless of hardware.
func chargeAll(store *telemetry.Store, capacities map[string]float64, limits map[string]PowerLimits) []DispatchTarget {
	out := make([]DispatchTarget, 0)
	for name := range capacities {
		h := store.DriverHealth(name)
		if h == nil || !h.CanControl() {
			continue
		}
		target := limits[name].chargeCap()
		// Site convention: + = charge.
		out = append(out, DispatchTarget{Driver: name, TargetW: target})
	}
	return out
}

// clampTargetsToPowerLimits is the common last-mile clamp for command slices.
// It treats a missing limit as MaxCommandW and an explicit zero as a closed
// direction. Mutating in place matches the other safety floors in this file.
func clampTargetsToPowerLimits(targets []DispatchTarget, limits map[string]PowerLimits) []DispatchTarget {
	for i := range targets {
		lim := limits[targets[i].Driver]
		maxC := lim.chargeCap()
		maxD := lim.dischargeCap()
		if targets[i].TargetW > maxC {
			targets[i].TargetW = maxC
			targets[i].Clamped = true
		} else if targets[i].TargetW < -maxD {
			targets[i].TargetW = -maxD
			targets[i].Clamped = true
		}
	}
	return targets
}

// dischargeFloorSoC is where Core stops a battery's discharge on its own,
// unless the owner chose a lower planner floor (PowerLimits.hardSoCFloor).
// Shared with the planner through socfloor.
const dischargeFloorSoC = socfloor.CoreDischargeFloor

// clampWithSoC applies the hard safety clamps for one battery command:
//   - don't discharge at or below Core's own floor, SoC 5 % or the lower
//     level the owner chose; BMS handles fine-grained SoC but we never ask it
//     to pull an empty pack.
//   - cap charge at the battery's MaxChargeW (falls back to MaxCommandW default).
//   - cap discharge at the battery's MaxDischargeW (same fallback).
//
// The caps are asymmetric on purpose — real hybrid inverters often have
// different charge and discharge capability (e.g. Ferroamp 15 kW charge /
// 10 kW discharge). Issue #145.
func clampWithSoC(target float64, b batteryInfo) (float64, bool) {
	clamped := target
	wasClamped := false
	// Block discharge when the battery is empty.
	if b.soc <= b.hardSoCFloor() && target < 0 {
		clamped = 0
		wasClamped = true
	}
	if clamped > b.chargeCap() {
		clamped = b.chargeCap()
		wasClamped = true
	} else if clamped < -b.dischargeCap() {
		clamped = -b.dischargeCap()
		wasClamped = true
	}
	return clamped, wasClamped
}

// applyFuseGuard scales charge down on predicted import over the fuse,
// and discharge down on predicted export over it. The old guard only
// looked at PV plus discharge and assumed no load (#145).
func applyFuseGuard(targets []DispatchTarget, store *telemetry.Store, state *State, fuseMaxW float64) []DispatchTarget {
	if fuseMaxW <= 0 || state == nil {
		return targets
	}
	siteMeter := state.SiteMeterDriver
	// Aggregate live battery power for the batteries this dispatch is
	// about to control so we can hold load+pv+uncontrolled-batteries
	// constant. Offline or otherwise untargeted batteries are already
	// reflected in currentGrid; subtracting them here without adding a
	// replacement target would double-remove their contribution and miss
	// fuse overages.
	batteries := make(map[string]*telemetry.DerReading, len(targets))
	var currentBat float64
	for _, t := range targets {
		if _, seen := batteries[t.Driver]; seen {
			continue
		}
		r := store.Get(t.Driver, telemetry.DerBattery)
		batteries[t.Driver] = r
		if r != nil {
			currentBat += r.SmoothedW
		}
	}
	var currentGrid float64
	var phases phaseSample
	if siteMeter != "" {
		if meter := store.Get(siteMeter, telemetry.DerMeter); meter != nil {
			currentGrid = meter.SmoothedW
			phases = livePhaseSample(store, siteMeter, meter)
		}
	}
	out := make([]DispatchTarget, len(targets))
	copy(out, targets)

	// Hold-mode hysteresis: a recent clamp latched a max-magnitude per
	// direction. Re-apply it now even if the live overage is zero so
	// the planner can't ramp back through the boundary on the next
	// tick. Window is refreshed every time the clamp fires, so the
	// hold persists as long as the planner keeps trying to push past.
	now := state.now()
	if state.FuseHoldUntil.After(now) {
		if state.FuseHoldMaxDischargeW > 0 {
			var totalDischarge float64
			for _, t := range out {
				if t.TargetW < 0 {
					totalDischarge += -t.TargetW
				}
			}
			if totalDischarge > state.FuseHoldMaxDischargeW {
				scale := state.FuseHoldMaxDischargeW / totalDischarge
				for i := range out {
					if out[i].TargetW < 0 {
						out[i].TargetW *= scale
						out[i].Clamped = true
					}
				}
			}
		}
		if state.FuseHoldMaxChargeW > 0 {
			var totalCharge float64
			for _, t := range out {
				if t.TargetW > 0 {
					totalCharge += t.TargetW
				}
			}
			if totalCharge > state.FuseHoldMaxChargeW {
				scale := state.FuseHoldMaxChargeW / totalCharge
				for i := range out {
					if out[i].TargetW > 0 {
						out[i].TargetW *= scale
						out[i].Clamped = true
					}
				}
			}
		}
	} else if !state.FuseHoldUntil.IsZero() {
		// Hold window expired — reset the latch so a future planner
		// re-ramp doesn't get permanently capped by stale state.
		state.FuseHoldMaxDischargeW = 0
		state.FuseHoldMaxChargeW = 0
		state.FuseHoldUntil = time.Time{}
	}

	// Predict from the held targets. Relief taken from the request would
	// count the hold's cut a second time, and a charge limited by one phase
	// would switch between the cap and 0 on every dispatch.
	var sumTarget float64
	for _, t := range out {
		sumTarget += t.TargetW
	}
	predicted := currentGrid - currentBat + sumTarget

	// Per phase, each way, once the targets replace the batteries' power
	// in the same raw reading.
	phaseImportW, phaseExportW := phaseReliefForTargets(phases, state, out, batteries)
	// Aggregate budget honours the safety margin too — keep dispatch
	// commands strictly inside the breaker envelope so the inverter's
	// own per-phase limiter doesn't fire first and cause a flap.
	//
	// Import ceiling is the tighter of (fuse − safety margin) and the
	// clock hour's import limit; export ceiling is the tighter of (fuse −
	// safety margin) and the operator's max_export_w protection limit —
	// set when an inverter trips on sustained export below the breaker
	// (recurring Ferroamp 0x8030 fault). Both share one enforcement surface.
	effImportW := state.effectiveImportCeilingW(fuseMaxW)
	effExportW := state.effectiveExportCeilingW(fuseMaxW)
	importOverage := math.Max(predicted-effImportW, phaseImportW)
	exportOverage := math.Max(-effExportW-predicted, phaseExportW)

	if importOverage <= 0 && exportOverage <= 0 {
		return out
	}

	// Cut by the overage only, so the grid lands on the line, not below it.
	// The prediction from the held targets above keeps the next dispatch
	// from re-ramping through the line, and the 30 s hold below keeps the
	// planner at the clamped total. A site that wants headroom sets
	// safety_margin_a, which lowers the line itself.
	switch {
	case importOverage > 0:
		// Too much import (aggregate or per-phase) → shrink charging.
		var totalCharge float64
		for _, t := range out {
			if t.TargetW > 0 {
				totalCharge += t.TargetW
			}
		}
		if totalCharge <= 0 {
			// No charge commands to pull back — the overage is load-driven
			// and nothing this layer can do. Leave targets untouched;
			// the reactive fuse-saver below (forceFuseDischarge) can
			// still flip idle batteries to discharge.
			return out
		}
		newTotal := totalCharge - importOverage
		if newTotal < 0 {
			newTotal = 0
		}
		scale := newTotal / totalCharge
		for i := range out {
			if out[i].TargetW > 0 {
				out[i].TargetW *= scale
				out[i].Clamped = true
			}
		}
		// Latch the new charge cap for the hold window. Each fire
		// extends the window so the planner can't ramp through.
		state.FuseHoldMaxChargeW = newTotal
		state.FuseHoldUntil = now.Add(30 * time.Second)
	case exportOverage > 0:
		var totalDischarge float64
		for _, t := range out {
			if t.TargetW < 0 {
				totalDischarge += -t.TargetW
			}
		}
		if totalDischarge <= 0 {
			// Nothing to scale — PV alone is pushing past the fuse.
			// Fuse-guard can't curtail PV; pv_limit_w from the plan
			// is the lever in that scenario (annotateCurtailment).
			return out
		}
		newTotal := totalDischarge - exportOverage
		if newTotal < 0 {
			newTotal = 0
		}
		scale := newTotal / totalDischarge
		for i := range out {
			if out[i].TargetW < 0 {
				out[i].TargetW *= scale
				out[i].Clamped = true
			}
		}
		state.FuseHoldMaxDischargeW = newTotal
		state.FuseHoldUntil = now.Add(30 * time.Second)
	}
	return out
}

// fuseSafetyMarginW converts SiteFuseSafetyA into aggregate watts using
// the configured per-phase voltage and phase count. Returns 0 when the
// margin is unset OR the dependent fuse params are unset (back-compat
// with tests / e2e harness that wire only SiteFuseAmps). No hardcoded
// 230 V / 3 phases here — both come from config.
func (s *State) fuseSafetyMarginW() float64 {
	if s == nil || s.SiteFuseSafetyA <= 0 || s.SiteFuseVoltage <= 0 || s.SiteFusePhases <= 0 {
		return 0
	}
	return s.SiteFuseSafetyA * s.SiteFuseVoltage * float64(s.SiteFusePhases)
}

// importLimitSets reports whether the clock hour's import limit is the
// ceiling ceilingW, rather than the fuse.
func (s *State) importLimitSets(ceilingW float64) bool {
	limitW, _, ok := s.importHourLimitsW()
	return ok && limitW <= ceilingW
}

// effectiveImportCeilingW returns the binding ceiling for grid import in
// watts: the fuse limit minus its safety margin, further capped by the
// clock hour's import limit when the operator has opted into a tariff
// ceiling (PeakImportCeilingW > 0). Used by every import-side clamp in the
// dispatch path so the hour's budget and the fuse share one surface.
//
// The hour's budget is the ceiling at face value — the operator typed the
// contract limit. The fuse retains its independent safety margin because it
// guards against a hardware breaker, not a billing line.
func (s *State) effectiveImportCeilingW(fuseMaxW float64) float64 {
	eff := fuseMaxW - s.fuseSafetyMarginW()
	if eff < 0 {
		eff = 0
	}
	if limitW, _, ok := s.importHourLimitsW(); ok && limitW < eff {
		eff = limitW
	}
	return eff
}

// effectiveExportCeilingW returns the binding ceiling for grid export in
// watts: the fuse limit minus its safety margin, further capped by
// MaxExportW when the operator has opted into a site export protection
// limit (MaxExportW > 0). Mirrors effectiveImportCeilingW on the export
// side so the fuse guard scales battery discharge back below an inverter's
// sustained-export trip point, not just the physical breaker. MaxExportW
// is taken at face value (no extra safety subtraction) — the operator
// typed the protection limit; the fuse keeps its own independent margin.
func (s *State) effectiveExportCeilingW(fuseMaxW float64) float64 {
	eff := fuseMaxW - s.fuseSafetyMarginW()
	if eff < 0 {
		eff = 0
	}
	if s != nil && s.MaxExportW > 0 && s.MaxExportW < eff {
		eff = s.MaxExportW
	}
	return eff
}

// phaseSample is one meter reading's phase currents with the raw total of
// the same reading. The zero value has no phases.
type phaseSample struct {
	meter  *telemetry.DerReading
	totalW float64
	store  *telemetry.Store
}

// livePhaseSample pairs meter with its raw total while the meter still
// reports. A watchdog-offline meter gives no phases, since its cached
// currents are no longer the site. So does a store that has moved on to a
// newer reading, since its total no longer matches meter's currents.
func livePhaseSample(store *telemetry.Store, driver string, meter *telemetry.DerReading) phaseSample {
	if store == nil || meter == nil {
		return phaseSample{}
	}
	totalW, at, ok := store.OnlineMeterW(driver)
	if !ok || !at.Equal(meter.UpdatedAt) {
		return phaseSample{}
	}
	return phaseSample{meter: meter, totalW: totalW, store: store}
}

// signedPhasesA is the sample's phase currents, import positive
// (phaseCurrentsA). When no phase reads as export while the total does, the
// meter gives no direction per phase. A phase then counts as export only
// when it must: when the other phases' currents, at most V × A of real power
// each, cannot carry the exported total on their own (tolerance as in
// phasePowersAddUp). A phase that may import counts as import,
// phaseCurrentsA's safe side, since a reactive load can draw its whole
// current beside exporting phases. false without usable phase currents.
func (p phaseSample) signedPhasesA(state *State) ([]float64, bool) {
	if p.meter == nil || state == nil {
		return nil, false
	}
	amps, _, valid := phaseCurrentsA(p.meter, state, p.totalW)
	if !valid || len(amps) == 0 {
		return nil, false
	}
	exports := p.totalW < 0
	var sumW float64
	for _, a := range amps {
		exports = exports && a >= 0
		sumW += a * state.SiteFuseVoltage
	}
	if !exports {
		return amps, true
	}
	tolW := math.Max(250, sumW/10)
	for i, a := range amps {
		if sumW-a*state.SiteFuseVoltage < -p.totalW-tolW {
			amps[i] = -a
		}
	}
	return amps, true
}

// unshownBatteryW is the batteries' increase the site meter may not show
// yet: each battery's latest order less the least the meter may show of it,
// the lowest order of the last evSettle (as pendingBatteryCommandsW) or the
// lowest of the battery's own readings over that time, the current one
// included. A battery that ramps slower than evSettle has not reached an
// order older than evSettle, so the order stays unshown until evSettle after
// the battery reads it.
func (s *State) unshownBatteryW(now time.Time, store *telemetry.Store) float64 {
	var unshown float64
	for driver, log := range s.batteryCommands {
		low, _, latest, ok := log.span(now)
		if !ok {
			continue
		}
		if read, _, _, seen := s.batteryReadings[driver].span(now); seen {
			low = math.Min(low, read)
		}
		if w, _, live := store.OnlineRawW(driver, telemetry.DerBattery); live {
			low = math.Min(low, w)
		}
		unshown += math.Max(0, latest-low)
	}
	return unshown
}

// recordBatteryReadings logs each dispatched battery's reading for
// unshownBatteryW.
func (s *State) recordBatteryReadings(targets []DispatchTarget, store *telemetry.Store) {
	if store == nil {
		return
	}
	now := s.now()
	for _, t := range targets {
		w, _, live := store.OnlineRawW(t.Driver, telemetry.DerBattery)
		if !live {
			continue
		}
		if s.batteryReadings == nil {
			s.batteryReadings = map[string]commandLog{}
		}
		s.batteryReadings[t.Driver] = s.batteryReadings[t.Driver].add(now, w)
	}
}

// fitBatteryRisesToFuse keeps battery charge rises inside the room the site
// meter shows on its busiest phase: the working limit (fuseLineA) less the
// phase's reading and less our own rises that reading may not show yet, the
// chargers' offers (counted as evShownW does) and the batteries' orders
// (unshownBatteryW). A three-phase battery puts its power evenly on
// every phase. A rise is charge above the battery's latest order, or above
// its reading before our first order. Holding an order is never a rise, and
// a discharge we end uses room first. Nothing here cuts below the hold: an
// overage is the relief's (applyFuseGuard, forceFuseDischarge), which reads
// the battery's own power. Without usable phase currents the aggregate guard
// is the check.
func fitBatteryRisesToFuse(targets []DispatchTarget, store *telemetry.Store, state *State) []DispatchTarget {
	if store == nil || state == nil || len(targets) == 0 || state.SiteFuseVoltage <= 0 || state.SiteFusePhases <= 0 {
		return targets
	}
	meter := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	if meter == nil {
		return targets
	}
	amps, ok := livePhaseSample(store, state.SiteMeterDriver, meter).signedPhasesA(state)
	if !ok {
		return targets
	}
	now := state.now()
	perA := state.SiteFuseVoltage * float64(state.SiteFusePhases)
	unshownA := state.unshownBatteryW(now, store) / perA
	for _, c := range state.evLimit.offers {
		_, a := c.log.unshown(now, c.batterySettle())
		unshownA += a // A one-phase offer may land on any phase.
	}
	worstA := math.Inf(-1)
	for _, a := range amps {
		worstA = math.Max(worstA, a)
	}
	roomW := (state.fuseLineA() - worstA - unshownA) * perA
	holds := make([]float64, len(targets))
	var riseW float64
	for i, t := range targets {
		var base float64
		if _, _, latest, sent := state.batteryCommands[t.Driver].span(now); sent {
			base = latest
		} else if w, _, live := store.OnlineRawW(t.Driver, telemetry.DerBattery); live {
			base = w
		}
		roomW -= math.Max(0, math.Min(0, t.TargetW)-math.Min(0, base))
		holds[i] = math.Min(t.TargetW, math.Max(0, base))
		riseW += t.TargetW - holds[i]
	}
	if riseW <= 0 || roomW >= riseW {
		return targets
	}
	scale := math.Max(0, roomW) / riseW
	out := append([]DispatchTarget(nil), targets...)
	for i := range out {
		if out[i].TargetW > holds[i] {
			out[i].TargetW, out[i].Clamped = holds[i]+(out[i].TargetW-holds[i])*scale, true
		}
	}
	return out
}

// moveW is the batteries' change from the raw power the phases hold to
// the targets. The phase currents are raw, so the move is too. Each
// battery's raw power comes live from the store and must be the reading in
// batteries. false when a targeted battery has no reading, has gone
// offline or has moved on to a newer reading: its power in the phases is
// then unknown.
//
// sentW is the same change from the command each battery got in the last
// dispatch, for a battery that got one, and from its reading otherwise.
//
// rawW is each battery's raw power in this reading.
func (p phaseSample) moveW(state *State, targets []DispatchTarget, batteries map[string]*telemetry.DerReading) (moveW, sentW float64, rawW map[string]float64, ok bool) {
	if p.store == nil {
		return 0, 0, nil, false
	}
	rawW = make(map[string]float64, len(targets))
	for _, t := range targets {
		moveW += t.TargetW
		sentW += t.TargetW
		if _, seen := rawW[t.Driver]; seen {
			continue
		}
		r := batteries[t.Driver]
		if r == nil {
			return 0, 0, nil, false
		}
		w, at, ok := p.store.OnlineRawW(t.Driver, telemetry.DerBattery)
		if !ok || !at.Equal(r.UpdatedAt) {
			return 0, 0, nil, false
		}
		rawW[t.Driver] = w
		moveW -= w
		if last, sent := state.lastDispatchedW(t.Driver); sent {
			sentW -= last
		} else {
			sentW -= w
		}
	}
	return moveW, sentW, rawW, true
}

// lastDispatchedW is the command driver got in the last dispatch, if it
// got one.
func (s *State) lastDispatchedW(driver string) (float64, bool) {
	if s == nil {
		return 0, false
	}
	log := s.batteryCommands[driver]
	if len(log) == 0 || s.LastDispatch == nil || !log[len(log)-1].at.Equal(*s.LastDispatch) {
		return 0, false
	}
	return log[len(log)-1].w, true
}

// phaseReliefForTargets is the relief that keeps every phase inside
// fuseLineA once the targets replace the batteries' power. 0, 0 when that
// power is unknown.
//
// The relief counts the batteries' move from their readings
// (phaseFuseReliefW). A reading can lag the meter: the meter already shows
// the battery at its last command while the reading still holds the power
// before it. The phase then sits at the line, the reading shows no relief
// in force, and the relief is taken back; on the next tick the reading
// shows it and the relief goes on top of it. The order runs further out
// each time. So a move from the last command may not pass the room the
// meter shows either (phaseSentReliefW).
//
// The relief also counts on the meter showing the batteries' move. When it
// does not, because the meter repeats one reading or the worst phase is one
// the batteries do not reach, each tick finds the same overage and adds it
// to a battery already moved for it: the order runs out to the battery's
// limit. Once the meter fails to show a move it should
// (phaseUnresponsive), the relief toward the worst phase stops. On a
// meter that repeats its reading it stops at the last command. On a
// battery off the worst phase it goes back to the batteries' power when
// that phase last moved: what they moved since did not reach it, and it
// pushes their own phase toward its line.
func phaseReliefForTargets(p phaseSample, state *State, targets []DispatchTarget, batteries map[string]*telemetry.DerReading) (importW, exportW float64) {
	moveW, sentW, rawW, ok := p.moveW(state, targets, batteries)
	if !ok {
		return 0, 0
	}
	importW, exportW = phaseFuseReliefW(p, state, moveW)
	sentImportW, sentExportW := phaseSentReliefW(p, state, sentW)
	importW, exportW = math.Max(importW, sentImportW), math.Max(exportW, sentExportW)
	if amps, ok := p.signedPhasesA(state); ok {
		if worst, stuck, backTo := state.phaseUnresponsive(amps, p.totalW, rawW); stuck {
			capW := sentW
			if backTo != nil {
				capW = targetsMoveFromW(targets, backTo, rawW)
			}
			if worst > 0 {
				importW = math.Min(importW, math.Max(0, capW))
			} else {
				exportW = math.Min(exportW, math.Max(0, -capW))
			}
		}
	}
	return importW, exportW
}

// targetsMoveFromW is the targets' change from the batteries' power in
// from. A battery that from has not seen counts at its power in rawW.
func targetsMoveFromW(targets []DispatchTarget, from, rawW map[string]float64) (moveW float64) {
	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		moveW += t.TargetW
		if seen[t.Driver] {
			continue
		}
		seen[t.Driver] = true
		if w, ok := from[t.Driver]; ok {
			moveW -= w
		} else {
			moveW -= rawW[t.Driver]
		}
	}
	return moveW
}

// phaseResponseA is the current a battery move must change on every phase
// before any meter is sure to show it: one ampere, the step in which P1
// meters report phase current. A phase that changed by less than half of
// it has not moved.
const phaseResponseA = 1.0

// phaseResponse holds the readings phaseUnresponsive measures from, each
// with the batteries' raw power at that reading: the one in which the
// worst phase last moved (amps), and the one in which the meter's phases
// or total last changed (changed: the phases, then the total). offPhase
// is set once the batteries are found off the worst phase, phase
// offPhaseAt, and holds until that phase's reference ends.
type phaseResponse struct {
	amps, changed     []float64
	rawW, changedRawW map[string]float64
	offPhase          bool
	offPhaseAt        int
}

// phaseUnresponsive reports whether the meter fails to show the batteries
// on the worst phase. worstA is the worst phase's signed current, +
// import. It is stuck when the batteries' raw power has changed by
// phaseResponseA or more per phase since either
//
//   - the meter last changed at all, phases or total: the meter repeats
//     one reading (C5 makes such a meter stale). A P1 meter reports phase
//     current in whole amperes, so a live one can repeat its phases while
//     its total moves. backTo is nil: the relief holds the last command.
//   - the worst phase last moved, while another phase moved by twice the
//     even share of that change or more. A balanced battery moves each
//     phase by that share, so this battery sits off the worst phase.
//     backTo is the batteries' power when the worst phase last moved. The
//     verdict holds until that reference ends, so the relief does not go
//     out again once the batteries are back.
//
// A live meter on which the worst phase does not move is not enough: a
// load on that phase can cancel the move, at once or step by step, and
// there the relief must go on. The worst phase's reference ends when that
// phase moves, when it is at or inside the line (fuseLineA), or when
// another phase becomes the worst. Without the second, a reference kept
// while the relief holds the phase at the line would count a load that
// later changes on another phase against all the batteries moved since.
func (s *State) phaseUnresponsive(amps []float64, totalW float64, rawW map[string]float64) (worstA float64, stuck bool, backTo map[string]float64) {
	if s == nil || len(amps) == 0 {
		return 0, false, nil
	}
	worst := 0
	for i, a := range amps {
		if math.Abs(a) > math.Abs(amps[worst]) {
			worst = i
		}
	}
	ref := &s.phaseResponse
	perA := s.SiteFuseVoltage * float64(s.SiteFusePhases)
	if changed := append(slices.Clone(amps), totalW); !slices.Equal(changed, ref.changed) {
		ref.changed, ref.changedRawW = changed, maps.Clone(rawW)
	}
	if math.Abs(batteriesMovedW(&ref.changedRawW, rawW)) >= phaseResponseA*perA {
		return amps[worst], true, nil
	}
	if len(ref.amps) != len(amps) || math.Abs(amps[worst]-ref.amps[worst]) >= phaseResponseA/2 ||
		math.Abs(amps[worst]) <= s.fuseLineA() || (ref.offPhase && worst != ref.offPhaseAt) {
		ref.amps, ref.rawW, ref.offPhase = slices.Clone(amps), maps.Clone(rawW), false
		return amps[worst], false, nil
	}
	movedW := batteriesMovedW(&ref.rawW, rawW)
	if ref.offPhase {
		return amps[worst], true, ref.rawW
	}
	if math.Abs(movedW) < phaseResponseA*perA {
		return amps[worst], false, nil
	}
	for i, a := range amps {
		if i != worst && (a-ref.amps[i])/(movedW/perA) >= 2 {
			ref.offPhase, ref.offPhaseAt = true, worst
			return amps[worst], true, ref.rawW
		}
	}
	return amps[worst], false, nil
}

// batteriesMovedW is the batteries' raw power change from ref. A battery
// that ref has not seen joins it at its present power.
func batteriesMovedW(ref *map[string]float64, rawW map[string]float64) (movedW float64) {
	for driver, w := range rawW {
		was, ok := (*ref)[driver]
		if !ok {
			if *ref == nil {
				*ref = make(map[string]float64, len(rawW))
			}
			(*ref)[driver] = w
			continue
		}
		movedW += w - was
	}
	return movedW
}

// phaseSentReliefW is the relief that keeps sentW, the batteries' move from
// their last commands, inside the room the meter shows on each phase. A
// phase already over the line has no room; its overage is
// phaseFuseReliefW's. So this relief never asks for more than to stay at
// the last command, and a battery that cannot reach its command does not
// wind the relief up. With a phase over the export line, holding the last
// command against the import line would pin that overage where it is, so
// the import side gives way to phaseFuseReliefW's least-over move; the
// same holds the other way round.
func phaseSentReliefW(p phaseSample, state *State, sentW float64) (importW, exportW float64) {
	amps, ok := p.signedPhasesA(state)
	if !ok {
		return 0, 0
	}
	perA := state.SiteFuseVoltage * float64(state.SiteFusePhases)
	limitA := state.fuseLineA()
	hi, lo := math.Inf(-1), math.Inf(1)
	overImport, overExport := false, false
	for _, a := range amps {
		overImport, overExport = overImport || a > limitA, overExport || a < -limitA
		a = math.Max(-limitA, math.Min(limitA, a)) + sentW/perA
		hi, lo = math.Max(hi, a), math.Min(lo, a)
	}
	importW, exportW = math.Max(0, hi-limitA)*perA, math.Max(0, -limitA-lo)*perA
	if importW < 1 || overExport {
		importW = 0
	}
	if exportW < 1 || overImport {
		exportW = 0
	}
	return importW, exportW
}

// phaseFuseReliefW is the aggregate battery move that brings every phase
// inside the working limit, fuseLineA: the fuse less safety_margin_a, the
// same line the car uses. importW asks for less charge or more
// discharge, exportW for the reverse. moveW is the batteries' change from
// the power this reading already holds (phaseSample.moveW); like the
// relief, it spreads evenly over the site's phases.
//
// The phases are the meter's signed currents (signedPhasesA). When no move
// fits every phase, the move leaves the worst phase least over, so on a
// meter that gives each phase's direction a move never raises the current
// on the phase it protects. Two limits remain: a meter without phase power
// under an exporting total, where a phase the total does not force to
// export is read as import, and a battery on one phase, which is read as
// balanced. 0, 0 without usable phase currents.
func phaseFuseReliefW(p phaseSample, state *State, moveW float64) (importW, exportW float64) {
	amps, ok := p.signedPhasesA(state)
	if !ok {
		return 0, 0
	}
	perA := state.SiteFuseVoltage * float64(state.SiteFusePhases) // aggregate W per phase ampere
	limitA := state.fuseLineA()
	hi, lo := math.Inf(-1), math.Inf(1)
	for _, a := range amps {
		a += moveW / perA
		hi, lo = math.Max(hi, a), math.Min(lo, a)
	}
	// The smallest shift that keeps every phase inside, or the middle one.
	shiftA := math.Max(-limitA-lo, math.Min(0, limitA-hi))
	if -limitA-lo > limitA-hi {
		shiftA = -(hi + lo) / 2
	}
	importW, exportW = math.Max(0, -shiftA)*perA, math.Max(0, shiftA)*perA
	// A target that fills the limit exactly can land a rounding error past it.
	if importW < 1 {
		importW = 0
	}
	if exportW < 1 {
		exportW = 0
	}
	return importW, exportW
}

// applyPlanSignFloor enforces "executed battery total must agree in sign
// with the plan's intent for this slot" — the safety rail described at
// the call-site comment. Only active in planner_cheap / planner_arbitrage.
// planner_self is excluded because its non-idle slots are live-reactive
// self-consumption: plan sign must not prevent covering live import or
// absorbing live export. When the sum of post-distribute, post-clamp
// targets has the opposite sign to the active slot's plan intent, every
// target is forced to zero (idle).
//
// Sources of plan intent (first-non-empty wins):
//   - state.SlotDirective(now).BatteryEnergyWh — energy-allocation path
//   - state.PlanTarget(now) "charge" mode → charge intent
//   - state.PlanTarget(now) "self_consumption" with negative gridW →
//     discharge-to-export intent (matches mpc.actionToSlot's mapping)
//
// If no source is available (no planner callbacks wired, or both
// returned !ok) the floor is a no-op — there's no intent to compare
// against. Threshold of 100 W matches mpc.IdleGateThresholdW so a
// near-zero plan target counts as "idle, no opinion on sign".
func applyPlanSignFloor(targets []DispatchTarget, state *State) []DispatchTarget {
	if len(targets) == 0 || state == nil || !state.Mode.IsPlannerMode() ||
		state.Mode == ModePlannerSelf {
		return targets
	}
	intent := planSignIntent(state)
	if intent == 0 {
		return targets
	}
	var sumTarget float64
	for _, t := range targets {
		sumTarget += t.TargetW
	}
	const idleBand = 100.0
	if math.Abs(sumTarget) < idleBand {
		return targets
	}
	execSign := 0
	if sumTarget > idleBand {
		execSign = 1
	} else if sumTarget < -idleBand {
		execSign = -1
	}
	if execSign == 0 || execSign == intent {
		return targets
	}
	slog.Warn("plan/exec sign mismatch — clamping to idle for this tick",
		"plan_intent", intent, "exec_sum_w", sumTarget, "mode", string(state.Mode))
	out := make([]DispatchTarget, len(targets))
	for i, t := range targets {
		out[i] = DispatchTarget{Driver: t.Driver, TargetW: 0, Clamped: true}
	}
	return out
}

// planSignIntent returns +1 for charge, -1 for discharge, 0 for idle /
// unknown. Reads SlotDirective first (energy path), falls back to
// PlanTarget (legacy path). Centralises the multi-source lookup so the
// floor and any future intent-aware code stay aligned.
func planSignIntent(state *State) int {
	const idleWh = 50.0     // a near-zero per-slot energy is idle, not signed
	const idleGridW = 100.0 // matches mpc.IdleGateThresholdW for sign decisions
	if state.SlotDirective != nil {
		if dir, ok := planDirectiveForIntent(state); ok {
			if dir.intentEnergyWh() > idleWh {
				// A charge-from-PV-surplus slot has no hard charge commitment
				// (see coverLoadChargeSlot) — report idle intent so the sign
				// floor doesn't clamp a legitimate cover-load discharge.
				if coverLoadChargeSlot(state, dir) {
					return 0
				}
				return +1
			}
			if dir.intentEnergyWh() < -idleWh {
				return -1
			}
			return 0
		}
	}
	if state.PlanTarget != nil {
		if modeStr, gridW, ok := planTargetForIntent(state); ok {
			switch Mode(modeStr) {
			case ModeCharge:
				return +1
			case ModeSelfConsumption:
				// mpc.actionToSlot encodes a planned discharge-to-export
				// as ("self_consumption", negative_grid_w). Mirror that
				// mapping here: negative grid target = discharge intent.
				if gridW < -idleGridW {
					return -1
				}
				return 0
			}
		}
	}
	return 0
}

// fuseSaverEarlyExit is the one shape every ComputeDispatch branch that
// walks away from a cycle uses: run the fuse-saver, and when it fires,
// record the dispatch so /api/status, the history snapshot and the RLS
// model loop see the commanded discharge — and so the holdoff counts it
// as a real dispatch rather than re-firing on the next tick.
//
// Two branches leave early — the holdoff window and the reactive deadband.
// Neither means the site is safe; each means the normal control law has
// nothing to say. This is one law, so it lives in one place: the deadband
// exit was missing it for the whole life of the function, and copies of a
// safety rule are how that happens.
//
// Idle used to be the third. It no longer leaves early at all: it commands a
// held zero and reaches the fuse-saver through the ordinary safety pipeline,
// which is the same protection by a shorter route.
func fuseSaverEarlyExit(
	store *telemetry.Store,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) []DispatchTarget {
	out, live := fuseSaverAtLivePower(store, state, driverCapacities, fuseMaxW)
	out = state.stopFullBatteries(out, store, driverCapacities)
	if out == nil || state == nil {
		return out
	}
	// The early path starts from live power, so relief is discharge below
	// the live power the decision read. Without a command the last one
	// stands, and so does its relief.
	state.recordFuseRelief(live, out)
	state.LastTargets = out
	now := state.now()
	state.LastDispatch = &now
	return out
}

// siteMeterHeld reports whether the site meter has no sample newer than the
// one the last dispatch acted on. A failed poll keeps the old reading and its
// UpdatedAt, and the dispatch gate passes it until the watchdog expires. Acting
// on it again moves the battery one more held error each tick: a held +2 kW
// import wound a battery to -10 kW in ten ticks while the site exported 8 kW.
// A failed read does not count by itself: a poll that emits and then errors
// still delivers a new sample.
// The EV fuse limit follows the same rule (ev_fuse_budget.go).
func (s *State) siteMeterHeld(meter *telemetry.DerReading) bool {
	if meter == nil {
		return false
	}
	if !meter.UpdatedAt.After(s.dispatchMeterAt) {
		return true
	}
	s.dispatchMeterAt = meter.UpdatedAt
	return false
}

// holdTowardZero keeps each target between 0 and the last command sent to
// that battery. Without a new meter sample, dispatch may stop or reduce a
// battery but must not raise one. A battery with no earlier command gets 0.
func holdTowardZero(targets []DispatchTarget, prev map[string]float64) []DispatchTarget {
	for i := range targets {
		p := prev[targets[i].Driver]
		w := math.Max(math.Min(targets[i].TargetW, math.Max(p, 0)), math.Min(p, 0))
		if w != targets[i].TargetW {
			targets[i].TargetW = w
			targets[i].Clamped = true
		}
	}
	return targets
}

// holdFleetAtZero builds the forced-idle command set: 0 W for every battery
// this dispatcher is allowed to command. Eligibility is the same predicate the
// main path's "gather online batteries" applies — a health record that reports
// online, plus a live DerBattery reading — so idle commands exactly the fleet
// every other mode commands, and no more.
//
// Both exclusions are load-bearing rather than tidiness. An offline or faulted
// driver is owed its autonomous default mode, not a setpoint, and that is the
// tracker's job in cmd/ftw, not this one's. A driver with no battery reading
// has not shown it has a battery to hold: sungrow.lua rejects a `battery`
// command on a string inverter outright, and a rejection core asked for is a
// rejection core counts.
//
// Used by ModeIdle to hold the fleet at zero.
func holdFleetAtZero(store *telemetry.Store, capacities map[string]float64) []DispatchTarget {
	if store == nil {
		return nil
	}
	out := make([]DispatchTarget, 0, len(capacities))
	for name := range capacities {
		h := store.DriverHealth(name)
		if h == nil || !h.CanControl() {
			continue
		}
		if r := store.Get(name, telemetry.DerBattery); r == nil {
			continue
		}
		out = append(out, DispatchTarget{Driver: name, TargetW: 0})
	}
	return out
}

// fuseTargetBounds returns the safe command interval for one battery reading.
// A battery that is empty or reports a blocked direction may still be moving
// in that direction, but core must not send a command that asks it to continue.
func fuseTargetBounds(r *telemetry.DerReading, lim PowerLimits) (lower, upper float64) {
	lower = -lim.dischargeCap()
	upper = lim.chargeCap()
	dischargeBlocked, chargeBlocked := batteryDirectionBlocks(r.Data)
	if r.SoC == nil || *r.SoC <= lim.socFloor() || dischargeBlocked {
		lower = 0
	}
	if chargeBlocked || r.SoC != nil && *r.SoC >= readingChargeCeiling(r, lim) {
		upper = 0
	}
	return lower, upper
}

// fleetAtLivePower uses the same eligibility as holdFleetAtZero but captures
// each reading in the same pass. It returns both the raw snapshot and a
// separate command-safe baseline. A live target below its safe lower bound is
// omitted from the command baseline: raising it would increase import during
// the fuse event. Its current effect remains in the site meter and is therefore
// treated as uncontrolled. A config reload can remove telemetry between calls,
// so callers must not prove presence and then dereference a second Get.
func fleetAtLivePower(
	store *telemetry.Store,
	capacities map[string]float64,
	limits map[string]PowerLimits,
) (raw, safe []DispatchTarget, readings map[string]*telemetry.DerReading) {
	if store == nil {
		return nil, nil, nil
	}
	raw = make([]DispatchTarget, 0, len(capacities))
	safe = make([]DispatchTarget, 0, len(capacities))
	readings = make(map[string]*telemetry.DerReading, len(capacities))
	for name := range capacities {
		h := store.DriverHealth(name)
		if h == nil || !h.CanControl() {
			continue
		}
		r := store.Get(name, telemetry.DerBattery)
		if r == nil {
			continue
		}
		rawTarget := DispatchTarget{Driver: name, TargetW: r.SmoothedW}
		readings[name] = r
		lower, upper := fuseTargetBounds(r, limits[name])
		raw = append(raw, rawTarget)
		if rawTarget.TargetW < lower {
			continue
		}
		safeTarget := rawTarget
		if safeTarget.TargetW > upper {
			safeTarget.TargetW = upper
			safeTarget.Clamped = true
		}
		safe = append(safe, safeTarget)
	}
	return raw, safe, readings
}

// fuseSafeBaselineForRelief keeps an out-of-range live charge uncontrolled
// until the fuse actually needs its command-safe cap. A cap is a discrete
// change: we can only ask a +10 kW battery with a +3 kW limit for +3 kW, not
// for an unsafe intermediate target. Select the smallest safe set that covers
// the required relief, and leave all other out-of-range readings alone.
//
// The sort makes the selected commands independent of map iteration. Search
// the small home-battery set for the least cap relief whose remaining safe
// travel can cover the need without crossing the export budget. If no subset
// covers it, keep the set that can deliver the most total relief. Large
// malformed fleets fail closed instead of doing unbounded work in the control
// tick.
func fuseSafeBaselineForRelief(
	raw, safe []DispatchTarget,
	batteryReadings map[string]*telemetry.DerReading,
	limits map[string]PowerLimits,
	driverCapacities map[string]float64,
	requiredRelief, maxRelief float64,
) []DispatchTarget {
	rawByDriver := make(map[string]DispatchTarget, len(raw))
	for _, t := range raw {
		rawByDriver[t.Driver] = t
	}

	type candidate struct {
		target   DispatchTarget
		relief   float64
		headroom float64
	}
	baseline := make([]DispatchTarget, 0, len(safe))
	candidates := make([]candidate, 0, len(safe))
	var baselineHeadroom float64
	for _, target := range safe {
		rawTarget, ok := rawByDriver[target.Driver]
		if !ok {
			continue
		}
		var headroom float64
		if driverCapacities[target.Driver] > 0 {
			if reading := batteryReadings[target.Driver]; reading != nil {
				lower, _ := fuseTargetBounds(reading, limits[target.Driver])
				headroom = target.TargetW - lower
				if headroom < 0 {
					headroom = 0
				}
			}
		}
		relief := rawTarget.TargetW - target.TargetW
		if relief <= 0 {
			baseline = append(baseline, target)
			baselineHeadroom += headroom
			continue
		}
		candidates = append(candidates, candidate{target: target, relief: relief, headroom: headroom})
	}

	sort.Slice(baseline, func(i, j int) bool {
		return baseline[i].Driver < baseline[j].Driver
	})
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].relief == candidates[j].relief {
			return candidates[i].target.Driver < candidates[j].target.Driver
		}
		return candidates[i].relief < candidates[j].relief
	})

	const maxExactCandidates = 12
	selected := uint64(0)
	singleCandidate := -1
	if len(candidates) <= maxExactCandidates {
		const epsilon = 1e-9
		goal := math.Min(requiredRelief, maxRelief)
		bestCoverRelief := math.Inf(1)
		bestPartialDelivered := -1.0
		bestPartialRelief := math.Inf(1)
		var bestCover, bestPartial uint64
		for mask := uint64(0); mask < uint64(1)<<len(candidates); mask++ {
			var relief, headroom float64
			for i, c := range candidates {
				if mask&(uint64(1)<<i) != 0 {
					relief += c.relief
					headroom += c.headroom
				}
			}
			if relief > maxRelief+epsilon {
				continue
			}
			delivered := relief + baselineHeadroom + headroom
			if delivered > maxRelief {
				delivered = maxRelief
			}
			switch {
			case delivered+epsilon >= goal:
				if relief < bestCoverRelief-epsilon || (math.Abs(relief-bestCoverRelief) <= epsilon && mask < bestCover) {
					bestCoverRelief = relief
					bestCover = mask
				}
			case delivered > bestPartialDelivered+epsilon ||
				(math.Abs(delivered-bestPartialDelivered) <= epsilon &&
					(relief < bestPartialRelief-epsilon ||
						(math.Abs(relief-bestPartialRelief) <= epsilon && mask < bestPartial))):
				bestPartialDelivered = delivered
				bestPartialRelief = relief
				bestPartial = mask
			}
		}
		selected = bestCover
		if math.IsInf(bestCoverRelief, 1) {
			selected = bestPartial
		}
	} else {
		// Keep large fleets bounded while still allowing several small cap
		// steps to clear one fuse event. Each state records discrete relief and
		// total deliverable relief (cap steps plus continuous safe travel).
		// States with more discrete relief and no more delivery are discarded.
		// A fixed frontier cap bounds work even for a malformed configuration.
		type selectionNode struct {
			candidate int
			previous  *selectionNode
		}
		type selectionState struct {
			relief    float64
			delivered float64
			selected  *selectionNode
		}
		const maxFrontierStates = 512
		const epsilon = 1e-9
		goal := math.Min(requiredRelief, maxRelief)
		frontier := []selectionState{{delivered: math.Min(baselineHeadroom, maxRelief)}}
		for i, c := range candidates {
			next := make([]selectionState, 0, len(frontier)*2)
			next = append(next, frontier...)
			for _, state := range frontier {
				relief := state.relief + c.relief
				if relief > maxRelief+epsilon {
					continue
				}
				delivered := state.delivered + c.relief + c.headroom
				if delivered > maxRelief {
					delivered = maxRelief
				}
				next = append(next, selectionState{
					relief:    relief,
					delivered: delivered,
					selected:  &selectionNode{candidate: i, previous: state.selected},
				})
			}
			sort.SliceStable(next, func(i, j int) bool {
				if next[i].relief == next[j].relief {
					return next[i].delivered > next[j].delivered
				}
				return next[i].relief < next[j].relief
			})
			pruned := next[:0]
			bestDelivered := -1.0
			for _, state := range next {
				if state.delivered <= bestDelivered+epsilon {
					continue
				}
				pruned = append(pruned, state)
				bestDelivered = state.delivered
			}
			if len(pruned) > maxFrontierStates {
				bounded := make([]selectionState, 0, maxFrontierStates)
				for j := 0; j < maxFrontierStates; j++ {
					idx := j * (len(pruned) - 1) / (maxFrontierStates - 1)
					bounded = append(bounded, pruned[idx])
				}
				pruned = bounded
			}
			frontier = pruned
		}
		choice := frontier[len(frontier)-1]
		for _, state := range frontier {
			if state.delivered+epsilon >= goal {
				choice = state
				break
			}
		}
		for node := choice.selected; node != nil; node = node.previous {
			baseline = append(baseline, candidates[node.candidate].target)
		}
	}
	for i, c := range candidates {
		if i == singleCandidate || (i < maxExactCandidates && selected&(uint64(1)<<i) != 0) {
			baseline = append(baseline, c.target)
		}
	}

	sort.Slice(baseline, func(i, j int) bool {
		return baseline[i].Driver < baseline[j].Driver
	})
	return baseline
}

// fuseSnapshotStillCurrent is the final fail-closed gate before an early fuse
// command leaves control. The calculation may call Store.Get more than once;
// if any captured meter or battery sample changed in between, retry on the next
// control tick instead of mixing old targets with new limits or capability data.
func fuseSnapshotStillCurrent(
	store *telemetry.Store,
	state *State,
	meterUpdatedAt time.Time,
	batteryReadings map[string]*telemetry.DerReading,
	targets []DispatchTarget,
) bool {
	if store == nil || state == nil || meterUpdatedAt.IsZero() {
		return false
	}
	meter := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	if meter == nil || !meter.UpdatedAt.Equal(meterUpdatedAt) {
		return false
	}

	fresh := make(map[string]*telemetry.DerReading, len(batteryReadings))
	for driver, captured := range batteryReadings {
		r := store.Get(driver, telemetry.DerBattery)
		h := store.DriverHealth(driver)
		if captured == nil || r == nil || h == nil || !h.CanControl() || !r.UpdatedAt.Equal(captured.UpdatedAt) {
			return false
		}
		fresh[driver] = r
	}
	for _, target := range targets {
		r := fresh[target.Driver]
		if r == nil {
			return false
		}
		lower, upper := fuseTargetBounds(r, state.limits()[target.Driver])
		if target.TargetW < lower || target.TargetW > upper {
			return false
		}
	}
	return true
}

// fuseSaverFromLivePower is the early-return entry point for the fuse-saver.
// Called via fuseSaverEarlyExit from the ComputeDispatch branches that
// would otherwise return nil (holdoff window, reactive deadband) so the
// safety primary still gets a chance to fire before we walk away from the
// cycle. It starts from every controllable battery's live power and runs that
// baseline through forceFuseDischarge. If no target changes, the result is nil
// and the caller sees the same empty dispatch it saw before.
func fuseSaverFromLivePower(
	store *telemetry.Store,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) []DispatchTarget {
	out, _ := fuseSaverAtLivePower(store, state, driverCapacities, fuseMaxW)
	return out
}

// fuseSaverAtLivePower is fuseSaverFromLivePower that also returns the live
// power of each online battery it started from, so the caller records relief
// against the same reading the decision used.
func fuseSaverAtLivePower(
	store *telemetry.Store,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) (out, rawLive []DispatchTarget) {
	if fuseMaxW <= 0 || len(driverCapacities) == 0 || store == nil || state == nil {
		return nil, nil
	}
	meter := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	if meter == nil {
		return nil, nil
	}
	rawLive, safeBaseline, batteryReadings := fleetAtLivePower(store, driverCapacities, state.limits())
	if len(rawLive) == 0 {
		return nil, nil
	}
	// A command-safe baseline may differ from the live snapshot even when the
	// site is safe. Preserve the deadband in that case: this early-return path
	// exists to answer a fuse condition, not to take control of an externally
	// moved battery merely because its reading sits outside a command cap.
	phases := livePhaseSample(store, state.SiteMeterDriver, meter)
	requiredRelief := fuseReliefFromSnapshot(rawLive, batteryReadings, meter, phases, state, fuseMaxW)
	if requiredRelief <= 0 {
		return nil, nil
	}
	_, _, predictedRaw := predictedGridFromSnapshot(rawLive, batteryReadings, meter)
	maxRelief := predictedRaw + state.effectiveExportCeilingW(fuseMaxW)
	safeBaseline = fuseSafeBaselineForRelief(
		rawLive,
		safeBaseline,
		batteryReadings,
		state.limits(),
		driverCapacities,
		requiredRelief,
		maxRelief,
	)
	if len(safeBaseline) == 0 {
		return nil, nil
	}
	out = forceFuseDischargeWithSnapshot(safeBaseline, batteryReadings, meter, phases, state, driverCapacities, fuseMaxW)
	rawByDriver := make(map[string]DispatchTarget, len(rawLive))
	for _, t := range rawLive {
		rawByDriver[t.Driver] = t
	}
	for _, t := range out {
		rawTarget, ok := rawByDriver[t.Driver]
		if !ok || t.TargetW != rawTarget.TargetW || t.Clamped != rawTarget.Clamped {
			if !fuseSnapshotStillCurrent(store, state, meter.UpdatedAt, batteryReadings, out) {
				return nil, nil
			}
			return out, rawLive
		}
	}
	return nil, nil
}

// fuseReliefFromSnapshot returns the import-side relief required for one
// target set without reading a second telemetry version during the decision.
func fuseReliefFromSnapshot(
	targets []DispatchTarget,
	batteryReadings map[string]*telemetry.DerReading,
	meter *telemetry.DerReading,
	phases phaseSample,
	state *State,
	fuseMaxW float64,
) float64 {
	overage, _ := fuseReliefPartsFromSnapshot(targets, batteryReadings, meter, phases, state, fuseMaxW)
	return overage
}

// fuseReliefPartsFromSnapshot also returns limitOnlyW, the part of the relief
// that only the hour's import limit asks for.
func fuseReliefPartsFromSnapshot(
	targets []DispatchTarget,
	batteryReadings map[string]*telemetry.DerReading,
	meter *telemetry.DerReading,
	phases phaseSample,
	state *State,
	fuseMaxW float64,
) (overage, limitOnlyW float64) {
	if fuseMaxW <= 0 || len(targets) == 0 || state == nil {
		return 0, 0
	}

	_, _, predicted := predictedGridFromSnapshot(targets, batteryReadings, meter)

	// The fuse acts on every reading. The hour's import limit is a budget:
	// the part of its overage that an EV cut we sent will remove waits for
	// that cut while the meter may not show it yet. Relief for the same watts
	// would discharge the battery into export once the cut lands (#1674).
	// Per-phase relief is fuse-only.
	fuseW := math.Max(0, fuseMaxW-state.fuseSafetyMarginW())
	overage = predicted - fuseW
	limitOverage := math.Inf(-1)
	if ceilingW := state.effectiveImportCeilingW(fuseMaxW); ceilingW < fuseW {
		limitOverage = predicted - ceilingW - state.pendingEVCutW()
	}
	if phaseW, _ := phaseReliefForTargets(phases, state, targets, batteryReadings); phaseW > overage {
		overage = phaseW
	}
	if limitOverage > overage {
		limitOnlyW = math.Max(0, limitOverage-math.Max(0, overage))
		overage = limitOverage
	}
	return overage, limitOnlyW
}

// predictedGridFromSnapshot holds non-targeted site power constant and replaces
// only the captured batteries with their proposed targets.
func predictedGridFromSnapshot(
	targets []DispatchTarget,
	batteryReadings map[string]*telemetry.DerReading,
	meter *telemetry.DerReading,
) (currentBat, sumTarget, predicted float64) {
	seenBat := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		sumTarget += t.TargetW
		if _, seen := seenBat[t.Driver]; seen {
			continue
		}
		seenBat[t.Driver] = struct{}{}
		if r := batteryReadings[t.Driver]; r != nil {
			currentBat += r.SmoothedW
		}
	}
	currentGrid := 0.0
	if meter != nil {
		currentGrid = meter.SmoothedW
	}
	return currentBat, sumTarget, currentGrid - currentBat + sumTarget
}

// forceFuseDischarge adds discharge when predicted import still exceeds
// the fuse after applyFuseGuard. That guard can only shrink a charge.
// It cannot help an idle battery under a surprise load. PR #206 pinned
// an EV at 5.5 kW on an idle slot and the meter went over the fuse.
// A pack that cannot discharge may cancel charge down to 0 and no further.
// Spikes inside one tick remain the breaker's job.
func forceFuseDischarge(
	targets []DispatchTarget,
	store *telemetry.Store,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) []DispatchTarget {
	if store == nil || state == nil {
		return targets
	}
	readings := make(map[string]*telemetry.DerReading, len(targets))
	for _, target := range targets {
		if _, ok := readings[target.Driver]; ok {
			continue
		}
		readings[target.Driver] = store.Get(target.Driver, telemetry.DerBattery)
	}
	meter := store.Get(state.SiteMeterDriver, telemetry.DerMeter)
	return forceFuseDischargeWithSnapshot(targets, readings, meter, livePhaseSample(store, state.SiteMeterDriver, meter), state, driverCapacities, fuseMaxW)
}

// forceFuseDischargeWithSnapshot keeps all math for one decision on the same
// battery and meter readings. The early fuse path validates that the captured
// readings remain current before it returns the command.
func forceFuseDischargeWithSnapshot(
	targets []DispatchTarget,
	batteryReadings map[string]*telemetry.DerReading,
	meter *telemetry.DerReading,
	phases phaseSample,
	state *State,
	driverCapacities map[string]float64,
	fuseMaxW float64,
) []DispatchTarget {
	if fuseMaxW <= 0 || len(targets) == 0 || state == nil {
		return targets
	}
	overage, limitOnlyW := fuseReliefPartsFromSnapshot(targets, batteryReadings, meter, phases, state, fuseMaxW)
	if overage <= 0 {
		return targets
	}
	_, _, predicted := predictedGridFromSnapshot(targets, batteryReadings, meter)
	exportRoom := predicted + state.effectiveExportCeilingW(fuseMaxW)
	if exportRoom <= 0 {
		return targets
	}
	if overage > exportRoom {
		overage = exportRoom
	}

	// The fuse may discharge down to the SoC floor. The hour's import limit
	// is a bill, not a breaker: its extra part also keeps the boost reserve.
	lowers := make([]float64, len(targets))
	limitLowers := make([]float64, len(targets))
	for i, t := range targets {
		lowers[i], limitLowers[i] = math.Inf(1), math.Inf(1)
		cap, ok := driverCapacities[t.Driver]
		if !ok || cap <= 0 {
			continue
		}
		r := batteryReadings[t.Driver]
		if r == nil {
			continue
		}
		lowers[i], _ = fuseTargetBounds(r, state.limits()[t.Driver])
		limitLowers[i] = math.Max(lowers[i], boostReserveLowerW(r, cap, state))
	}
	// Give the limit-only part first to the batteries above the reserve.
	// The fuse part then takes what is left down to the SoC floor, so a
	// battery under the reserve still serves the fuse and the total is
	// never less than in the other order.
	fusePartW := math.Max(0, overage-limitOnlyW)
	out := allocateFuseRelief(targets, overage-fusePartW, limitLowers)
	return allocateFuseRelief(out, fusePartW, lowers)
}

// allocateFuseRelief subtracts reliefW from the targets in proportion to
// each one's room above its lower bound.
func allocateFuseRelief(targets []DispatchTarget, reliefW float64, lowers []float64) []DispatchTarget {
	if reliefW <= 0 {
		return targets
	}
	var totalHeadroom float64
	for i, t := range targets {
		// Relief subtracts from the current target. Its full safe travel is
		// the distance to the current lower command bound. A live positive
		// target contributes charge cancellation even when SoC or the driver
		// blocks discharge, but the target cannot cross below 0 W in that case.
		if room := t.TargetW - lowers[i]; room > 0 {
			totalHeadroom += room
		}
	}
	if totalHeadroom <= 0 {
		return targets
	}
	allocate := math.Min(reliefW, totalHeadroom)
	out := make([]DispatchTarget, len(targets))
	copy(out, targets)
	for i, t := range targets {
		room := t.TargetW - lowers[i]
		if room <= 0 {
			continue
		}
		// Subtract from the current target. Replacing a charge with -share
		// removed the charge twice and discharged more than the overage.
		out[i].TargetW -= allocate * (room / totalHeadroom)
		out[i].Clamped = true
	}
	return out
}

// evInMeterW is EV load the meter is sure to contain: the operator's declared
// load plus the managed offers already shown (evShownW). Charger readings
// take no part in the fuse share.
func (s *State) evInMeterW() float64 {
	return s.ManualEVChargingW + s.evShownW(s.now())
}
