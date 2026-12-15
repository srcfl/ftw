package mpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// PVPredictor lets the MPC plug in a learned PV predictor (the digital
// twin) without importing its package. Implemented by
// *pvmodel.Service.Predict. Leave nil to use the naive forecast stored
// in the DB.
type PVPredictor func(t time.Time, cloudPct float64) float64

// PVResidualCorrector is an optional additive bias the planner applies
// on top of a base PV prediction for short-horizon slots. Implemented
// by *pvmodel.Service.ResidualCorrect. Returns 0 when no correction is
// available; sign + magnitude come from a recent rolling residual of
// predicted-vs-actual PV (generation-positive W). Leave nil to disable.
//
// Why a separate hook rather than baking it into PVPredictor: the
// correction is purely a planner-side adjustment — UI overlays and
// dispatch's "is the twin's *now* prediction close to *now* reading"
// gate want the structural twin, not a slot-target-dependent additive.
// Keeping it a separate hook also makes the wiring trivially testable
// without a full pvmodel.Service.
type PVResidualCorrector func(now, tTarget time.Time, basePrediction float64) float64

// LoadPredictor plugs in a learned load predictor. Implemented by
// *loadmodel.Service.Predict. Leave nil to fall back to Service.BaseLoad.
type LoadPredictor func(t time.Time) float64

// plannerWeatherLookback keeps the hourly weather row that can overlap the
// first price slot in a plan or twin-drift comparison. Production forecast
// writers store 60-minute rows.
const plannerWeatherLookback = time.Hour

// LoadpointProbe returns the EV loadpoint state the DP should extend
// itself with. Called once per replan. It gives the departure as a time
// (LoadpointSpec.TargetAt); the service finds the slot, because only it
// knows the plan's slots. Return nil when no loadpoint should be optimized
// (unplugged, unconfigured, or during initial rollout when operator wants
// to disable EV-in-DP).
//
// Wired in main.go against *loadpoint.Manager; kept as a plain
// closure type to avoid the mpc package importing loadpoint (which
// would risk a cycle if loadpoint ever needs mpc types).
type LoadpointProbe func() *LoadpointSpec
type LoadpointsProbe func() []*LoadpointSpec

// BatteryFleetMember describes one configured home battery the MPC may plan
// against. Service filters this list by live driver health and SoC telemetry
// on every replan so the optimizer only sees capacity it can actually use.
type BatteryFleetMember struct {
	Driver        string
	CapacityWh    float64
	MaxChargeW    float64
	MaxDischargeW float64
}

// SiteEconomics is the site's grid limits and tariff inputs. Config reload
// can change them while a replan runs, so each replan copies them once.
type SiteEconomics struct {
	// FuseMaxW is the site's grid fuse ceiling (W). When > 0, every slot
	// passed to Optimize gets `Limits.MaxImportW = FuseMaxW`, so the DP
	// joint-plans battery + EV in a way that respects the fuse from the
	// start — battery charge + EV charge + house net can't exceed this.
	// Without this, the DP can prescribe (battery_charge + EV_charge)
	// totals that bust the fuse, and dispatch has to scale them at
	// execution time. Wired from main.go (cfg.Fuse → fuseMaxW).
	FuseMaxW float64

	// MaxExportW caps total site export (W, magnitude) below the fuse.
	// When > 0, every slot's export limit becomes min(FuseMaxW, MaxExportW)
	// so the DP never schedules a battery discharge that would over-export
	// and trip an inverter that faults below the breaker rating (recurring
	// Ferroamp 0x8030 fault). 0 = disabled (export bounded by the fuse).
	// Wired from main.go (cfg.Site.MaxExportW).
	MaxExportW float64

	// ExportBonusOreKwh and ExportFeeOreKwh flow in from config.Price.
	// Used to compute default ExportOrePerKWh when Params doesn't set it.
	ExportBonusOreKwh float64
	ExportFeeOreKwh   float64

	// ExportFloorOreKwh, when non-nil, clamps the per-slot export ore
	// at the floor. Wired from config.Price.ExportFloorOreKwh; nil =
	// no clamp, real spot pass-through (default).
	ExportFloorOreKwh *float64

	// VATPercent applies to the demand charge, like the slot prices.
	VATPercent float64
	// DemandPricePerKW is the weekday 06–20 peak-power tariff in the same
	// minor units as slot prices, excluding VAT. Zero disables it.
	DemandPricePerKW float64
	DemandTopN       int
	// DemandNightWeight, when > 0, includes every local hour (all days).
	// Hours 22:00–06:00 are scaled by this factor (Ellevio uses 0.5).
	DemandNightWeight float64
	// Timezone is the household IANA zone used to expand weekday 06–20.
	Timezone string
}

// Service wires the optimizer to the rest of the stack: pulls prices +
// forecast from the SQLite store, reads current SoC from the telemetry
// store, and re-plans on a ticker. The latest plan is cached.
type Service struct {
	now                  func() time.Time // nil uses the wall clock
	Store                *state.Store
	Tele                 *telemetry.Store
	Zone                 string
	BaseLoad             float64 // baseline household load (W). 0 disables load assumption.
	Horizon              time.Duration
	Interval             time.Duration
	PV                   PVPredictor         // optional — overrides stored pv_w_estimated
	PVResidualCorrect    PVResidualCorrector // optional — additive short-horizon bias on top of PV
	ForecastSnapshot     func(time.Time, []state.ForecastPoint) ForecastInputs
	HouseholdMeasurement func() telemetry.ForecastReading
	PVCurtailmentProbe   func() PVCurtailment
	// PhaseImbalanceW returns the live worst-phase imbalance as aggregate
	// watts. Nil or 0 plans against the aggregate fuse alone. Called
	// without s.mu; it may take the control lock.
	PhaseImbalanceW func() float64
	// ImportCeiling returns the owner's hourly import ceiling as Core
	// enforces it. Nil or zero W plans without it. Called without s.mu; it
	// may take the control lock.
	ImportCeiling func() ImportCeiling
	// HourImport returns the clock hour in progress as Core's live import
	// counter measured it (control.MeasuredHourImport). The demand charges'
	// hour in progress uses it before the import history. Nil: history only.
	HourImport func() HourImport
	// Set before Start. Called without s.mu; must not acquire the control lock.
	PVExecutionAllowed func(PVCurtailment) bool
	// LearnedBatteryLimits returns the trusted limits a battery's model has
	// learned (battery.Plateaus.KnownAt) for the temperature band it is in
	// now. Both planners plan each slot within them. Nil plans with the
	// configured limits alone. Called without s.mu; it takes the battery
	// models' lock.
	LearnedBatteryLimits func(driver string, tempC *float64) []battery.Plateau
	Load                 LoadPredictor // optional — overrides flat BaseLoad
	// Optimizer is the external mathematical planning engine. Nil — the
	// default since #1020 — makes the in-process Go DP the champion. When
	// non-nil, any engine/process/validation failure falls back to the DP for
	// this replan and is recorded in Plan.Solver.
	Optimizer PlanOptimizer

	// PVUncertaintyW returns the current PV forecast error std (W) — wired to
	// the pvmodel residual std. Drives downside-PV safety planning (Alt 2).
	// Optional; nil → no downside haircut.
	PVUncertaintyW func() float64
	// PVRelativeUncertainty returns the PV twin's learned relative forecast
	// error (0..1) — wired to pvmodel.Service.RelativeUncertainty. When > 0
	// the haircut is sized per slot against that slot's own generation;
	// 0 or nil keeps the flat k·σ form.
	PVRelativeUncertainty func() float64
	// PVForecastSafetyK scales the downside-PV haircut: the DP plans against
	// forecast PV minus k·σ. 0 = raw forecast (no hedge). main.go defaults the
	// unset config to 1.0.
	PVForecastSafetyK float64
	Loadpoint         LoadpointProbe // optional — when non-nil, the DP extends its state with EV dimensions
	Loadpoints        LoadpointsProbe
	// LoadpointStates supplies current saved goals without taking the control
	// lock. It is independent of forecasts, prices and battery qualification.
	LoadpointStates func() []loadpoint.State
	// PlanningLimits is the power range and the steps the plan gets for a
	// session (loadpoint.PlanningLimits); the deadline reserve holds to them
	// too. Nil holds the reserve to the charger's own table (LimitPower).
	PlanningLimits func(loadpoint.State) (minW, maxW float64, steps []float64)

	// SaveDiag is called synchronously after every successful replan that
	// remains the newest request, with the same Diagnostic the
	// /api/mpc/diagnose endpoint would
	// return + the trigger reason ("scheduled" / "reactive-pv" /
	// "reactive-load" / "manual"). Nil disables persistence — the
	// in-memory diagnose still works. Wired in main.go against
	// state.Store.SaveDiagnostic so operators can inspect past decisions.
	SaveDiag func(d *Diagnostic, reason string) error

	// Reactive replan: when the integrated energy gap between actual
	// and the plan's current-slot prediction exceeds a threshold over
	// a rolling ~15-minute window, trigger an off-schedule replan so
	// the schedule catches up with reality.
	//
	// Why energy, not power: a brief cloud shadow or a momentary load
	// spike both swing instantaneous power by kW but represent
	// pennies of shifted energy. Arbitrage decisions depend on
	// kWh-scale drift, not W-scale noise. Integrating over a window
	// filters the transients and keeps us honest.
	ReactiveInterval time.Duration // how often to check (default 10s)
	MinReplanGap     time.Duration // cooldown between reactive replans (default 30s)
	PVDivergenceWh   float64       // |integrated gap|; 0 disables (default 250 Wh)
	LoadDivergenceWh float64       // |integrated gap|; 0 disables (default 200 Wh)

	// TwinDriftPVW and TwinDriftLoadW trigger a replan when the PV /
	// load twin's CURRENT prediction over the next TwinDriftHorizonSlots
	// slots diverges (RMSE, W) from the prediction snapshot baked into
	// the active plan. Complements the integral-of-error path: the
	// integrators only see the current slot, but the twins self-correct
	// continuously (RLS) — so when their next-few-hours forecast shifts
	// materially, the plan goes stale even while the current slot looks
	// fine. 0 disables.
	TwinDriftPVW          float64 // RMSE threshold (W), default 250
	TwinDriftLoadW        float64 // RMSE threshold (W), default 200
	TwinDriftHorizonSlots int     // how many forward slots to compare (default 16 ≈ 4 h @15-min)

	// Leaky integrals (Wh) of (actual − predicted) over the last
	// ~WindowMin minutes. Decayed each tick so old divergence fades.
	pvErrIntWh   float64
	loadErrIntWh float64
	lastTickMs   int64

	// plannedPredictions snapshots the per-slot PV + load predictions
	// the most recent successful replan was built on, so the twin-drift
	// detector can compare today's prediction against the one the active
	// plan committed to. Updated under s.mu in replan().
	plannedPredictions *plannedPredictions

	// SiteMeter is the driver name whose meter reading represents the
	// site's grid connection. Used by the reactive-replan check to
	// derive actual load = grid − pv − bat. Empty = skip load check.
	SiteMeter string

	// SiteEconomics holds the grid limits and tariff inputs. Set its fields
	// before Start; config reload replaces them with UpdateSiteEconomics.
	SiteEconomics

	lastReplanAt        time.Time
	lastReason          string // reason paired with the currently published plan
	lastPlanningError   string
	lastPlanningFailure *PlanningFailure
	// Failure writes serialize outside mu so support I/O cannot hold up
	// dispatch readers or let an older write replace newer evidence.
	failurePersistMu            sync.Mutex
	persistedPlanningFailure    *PlanningFailure
	planningFailureRestored     bool
	planningFailureStorageError string
	planningWarnings            []string
	// latestReplanGeneration identifies the newest requested solve. Starting a
	// newer generation cancels the older request; the generation check remains
	// the final guard for work that does not stop promptly on context cancel.
	latestReplanGeneration    uint64 // guarded by mu
	publishedReplanGeneration uint64
	failedReplanGeneration    uint64
	activeReplanCancel        context.CancelFunc
	queuedReplan              *replanRequest
	requestedReplanRunning    bool
	stopping                  bool
	replanWG                  sync.WaitGroup
	// decisionIDFactory is a test seam. Production uses a random UUID for every
	// accepted plan. It is read only while mu is held at the publish gate.
	decisionIDFactory func() string
	// planChanged are told when what a plan reader sees moves. Guarded by
	// mu; only ever appended to.
	planChanged []func()

	// MinArbitrageSpreadOreKwh flows in from config.Planner. Copied into
	// Params so the DP applies the arbitrage cycle deadband. See
	// mpc.Params.MinArbitrageSpreadOreKwh.
	MinArbitrageSpreadOreKwh float64

	Defaults     Params
	BatteryFleet []BatteryFleetMember

	mu              sync.RWMutex
	last            *Plan
	executionPlan   *Plan  // Current physical inputs; preserved by metadata copies.
	lastSlots       []Slot // inputs that went into the most recent Optimize call
	lastParams      Params // params that went into the most recent Optimize call
	lastLoadpointID string // ID of the loadpoint active in the most recent plan (empty = none)

	// backupReserve is the owner's backup reserve (backup_reserve.go), and
	// reserveShortSince when the fleet last fell under it; zero while the
	// fleet holds it. Kept in memory: after a restart the refill clock
	// starts again from the first plan that finds the fleet short.
	backupReserve     BackupReserve
	reserveShortSince time.Time
	reserveCostBusy   bool
	// batteryGoal is the active battery goal (battery_goal.go); nil is none.
	batteryGoal *BatteryGoal
	// socBands are the owner's SoC bands (soc_band.go). The battery goal is
	// the band with id goal.
	socBands []SocBand
	// siteOffGrid is set by the control loop while FTW is not actuating.
	// A band's minimum and maximum are both released then.
	siteOffGrid bool

	shadowBusy        bool
	shadowCancel      context.CancelFunc
	shadowWG          sync.WaitGroup
	pendingCoreShadow *coreDPShadowRequest
	shadowSkip        coreDPShadowSkip
	shadowTimeout     time.Duration // zero uses coreDPShadowTimeout; tests shorten it

	stop chan struct{}
	done chan struct{}
	// stopped closes after every accepted replan has returned and the optional
	// optimizer has closed. Concurrent Stop callers wait on this boundary.
	stopped chan struct{}
}

// plannedPredictions captures the PV + load twin predictions the most
// recent replan was built on, plus the slot grid they were sampled at.
// The twin-drift check polls the predictors again at the same slot
// timestamps and computes RMSE — any material shift means the plan is
// running on a forecast the twins have since corrected away from.
type plannedPredictions struct {
	pv        []float64   // per-slot W (magnitude, ≥ 0)
	pvCovered []bool      // the issued plan had weather for this PV sample
	load      []float64   // per-slot W (≥ 0)
	slotStart []time.Time // slot-start timestamps for re-sampling
	builtAt   time.Time
}

// replanRequest is an immutable snapshot of the caller's intent. In
// particular, mode and reason must stay paired while a slower solve runs.
type replanRequest struct {
	generation uint64
	startedAt  time.Time
	params     Params
	fleet      []BatteryFleetMember
	// site, safetyK and minSpread are copied with params, so one plan never
	// mixes limits or prices from before and after a config reload.
	site      SiteEconomics
	safetyK   float64
	minSpread float64
	reason    string
	ctx       context.Context
	cancel    context.CancelFunc
	// canceledByService distinguishes supersession/Stop from the caller's
	// context. Caller cancellation keeps the prior Go-fallback behavior.
	canceledByService *atomic.Bool
	accepted          bool
}

func (s *Service) driverOnline(name string) bool {
	if s == nil || s.Tele == nil {
		return false
	}
	h := s.Tele.DriverHealth(name)
	return h != nil && h.IsOnline()
}

// liveHouseLoadW uses the same complete, fresh balance as forecast learning.
// Driver health alone does not establish power freshness or a known load.
func (s *Service) liveHouseLoadW() (float64, bool) {
	if s == nil {
		return 0, false
	}
	var reading telemetry.ForecastReading
	if s.HouseholdMeasurement != nil {
		reading = s.HouseholdMeasurement()
	} else {
		s.mu.RLock()
		meter := s.SiteMeter
		s.mu.RUnlock()
		reading = s.Tele.ForecastMeasurementNow(meter, telemetry.ForecastOptions{})
	}
	return reading.HouseholdW, reading.Valid
}

// overlayLiveHouseLoad replaces the in-flight slot's modeled house load
// with the live meter identity. Later slots keep the forecast. A stale
// meter leaves the model in place; dispatch already stands down hardware.
func overlayLiveHouseLoad(slots []Slot, loadW float64, ok bool) {
	if !ok || len(slots) == 0 {
		return
	}
	if math.IsNaN(loadW) || math.IsInf(loadW, 0) || loadW < 0 {
		loadW = 0
	}
	slots[0].LoadW = loadW
}

// anchorPVToMeasured applies the frozen nowcast to the slots that hold forecast
// PV. A slot with no forecast PV stays at zero: night and missing weather keep
// their meaning. The in-flight slot is the reference that says how far the
// forecast currently sits from measured generation, so without one the nowcast
// has nothing to compare and the forecast stands. Only quarter-hour slots are
// anchored: a few minutes of measurement says little about a whole hour.
func anchorPVToMeasured(slots []Slot, nowMs int64, nowcast func(inflightW, forecastW float64, dt time.Duration) float64) {
	if nowcast == nil || len(slots) == 0 {
		return
	}
	first := slots[0]
	if first.LenMin > pvNowcastMaxSlotMin || nowMs < first.StartMs || nowMs >= first.StartMs+int64(first.LenMin)*60000 {
		return
	}
	inflightW := -first.PVW
	if !finite(inflightW) {
		return
	}
	for i := range slots {
		forecastW := -slots[i].PVW
		if !(forecastW > 0) {
			continue
		}
		mid := slots[i].StartMs + int64(slots[i].LenMin)*30000
		slots[i].PVW = -nowcast(inflightW, forecastW, time.Duration(mid-nowMs)*time.Millisecond)
	}
}

const pvNowcastMaxSlotMin = 15

func slotPV(slots []Slot) []float64 {
	out := make([]float64, len(slots))
	for i, s := range slots {
		out[i] = s.PVW
	}
	return out
}

// withSelectedPV hands the archive the forecast as it was selected. The
// nowcast borrows the recent past of the truth the archive scores against, so
// the scored series must not contain it.
func withSelectedPV(slots []Slot, selectedPV []float64) []Slot {
	out := append([]Slot(nil), slots...)
	for i := range out {
		if i < len(selectedPV) {
			out[i].PVW = selectedPV[i]
		}
	}
	return out
}

// recoveredLoads marks the published loads Core replaced after the selected
// forecast failed. point already holds the live meter's in-flight load.
func recoveredLoads(point, published []Slot) []bool {
	out := make([]bool, len(published))
	for i := range published {
		out[i] = i < len(point) && published[i].LoadW != point[i].LoadW
	}
	return out
}

// New constructs a service. Caller wires it in main.go after store + telemetry.
func New(st *state.Store, tl *telemetry.Store, zone string, p Params) *Service {
	s := &Service{
		Store:            st,
		Tele:             tl,
		Zone:             zone,
		Defaults:         p,
		Horizon:          48 * time.Hour, // an upper bound: the plan covers the published prices
		Interval:         15 * time.Minute,
		ReactiveInterval: 10 * time.Second,
		// Tightened 2026-05: lower thresholds + shorter half-life + shorter
		// cooldown so reactive paths replan well before the integrated gap
		// has shifted real arbitrage value. Each replan is ~100 ms on a
		// Pi 4 (51 SoC × 21 action × 193 slots DP, sub-1 % CPU) — being
		// stingy was leaving stale plans in place every time the cover-
		// load reactive carve-out fired (PR #378).
		MinReplanGap:          30 * time.Second,
		PVDivergenceWh:        250, // 250 Wh sustained gap over ~8 min
		LoadDivergenceWh:      200,
		TwinDriftPVW:          250,
		TwinDriftLoadW:        200,
		TwinDriftHorizonSlots: 16, // ~4 h at 15-min slots — short enough to keep RMSE meaningful
		decisionIDFactory:     uuid.NewString,
		stop:                  make(chan struct{}),
		done:                  make(chan struct{}),
		stopped:               make(chan struct{}),
	}
	s.restorePlanningFailure()
	return s
}

// SetSiteMeter updates the grid-boundary driver used by reactive replanning.
// Config hot reload calls this while the planner goroutine may be reading it.
func (s *Service) SetSiteMeter(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.SiteMeter = name
	s.mu.Unlock()
}

// UpdateSiteEconomics replaces the grid limits and tariff inputs. Config hot
// reload calls this while a replan may be running; that replan keeps the
// values it started with and the next one uses these.
func (s *Service) UpdateSiteEconomics(e SiteEconomics) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.SiteEconomics = e
	s.mu.Unlock()
}

// UpdateBatteryFleet swaps the configured battery pool and fallback aggregate
// bounds. Replans then filter the pool to online batteries with SoC telemetry
// before calling Optimize.
func (s *Service) UpdateBatteryFleet(fleet []BatteryFleetMember, totalCapWh, maxChargeW, maxDischargeW float64) {
	if s == nil {
		return
	}
	cp := make([]BatteryFleetMember, 0, len(fleet))
	for _, b := range fleet {
		if b.Driver == "" || b.CapacityWh <= 0 {
			continue
		}
		cp = append(cp, b)
	}
	s.mu.Lock()
	s.BatteryFleet = cp
	s.Defaults.CapacityWh = totalCapWh
	s.Defaults.MaxChargeW = maxChargeW
	s.Defaults.MaxDischargeW = maxDischargeW
	if totalCapWh == 0 && len(cp) == 0 {
		s.Defaults.InitialSoC = 0
	}
	s.mu.Unlock()
}

// UpdatePlannerScalars pushes operator planner knobs that do not rebuild
// the optimizer process: SoC window, efficiency, export value, arbitrage
// spread, base load, horizon and replan interval. The next replan (and the
// next ticker fire for Interval) uses them. Engine / optimizer path still
// need a restart.
func (s *Service) UpdatePlannerScalars(p Params, baseLoad float64, horizon, interval time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if p.SoCMin >= 0 { // 0 is the whole battery
		s.Defaults.SoCMin = p.SoCMin
	}
	if p.SoCMax > 0 {
		s.Defaults.SoCMax = p.SoCMax
	}
	if p.ChargeEfficiency > 0 {
		s.Defaults.ChargeEfficiency = p.ChargeEfficiency
	}
	if p.DischargeEfficiency > 0 {
		s.Defaults.DischargeEfficiency = p.DischargeEfficiency
	}
	s.Defaults.PVChargeBonusOreKwh = p.PVChargeBonusOreKwh
	s.Defaults.ExportOrePerKWh = p.ExportOrePerKWh
	s.MinArbitrageSpreadOreKwh = p.MinArbitrageSpreadOreKwh
	s.Defaults.BatteryWearOreKwh = max(0, p.BatteryWearOreKwh)
	s.BaseLoad = baseLoad
	if horizon > 0 {
		s.Horizon = horizon
	}
	if interval > 0 {
		s.Interval = interval
	}
	s.mu.Unlock()
}

// OnPlanChange adds fn to those called each time what a plan reader sees
// moves: a replan starts and the plan becomes pending, a plan is published,
// or the newest replan ends without one. fn runs on the replanning or
// requesting goroutine without the service lock and must not block.
func (s *Service) OnPlanChange(fn func()) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planChanged = append(s.planChanged, fn)
}

func tell(fns []func()) {
	for _, fn := range fns {
		fn()
	}
}

// Latest returns the most recently computed plan (nil before first run).
func (s *Service) Latest() *Plan {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.last
}

// PlanSnapshot keeps the visible plan and its freshness in one read. Outdated
// remains true if the latest request fails; Pending only describes active work.
type PlanSnapshot struct {
	Plan     *Plan
	ReplanAt time.Time
	Reason   string
	Pending  bool
	Outdated bool
	// Unproven is set when the plan needs fresh physical inputs or PV
	// control before the box may act on it. Outdated is set with it.
	Unproven    bool
	Error       string
	Warnings    []string
	loadpointID string
	// The slots and params the plan was made with, for what a loadpoint's
	// charge costs (LoadpointPlanSlots).
	slots  []Slot
	params Params
}

func (s *Service) PlanSnapshot() PlanSnapshot {
	if s == nil {
		return PlanSnapshot{}
	}
	s.mu.RLock()
	outdated := s.publishedReplanGeneration != s.latestReplanGeneration
	proof := s.lastParams.PVCurtailment
	currentContract := s.executionPlan == s.last
	out := PlanSnapshot{
		Plan: s.last, ReplanAt: s.lastReplanAt, Reason: s.lastReason,
		Pending: outdated && s.activeReplanCancel != nil, Outdated: outdated,
		Error: s.lastPlanningError, Warnings: slices.Clone(s.planningWarnings),
		loadpointID: s.lastLoadpointID,
		slots:       s.lastSlots, params: s.lastParams,
	}
	s.mu.RUnlock()
	if !s.planExecutionAllowed(out.Plan, proof, currentContract) {
		out.Outdated = true
		out.Unproven = true
		out.Reason = "Plan requires fresh physical inputs or PV control"
	}
	return out
}

// InstallPlan puts a plan in the cache SlotDirectiveAt and Latest read.
// A successful solve publishes with current inputs; restored diagnostics
// remain archives. Tests that inject a known Action use the same seam
// so the charger and battery cannot be given two different mappings of
// one slot.
//
// GeneratedAtMs is aged against the wall clock (MaxPlanAge), not the
// slot clock passed to SlotDirectiveAt. A simulated site clock must
// still stamp GeneratedAtMs with time.Now().
func (s *Service) InstallPlan(plan Plan, params Params, loadpointID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := plan
	// Own the actions, so storing the caps never writes into the caller's slice.
	copied.Actions = slices.Clone(plan.Actions)
	s.setLivePVSurplusSoCCapsLocked(copied.Actions, params)
	s.last = &copied
	s.executionPlan = s.last
	s.lastParams = params
	s.lastLoadpointID = loadpointID
	s.lastReplanAt = time.Now()
	s.publishedReplanGeneration = s.latestReplanGeneration
}

// MaxPlanAge is the staleness cutoff. Once a plan's `generated_at_ms`
// is older than this, we consider it stale and the control loop falls
// back to self_consumption. Picked to be ~2× the replan interval so a
// single missed replan doesn't flip us into fallback.
const MaxPlanAge = 30 * time.Minute

// SlotDirective is the plan's per-slot instruction to the EMS under the
// energy-allocation contract. The plan
// allocates total battery energy (Wh, site-signed) for the slot; the
// EMS converts to instantaneous power each tick from remaining energy
// and remaining time. Grid flow is the residual — no PI target on it.
//
// Signed convention matches Action.BatteryW: positive = charge, negative
// = discharge. Magnitude is the total energy expected to move into (or
// out of) the battery fleet across the slot.
type SlotDirective struct {
	PriceSlotStart time.Time // original price interval; SlotStart is execution start
	// DecisionID pairs this slot instruction with the accepted plan that
	// produced it. DecisionID plus SlotStart identifies the planned action;
	// later control and command layers can carry that pair without relying on
	// wall-clock generation times.
	DecisionID      string
	SlotStart       time.Time
	SlotEnd         time.Time
	BatteryEnergyWh float64            // total energy for the slot (site-signed)
	StorageEnergyWh map[string]float64 // per physical storage, site-signed AC Wh
	SoCTarget       float64            // plan's SoC at SlotEnd — used by divergence detector
	Strategy        Mode               // echoed for logging + API

	// PVLimitW is the recommended cap on aggregate PV inverter output
	// for this slot (W, positive). 0 means "no curtailment". Set by
	// annotateCurtailment when exporting at zero / negative revenue
	// would lose money — the dispatch layer divides this across the
	// site's PV-supporting drivers and sends `curtail` commands.
	PVLimitW        float64
	PVCurtailActive bool
	PVCurtailment   PVCurtailment

	// GridW is the plan's forecast of slot-average grid power given the
	// planned battery / load / PV mix (site-signed: + = import). The
	// dispatch layer treats it as a CHARGE-ONLY soft reactive cap on
	// the energy path — on a charging slot, the battery target is
	// pulled back when live gridW imports more than plan. Discharge
	// slots are intentionally not clamped (extra export = bonus revenue
	// at the slot's chosen price). See control.SlotDirective.PlannedGridW
	// and the energy-allocation comment in control/dispatch.go.
	GridW float64

	// LivePVSurplusSoCCap enables economically justified live surplus
	// capture for this slot. It is the current planned SoC plus the stored
	// energy from later grid-funded charge actions whose import price clears
	// this slot's effective export revenue and minimum spread. Runtime may
	// opportunistically move that future charge into live PV now, but only up
	// to this SoC and only while the meter exports beyond plan. Zero means
	// preserve the slot exactly. The value comes from the published Action,
	// so the plan API shows the number dispatch uses.
	LivePVSurplusSoCCap float64

	// LoadpointEnergyWh carries per-loadpoint EV energy budgets for
	// this slot. Keyed by Loadpoint.ID. Positive = charging energy
	// the plan allocated. Empty map when no loadpoints are
	// configured / active. The dispatch layer converts energy to
	// instantaneous power via the same `remaining_wh × 3600 /
	// remaining_s` formula it uses for the battery.
	LoadpointEnergyWh  map[string]float64
	LoadpointMaxPowerW map[string]float64
	LoadpointFallback  map[string]bool
	EVOnly             bool // Current goal reserve; never an accepted battery plan.

	// LoadpointSoCTarget is the plan's EV SoC at SlotEnd per
	// loadpoint. Used by the per-loadpoint divergence check.
	LoadpointSoCTarget map[string]float64
}

// SlotDirectiveAt returns the energy-allocation directive for the slot
// containing `now`. Non-breaking companion to SlotAt — the control loop
// switches to this when the new dispatch path is enabled; SlotAt stays
// for the legacy grid-target path until that's retired.
func (s *Service) SlotDirectiveAt(now time.Time) (SlotDirective, bool) {
	if s == nil {
		return SlotDirective{}, false
	}
	// Snapshot the plan, loadpoint ID and the exact params that produced the
	// plan under one lock so a concurrent replan cannot mix generations.
	s.mu.RLock()
	p := s.last
	currentContract := s.executionPlan == p
	failedReplacement := s.failedReplanGeneration > s.publishedReplanGeneration
	lpID := s.lastLoadpointID
	params := s.directiveParamsLocked(s.lastParams)
	s.mu.RUnlock()
	if p == nil || failedReplacement || !s.planExecutionAllowed(p, params.PVCurtailment, currentContract) {
		return s.withDeadlineReserve(now, SlotDirective{}, false)
	}
	if time.Since(time.UnixMilli(p.GeneratedAtMs)) > MaxPlanAge {
		return s.withDeadlineReserve(now, SlotDirective{}, false)
	}
	nowMs := now.UnixMilli()
	for _, a := range p.Actions {
		slotLenMs := int64(a.SlotLenMin) * 60 * 1000
		endMs := a.SlotStartMs + slotLenMs
		if nowMs < a.ExecutionStart() || nowMs >= endMs {
			continue
		}
		// Only the modeled execution interval contributes energy.
		energyWh := a.BatteryW * a.DurationHours()
		d := SlotDirective{
			DecisionID:          p.DecisionID,
			SlotStart:           time.UnixMilli(a.ExecutionStart()),
			PriceSlotStart:      time.UnixMilli(a.SlotStartMs),
			SlotEnd:             time.UnixMilli(endMs),
			BatteryEnergyWh:     energyWh,
			SoCTarget:           a.SoC,
			Strategy:            params.Mode,
			PVLimitW:            a.PVLimitW,
			PVCurtailActive:     a.PVCurtailActive,
			PVCurtailment:       params.PVCurtailment,
			GridW:               a.GridW,
			LivePVSurplusSoCCap: a.LivePVSurplusSoCCap,
		}
		if len(params.Storages) > 0 && len(a.StoragePowerW) > 0 {
			d.StorageEnergyWh = make(map[string]float64, len(a.StoragePowerW))
			for id, w := range a.StoragePowerW {
				d.StorageEnergyWh[id] = w * a.DurationHours()
			}
		}
		if len(a.LoadpointPowerW) > 0 {
			d.LoadpointMaxPowerW = maps.Clone(a.LoadpointMaxPowerW)
			d.LoadpointEnergyWh = make(map[string]float64, len(a.LoadpointPowerW))
			d.LoadpointSoCTarget = make(map[string]float64, len(a.LoadpointPowerW))
			for id, powerW := range a.LoadpointPowerW {
				d.LoadpointEnergyWh[id] = powerW * a.DurationHours()
				d.LoadpointSoCTarget[id] = a.LoadpointSoCByID[id]
			}
		} else if lpID != "" {
			lpEnergyWh := a.LoadpointW * a.DurationHours()
			d.LoadpointEnergyWh = map[string]float64{
				lpID: lpEnergyWh,
			}
			d.LoadpointSoCTarget = map[string]float64{
				lpID: a.LoadpointSoC,
			}
		}
		return s.withDeadlineReserve(now, d, true)
	}
	return s.withDeadlineReserve(now, SlotDirective{}, false)
}

// PlanWindow is one contiguous run of plan slots in which the active
// plan allocates charge energy to a loadpoint. Exposed so the API can
// answer the operator's first question at plug-in — "when will it
// charge?" — without the UI re-deriving the plan's loadpoint columns.
type PlanWindow struct {
	Start    time.Time
	End      time.Time
	EnergyWh float64
}

// LoadpointPlanWindows returns the contiguous windows, ending after
// `now`, in which the active plan allocates charge energy to loadpoint
// `id`, plus the total Wh the plan still intends to deliver across the
// horizon. A window already underway is included with its full slot
// bounds. At most `max` windows are returned (0 = unlimited); the Wh
// total always covers every remaining slot. Returns (nil, 0) when
// there is no fresh plan — same MaxPlanAge cutoff as SlotDirectiveAt,
// because a stale plan must not promise start times.
func (s *Service) LoadpointPlanWindows(id string, now time.Time, max int) ([]PlanWindow, float64) {
	return s.PlanSnapshot().LoadpointPlanWindows(id, now, max)
}

// LoadpointPlanWindows uses the plan captured with this snapshot's status.
func (snapshot PlanSnapshot) LoadpointPlanWindows(id string, now time.Time, max int) ([]PlanWindow, float64) {
	var windows []PlanWindow
	var totalWh float64
	snapshot.loadpointActions(id, now, func(a Action, powerW float64) {
		startMs := a.ExecutionStart()
		endMs := a.SlotStartMs + int64(a.SlotLenMin)*60*1000
		wh := powerW * float64(endMs-startMs) / 3600000
		totalWh += wh
		start := time.UnixMilli(startMs)
		end := time.UnixMilli(endMs)
		if n := len(windows); n > 0 && windows[n-1].End.Equal(start) {
			windows[n-1].End = end
			windows[n-1].EnergyWh += wh
			return
		}
		if max > 0 && len(windows) == max {
			// Window cap reached: keep accumulating the Wh total,
			// just stop growing the list.
			return
		}
		windows = append(windows, PlanWindow{Start: start, End: end, EnergyWh: wh})
	})
	return windows, totalWh
}

// directiveParamsLocked returns the params dispatch pairs with the active
// plan. Params published without a mode, as some tests do, fall back to
// Defaults. Callers hold s.mu.
func (s *Service) directiveParamsLocked(p Params) Params {
	if p.Mode == "" {
		return s.Defaults
	}
	return p
}

// setLivePVSurplusSoCCapsLocked stores each slot's live-surplus ceiling on a
// plan before it becomes active, so dispatch and the plan API read one number.
// Callers hold s.mu and pass actions no reader can see yet.
func (s *Service) setLivePVSurplusSoCCapsLocked(actions []Action, p Params) {
	p = s.directiveParamsLocked(p)
	for i := range actions {
		actions[i].LivePVSurplusSoCCap = livePVSurplusSoCCap(actions, i, p)
	}
}

// livePVSurplusSoCCap returns a quantified ceiling for moving later
// grid-funded charging into live PV in the current slot. This is deliberately
// derived from decisions already present in the plan rather than a blanket
// "always self-consume" override:
//
//   - a current discharge slot is never reversed;
//   - a future action must charge the battery while the site imports, so the
//     charge is actually replaceable grid energy rather than forecast PV;
//   - that future import must beat current export by the configured minimum
//     arbitrage spread, using the same fee/bonus/floor model as the optimizer;
//   - only the grid-funded part of later charge actions contributes headroom,
//     so opportunistic capture cannot store more energy than the plan intended
//     to buy from the grid.
func livePVSurplusSoCCap(actions []Action, current int, p Params) float64 {
	if current < 0 || current >= len(actions) {
		return 0
	}
	cur := actions[current]
	if cur.BatteryW < -IdleGateThresholdW || !finite(cur.SpotOre) ||
		!finite(cur.SoC) || cur.SoC <= 0 ||
		!finite(p.CapacityWh) || p.CapacityWh <= 0 {
		return 0
	}
	exportOre := SlotExportPriceOre(Slot{SpotOre: cur.SpotOre}, p)
	if !finite(exportOre) {
		return 0
	}
	minSpread := p.MinArbitrageSpreadOreKwh
	if !finite(minSpread) || minSpread < 0 {
		minSpread = 0
	}
	chargeEfficiency := p.ChargeEfficiency
	if !finite(chargeEfficiency) || chargeEfficiency <= 0 || chargeEfficiency > 1 {
		chargeEfficiency = 0.95
	}

	var replaceableStoredWh float64
	for i := current + 1; i < len(actions); i++ {
		a := actions[i]
		// Both terms must be positive. min(BatteryW, GridW) is the portion
		// of battery charge that can be attributed to simultaneous grid
		// import; the threshold filters solver/rounding noise.
		gridFundedChargeW := math.Min(a.BatteryW, a.GridW)
		if gridFundedChargeW <= IdleGateThresholdW ||
			!finite(a.PriceOre) || a.PriceOre <= exportOre+minSpread ||
			a.SlotLenMin <= 0 {
			continue
		}
		replaceableStoredWh += gridFundedChargeW * a.DurationHours() * chargeEfficiency
	}
	if replaceableStoredWh <= 0 {
		return 0
	}
	cap := cur.SoC + replaceableStoredWh/p.CapacityWh
	if p.SoCMax > 0 && cap > p.SoCMax {
		cap = p.SoCMax
	}
	if cap > 1 {
		return 1
	}
	return cap
}

// SlotAt returns the plan's directive for the slot containing `now`.
// Returns (mode, grid_target_w, decision_id, ok). Dispatch uses `mode` to
// select the EMS strategy and `grid_target_w` as the PI setpoint. decision_id
// identifies the same accepted plan used for that target. The plan is a
// scheduler (decides WHEN); the EMS is the regulator (decides HOW).
//
// Legacy — the new path uses SlotDirectiveAt.
func (s *Service) SlotAt(now time.Time) (string, float64, string, bool) {
	if s == nil {
		return "", 0, "", false
	}
	s.mu.RLock()
	p := s.last
	currentContract := s.executionPlan == p
	failedReplacement := s.failedReplanGeneration > s.publishedReplanGeneration
	params := s.lastParams
	if params.Mode == "" {
		params = s.Defaults
	}
	s.mu.RUnlock()
	if p == nil || failedReplacement || !s.planExecutionAllowed(p, params.PVCurtailment, currentContract) {
		return "", 0, "", false
	}
	if time.Since(time.UnixMilli(p.GeneratedAtMs)) > MaxPlanAge {
		return "", 0, "", false
	}
	nowMs := now.UnixMilli()
	for _, a := range p.Actions {
		end := a.SlotStartMs + int64(a.SlotLenMin)*60*1000
		if nowMs >= a.ExecutionStart() && nowMs < end {
			mode, gridW, ok := actionToSlot(a, params.Mode)
			return mode, gridW, p.DecisionID, ok
		}
	}
	return "", 0, "", false
}

// actionToSlot translates an MPC action into (mode_string, grid_target_w, true).
// The mapping from planner-mode + action to EMS mode:
//   - self_consumption → always self_consumption with grid_target=0
//   - cheap_charge / passive_arbitrage → "charge" when the plan says
//     charge, otherwise self_consumption (no battery-export branch —
//     both modes forbid discharge past local load)
//   - arbitrage → "charge" / "self_consumption" (with negative grid target for export) / self_consumption
func actionToSlot(a Action, plannerMode Mode) (string, float64, bool) {
	switch plannerMode {
	case ModeSelfConsumption:
		return "self_consumption", 0, true
	case ModeCheapCharge, ModePassiveArbitrage:
		if a.BatteryW > 100 {
			return "charge", 0, true
		}
		return "self_consumption", 0, true
	case ModeArbitrage:
		if a.BatteryW > 100 {
			return "charge", 0, true
		}
		if a.BatteryW < -100 {
			// Planned discharge-to-export: use self_consumption with a
			// negative grid target so the PI actively drives grid negative
			// (i.e. discharges batteries to export). peak_shaving doesn't
			// work here because it only reacts to over-peak import and
			// won't push the grid into export territory.
			return "self_consumption", a.GridW, true
		}
		return "self_consumption", 0, true
	default:
		return "self_consumption", 0, true
	}
}

// SetMode changes the planner's operating mode and requests a replan in the
// background, like RequestReplan. The solve does not belong to the caller:
// an HTTP client that disconnects must not cancel it into a fallback plan.
// SetBackupReserve sets the owner's backup reserve for the next plans. A
// changed reserve starts its refill clock again.
func (s *Service) SetBackupReserve(r BackupReserve) {
	s.mu.Lock()
	if s.backupReserve != r {
		s.reserveShortSince = time.Time{}
	}
	s.backupReserve = r
	s.mu.Unlock()
}

// BackupReserve is the owner's backup reserve the planner holds.
func (s *Service) BackupReserve() BackupReserve {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.backupReserve
}

// SetBatteryGoal sets the battery goal, replacing any other; nil clears it.
// The goal is the band with id goal: a minimum-only point at ByMs.
func (s *Service) SetBatteryGoal(g *BatteryGoal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]SocBand, 0, len(s.socBands)+1)
	for _, b := range s.socBands {
		if b.ID != SocBandGoalID {
			next = append(next, b)
		}
	}
	if g != nil {
		copied := *g
		s.batteryGoal = &copied
		next = append(next, SocBand{ID: SocBandGoalID, MinSoC: g.SoC, FromMs: g.ByMs})
	} else {
		s.batteryGoal = nil
	}
	s.socBands = next
}

// BatteryGoal is the active battery goal, or nil. A goal whose time has
// passed has ended and is nil.
func (s *Service) BatteryGoal(now time.Time) *BatteryGoal {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.batteryGoal == nil || !time.UnixMilli(s.batteryGoal.ByMs).After(now) {
		return nil
	}
	g := *s.batteryGoal
	return &g
}

// SetSocBands replaces the SoC bands and keeps the battery-goal pointer
// aligned with the goal band, when that band is still a minimum-only point.
func (s *Service) SetSocBands(list []SocBand) {
	s.mu.Lock()
	s.socBands = append([]SocBand(nil), list...)
	s.batteryGoal = nil
	for _, b := range s.socBands {
		if b.ID == SocBandGoalID && b.Point() && b.HasMin() && !b.HasMax() {
			g := BatteryGoal{SoC: b.MinSoC, ByMs: b.FromMs}
			s.batteryGoal = &g
		}
	}
	s.mu.Unlock()
}

// SocBands is the bands that have not ended, copied so a caller cannot
// change the service's list.
func (s *Service) SocBands(now time.Time) []SocBand {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SocBand, 0, len(s.socBands))
	for _, b := range s.socBands {
		if b.Live(now) && b.Validate(now) == nil {
			out = append(out, b)
		}
	}
	return out
}

// SetSiteOffGrid records whether the control loop is holding actuation.
// While it is, a band's floor and ceiling are both zero.
func (s *Service) SetSiteOffGrid(off bool) {
	s.mu.Lock()
	s.siteOffGrid = off
	s.mu.Unlock()
}

// SiteOffGrid reports the flag SetSiteOffGrid last stored.
func (s *Service) SiteOffGrid() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.siteOffGrid
}

// SocBandFloorSoC is the fleet SoC the highest hold's minimum covers now,
// for dispatch, capped at the operating top. Zero when none holds or the
// site is off the grid. A point does not hold a floor.
func (s *Service) SocBandFloorSoC(now time.Time) float64 {
	s.mu.RLock()
	off := s.siteOffGrid
	list := append([]SocBand(nil), s.socBands...)
	socMax := s.Defaults.SoCMax
	s.mu.RUnlock()
	if off {
		return 0
	}
	floor := 0.0
	for _, b := range list {
		if !b.Holds(now) || !b.HasMin() || b.Validate(now) != nil {
			continue
		}
		floor = max(floor, plannedBandSoC(b.MinSoC, socMax))
	}
	return floor
}

// SocBandCeilingSoC is the fleet SoC the lowest hold's maximum covers now,
// capped at the operating top. Zero when no hold sets a maximum or the
// site is off the grid: the ceiling is released with the floor.
func (s *Service) SocBandCeilingSoC(now time.Time) float64 {
	s.mu.RLock()
	off := s.siteOffGrid
	list := append([]SocBand(nil), s.socBands...)
	socMax := s.Defaults.SoCMax
	s.mu.RUnlock()
	if off {
		return 0
	}
	ceil := 0.0
	for _, b := range list {
		if !b.Holds(now) || !b.HasMax() || b.Validate(now) != nil {
			continue
		}
		c := plannedBandSoC(b.MaxSoC, socMax)
		if ceil == 0 || c < ceil {
			ceil = c
		}
	}
	return ceil
}

// BackupReserveFloorSoC is the fleet SoC the backup reserve holds now, for
// dispatch: the latest plan's floor for its first slot. Before a plan has
// one, a percent reserve is its share and an hours reserve the base load
// over its hours, both within the operating band. Zero is no reserve.
func (s *Service) BackupReserveFloorSoC() float64 {
	s.mu.RLock()
	r, plan, defaults, baseLoad := s.backupReserve, s.last, s.Defaults, s.BaseLoad
	s.mu.RUnlock()
	if !r.Active() {
		return 0
	}
	if plan != nil && plan.Reserve != nil && plan.Reserve.Reserve == r {
		return plan.Reserve.FloorSoC
	}
	if defaults.CapacityWh <= 0 {
		return 0
	}
	floors := backupReserveFloors([]Slot{{}}, defaults, r, baseLoad)
	return floors[0]
}

// reserveShortfall notes when the fleet first fell under its reserve and
// forgets it once the fleet is back at it, within backupShortTolerance.
func (s *Service) reserveShortfall(socNow, floorNow float64, now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if socNow >= floorNow-backupShortTolerance {
		s.reserveShortSince = time.Time{}
	} else if s.reserveShortSince.IsZero() {
		s.reserveShortSince = now
	}
	return s.reserveShortSince
}

func (s *Service) SetMode(mode Mode) {
	s.requestReplan("mode_changed", func() { s.Defaults.Mode = mode })
}

// SetSafetyK updates the downside-PV haircut scale and requests a replan in
// the background.
func (s *Service) SetSafetyK(k float64) {
	s.requestReplan("safety_k_changed", func() { s.PVForecastSafetyK = k })
}

// Start runs the planner in a goroutine. Does an initial plan immediately.
func (s *Service) Start(ctx context.Context) {
	if s == nil {
		return
	}
	go s.loop(ctx)
}

// Stop terminates the planner.
func (s *Service) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.stopping {
		stopped := s.stopped
		s.mu.Unlock()
		<-stopped
		return
	}
	s.stopping = true
	if s.activeReplanCancel != nil {
		s.activeReplanCancel()
	}
	if s.shadowCancel != nil {
		s.shadowCancel()
	}
	s.mu.Unlock()
	close(s.stop)
	<-s.done
	// beginReplanLocked performs Add while holding the same lock that set
	// stopping, so no new Add can race with this Wait.
	s.replanWG.Wait()
	// startCoreDPShadow adds under the same lock that set stopping, so no new
	// challenger can start after this point; closing the worker before its
	// in-flight call returned would only manufacture a shadow error.
	s.shadowWG.Wait()
	if s.Optimizer != nil {
		_ = s.Optimizer.Close()
	}
	close(s.stopped)
}

func (s *Service) ConfiguredOptimizer() PlanOptimizer {
	if s == nil {
		return nil
	}
	if s.Optimizer != nil {
		return s.Optimizer
	}
	return nil
}

// OptimizerIsChampion reports whether the external optimizer produces the
// active plan, as opposed to shadowing the Core planner.
func (s *Service) OptimizerIsChampion() bool {
	return s != nil && s.Optimizer != nil
}

func (s *Service) loop(ctx context.Context) {
	defer close(s.done)
	s.replan(ctx, "scheduled")
	interval := s.Interval
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	var reactiveTick <-chan time.Time
	reactiveInterval := s.ReactiveInterval
	if reactiveInterval <= 0 && (s.Loadpoints != nil || s.Loadpoint != nil) {
		reactiveInterval = 5 * time.Second
	}
	if reactiveInterval > 0 && (s.PVDivergenceWh > 0 || s.LoadDivergenceWh > 0 || s.Loadpoints != nil || s.Loadpoint != nil) {
		rt := time.NewTicker(reactiveInterval)
		defer rt.Stop()
		reactiveTick = rt.C
	}
	for {
		select {
		case <-s.stop:
			return
		case <-ctx.Done():
			return
		case <-t.C:
			s.mu.RLock()
			next := s.Interval
			s.mu.RUnlock()
			if next > 0 && next != interval {
				t.Reset(next)
				interval = next
			}
			s.replan(ctx, "scheduled")
		case <-reactiveTick:
			s.checkDivergence(ctx)
			s.checkTwinDrift(ctx)
		}
	}
}

// checkDivergence compares live PV + load to what the current slot of
// the cached plan expected. If the gap exceeds thresholds AND the
// cooldown has elapsed, trigger an off-schedule replan so the plan
// catches up with reality.
func (s *Service) checkDivergence(ctx context.Context) {
	s.mu.RLock()
	plan := s.last
	params := s.lastParams
	last := s.lastReplanAt
	s.mu.RUnlock()
	if plan == nil || len(plan.Actions) == 0 {
		return
	}
	if time.Since(last) < s.MinReplanGap {
		return
	}
	if s.loadpointStateDiverged(plan, params, time.Now()) {
		s.replan(ctx, "loadpoint_soc_changed")
		return
	}
	// Find the slot covering now.
	nowMs := time.Now().UnixMilli()
	var slot *Action
	for i := range plan.Actions {
		a := &plan.Actions[i]
		end := a.SlotStartMs + int64(a.SlotLenMin)*60*1000
		if nowMs >= a.ExecutionStart() && nowMs < end {
			slot = a
			break
		}
	}
	if slot == nil {
		return
	}
	// Live PV — sum online DerPV readings only (site sign: negative =
	// generating). Offline/stale DER readings stay cached in telemetry for UI
	// continuity, but must not drive reactive replans.
	var pvW float64
	for _, r := range s.Tele.ReadingsByType(telemetry.DerPV) {
		if !s.driverOnline(r.Driver) {
			continue
		}
		pvW += r.SmoothedW
	}

	loadW, haveLoad := s.liveHouseLoadW()

	// Leaky integral of energy error (Wh). Decay with an 8-minute
	// half-life so transients fade but a sustained offset accumulates.
	// decay = 0.5^(dt/halflife), halflife = 480s. Shortened from 15 min
	// to react ~2× faster — replanning is cheap (~100 ms DP) and the old
	// half-life left stale plans in flight every time the integral was
	// dominated by minutes-old residuals.
	const halflifeS = 480.0
	tickMs := time.Now().UnixMilli()
	dtS := 0.0
	if s.lastTickMs > 0 {
		dtS = float64(tickMs-s.lastTickMs) / 1000.0
	}
	s.lastTickMs = tickMs
	decay := 1.0
	if dtS > 0 {
		decay = math.Pow(0.5, dtS/halflifeS)
	}
	dtH := dtS / 3600.0
	pvErrW := pvW - slot.PVW
	s.mu.Lock()
	s.pvErrIntWh = s.pvErrIntWh*decay + pvErrW*dtH
	if haveLoad {
		loadErrW := loadW - slot.LoadW
		s.loadErrIntWh = s.loadErrIntWh*decay + loadErrW*dtH
	} else {
		s.loadErrIntWh *= decay
	}
	pvInt := s.pvErrIntWh
	loadInt := s.loadErrIntWh
	s.mu.Unlock()

	reason := ""
	switch {
	case s.PVDivergenceWh > 0 && math.Abs(pvInt) > s.PVDivergenceWh:
		reason = "reactive-pv"
	case s.LoadDivergenceWh > 0 && math.Abs(loadInt) > s.LoadDivergenceWh:
		reason = "reactive-load"
	}
	if reason == "" {
		return
	}
	slog.Info("mpc: reactive replan",
		"reason", reason,
		"pv_err_wh", pvInt, "loadint_wh", loadInt,
		"pv_w_now", pvW, "plan_pv_w", slot.PVW,
		"load_w_now", loadW, "plan_load_w", slot.LoadW)
	// Reset integrals after triggering so we don't immediately re-fire.
	s.mu.Lock()
	s.pvErrIntWh = 0
	s.loadErrIntWh = 0
	s.mu.Unlock()
	s.replan(ctx, reason)
}

// snapshotPredictions samples the PV + load twins at the build-time slot
// grid so the twin-drift detector can later re-sample at the same
// timestamps and compute RMSE. Returns nil when neither predictor is
// wired — twin-drift is a no-op in that case.
func (s *Service) snapshotPredictions(slots []Slot, forecasts []state.ForecastPoint, pvFn PVPredictor, loadFn LoadPredictor) *plannedPredictions {
	if s == nil || (pvFn == nil && loadFn == nil) {
		return nil
	}
	horizon := s.TwinDriftHorizonSlots
	if horizon <= 0 {
		horizon = 16
	}
	n := len(slots)
	if n > horizon {
		n = horizon
	}
	if n == 0 {
		return nil
	}
	pp := &plannedPredictions{
		slotStart: make([]time.Time, n),
		builtAt:   time.Now(),
	}
	if pvFn != nil {
		pp.pv = make([]float64, n)
		pp.pvCovered = make([]bool, n)
	}
	if loadFn != nil {
		pp.load = make([]float64, n)
	}
	for i := 0; i < n; i++ {
		ts := time.UnixMilli(slots[i].StartMs).UTC()
		pp.slotStart[i] = ts
		if pvFn != nil {
			_, directInput := lookupPVInput(forecasts, slots[i].StartMs)
			cloud, cloudInput := lookupCloudInput(forecasts, slots[i].StartMs)
			if directInput == nil && cloudInput == nil {
				// The plan did not call the twin without a covered weather
				// interval, so this slot has no model-drift baseline either.
			} else {
				pp.pvCovered[i] = true
				pv := pvFn(ts, cloud)
				if math.IsNaN(pv) || math.IsInf(pv, 0) || pv < 0 {
					pv = 0
				}
				pp.pv[i] = pv
			}
		}
		if loadFn != nil {
			ld := loadFn(ts)
			if math.IsNaN(ld) || math.IsInf(ld, 0) || ld < 0 {
				ld = 0
			}
			pp.load[i] = ld
		}
	}
	return pp
}

// checkTwinDrift compares the PV + load twin's CURRENT predictions over
// the next horizon slots to the snapshot the active plan was built on.
// RMSE per signal; trigger replan when either exceeds its threshold.
// Subject to MinReplanGap cooldown. No-op when no snapshot exists (e.g.
// before the first replan) or predictors aren't wired.
func (s *Service) checkTwinDrift(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.RLock()
	pp := s.plannedPredictions
	last := s.lastReplanAt
	pvThresh := s.TwinDriftPVW
	loadThresh := s.TwinDriftLoadW
	pvFn := s.PV
	loadFn := s.Load
	s.mu.RUnlock()
	if pp == nil || len(pp.slotStart) == 0 {
		return
	}
	if pvFn == nil && loadFn == nil {
		return
	}
	if pvThresh <= 0 && loadThresh <= 0 {
		return
	}
	if time.Since(last) < s.MinReplanGap {
		return
	}

	// Re-sample at the same slot timestamps. Need forecasts again for
	// cloud lookup (PV predictor signature). Read from store; on error
	// we fall back to a 50% cloud prior — the comparison is still valid
	// because the original snapshot would have used the same fallback.
	var forecasts []state.ForecastPoint
	if s.Store != nil && pvFn != nil {
		untilMs := pp.slotStart[len(pp.slotStart)-1].UnixMilli() + 24*3600*1000
		sinceMs := pp.slotStart[0].Add(-plannerWeatherLookback).UnixMilli()
		if fs, err := s.Store.LoadForecasts(sinceMs, untilMs); err == nil {
			forecasts = fs
		}
	}

	var pvSumSq, loadSumSq float64
	pvCount, loadCount := 0, 0
	for i, ts := range pp.slotStart {
		if pvFn != nil && pvThresh > 0 && len(pp.pv) == len(pp.slotStart) {
			covered := len(pp.pvCovered) == 0 || (len(pp.pvCovered) == len(pp.slotStart) && pp.pvCovered[i])
			if covered {
				cloud := lookupCloud(forecasts, ts.UnixMilli())
				pv := pvFn(ts, cloud)
				if math.IsNaN(pv) || math.IsInf(pv, 0) || pv < 0 {
					pv = 0
				}
				d := pv - pp.pv[i]
				pvSumSq += d * d
				pvCount++
			}
		}
		if loadFn != nil && loadThresh > 0 && len(pp.load) == len(pp.slotStart) {
			ld := loadFn(ts)
			if math.IsNaN(ld) || math.IsInf(ld, 0) || ld < 0 {
				ld = 0
			}
			d := ld - pp.load[i]
			loadSumSq += d * d
			loadCount++
		}
	}
	var pvRMSE, loadRMSE float64
	if pvCount > 0 {
		pvRMSE = math.Sqrt(pvSumSq / float64(pvCount))
	}
	if loadCount > 0 {
		loadRMSE = math.Sqrt(loadSumSq / float64(loadCount))
	}

	reason := ""
	switch {
	case pvThresh > 0 && pvRMSE > pvThresh:
		reason = "twin-drift-pv"
		slog.Info("mpc: reactive replan", "trigger", "twin-drift-pv", "rmse", pvRMSE)
	case loadThresh > 0 && loadRMSE > loadThresh:
		reason = "twin-drift-load"
		slog.Info("mpc: reactive replan", "trigger", "twin-drift-load", "rmse", loadRMSE)
	}
	if reason == "" {
		return
	}
	s.replan(ctx, reason)
}

// Replan recomputes the plan once using current prices + forecast + SoC.
// It labels the plan "manual", the operator's request, so only tests and
// POST /api/mpc/replan use it. Core's own triggers call ReplanWithReason
// with their cause.
func (s *Service) Replan(ctx context.Context) *Plan { return s.replan(ctx, "manual") }

// ReplanWithReason is Replan with an explicit reason string that lands
// in slog + the diagnose snapshot. Use it when an external event (API
// mutation, settings change, mode flip) forces a replan — the default
// "scheduled" reason loses that provenance, which makes time-travel
// debugging harder when the operator asks "why did the plan change at
// 12:34?". Reasons should be short kebab-style, e.g.
// "surplus_only_disabled", "target_soc_changed", "mode_changed".
func (s *Service) ReplanWithReason(ctx context.Context, reason string) *Plan {
	return s.replan(ctx, reason)
}

// RequestReplan registers the new generation before returning and computes it
// in the background. A saved setting must not wait for the planner to finish.
// One worker keeps only the latest waiting request. Cancellation may not stop
// a Go solve already in progress, so starting a worker per edit would pile up
// obsolete solves. Stop waits for accepted work, including the queued request.
func (s *Service) RequestReplan(reason string) {
	s.requestReplan(reason, nil)
}

// requestReplan applies change and registers the new generation under one
// lock, so no older solve can publish a plan after the change is visible.
func (s *Service) requestReplan(reason string, change func()) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if change != nil {
		change()
	}
	request := s.beginReplanLocked(context.Background(), reason)
	if !request.accepted {
		s.mu.Unlock()
		request.cancel()
		return
	}
	previous := s.queuedReplan
	s.queuedReplan = &request
	startWorker := !s.requestedReplanRunning
	s.requestedReplanRunning = true
	changed := s.planChanged
	s.mu.Unlock()
	tell(changed)
	if previous != nil {
		s.finishReplan(*previous)
	}
	if startWorker {
		go s.runRequestedReplans()
	}
}

func (s *Service) runRequestedReplans() {
	for {
		s.mu.Lock()
		request := s.queuedReplan
		s.queuedReplan = nil
		if request == nil {
			s.requestedReplanRunning = false
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		s.runReplan(*request)
	}
}

// IsReplanning reports whether the newest request is queued or running,
// including diagnostic writes after its plan has been published.
func (s *Service) IsReplanning() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeReplanCancel != nil
}

func (s *Service) replan(ctx context.Context, reason string) *Plan {
	return s.runReplan(s.beginReplan(ctx, reason))
}

func (s *Service) beginReplan(ctx context.Context, reason string) replanRequest {
	s.mu.Lock()
	request := s.beginReplanLocked(ctx, reason)
	var changed []func()
	if request.accepted {
		changed = s.planChanged
	}
	s.mu.Unlock()
	tell(changed)
	return request
}

// beginReplanLocked assigns the generation and snapshots the effective
// defaults under the same lock. Callers that change Defaults first, such as
// SetMode, use this form so no old solve can commit in between those actions.
func (s *Service) beginReplanLocked(ctx context.Context, reason string) replanRequest {
	if reason == "" {
		reason = "manual"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	requestCtx, cancel := context.WithCancel(ctx)
	if s.stopping {
		cancel()
		return replanRequest{
			params: s.Defaults,
			fleet:  append([]BatteryFleetMember(nil), s.BatteryFleet...),
			reason: reason,
			ctx:    requestCtx,
			cancel: cancel,
		}
	}
	if s.activeReplanCancel != nil {
		s.activeReplanCancel()
	}
	if usesDownsidePV(s.Optimizer) && s.shadowCancel != nil {
		s.shadowCancel()
	}
	canceledByService := &atomic.Bool{}
	serviceCancel := func() {
		canceledByService.Store(true)
		cancel()
	}
	s.latestReplanGeneration++
	s.lastPlanningError = ""
	s.planningWarnings = nil
	s.activeReplanCancel = serviceCancel
	s.replanWG.Add(1)
	return replanRequest{
		generation:        s.latestReplanGeneration,
		startedAt:         time.Now(),
		params:            s.Defaults,
		fleet:             append([]BatteryFleetMember(nil), s.BatteryFleet...),
		site:              s.SiteEconomics,
		safetyK:           s.PVForecastSafetyK,
		minSpread:         s.MinArbitrageSpreadOreKwh,
		reason:            reason,
		ctx:               requestCtx,
		cancel:            cancel,
		canceledByService: canceledByService,
		accepted:          true,
	}
}

func (r replanRequest) wasCanceledByService() bool {
	return r.canceledByService != nil && r.canceledByService.Load()
}

func (s *Service) finishReplan(request replanRequest) {
	defer s.replanWG.Done()
	contextErr := request.ctx.Err()
	request.cancel()
	var changed []func()
	s.mu.Lock()
	if request.generation == s.latestReplanGeneration {
		s.activeReplanCancel = nil
		if s.publishedReplanGeneration != request.generation {
			if s.lastPlanningError == "" {
				if contextErr != nil {
					s.lastPlanningError = "Planning stopped: " + contextErr.Error()
				} else {
					s.lastPlanningError = "Planning did not produce a usable plan"
				}
			}
			// Keep the last plan during a normal recalculation, but stop using
			// it when the replacement fails. A later retry must publish a new
			// plan before dispatch resumes; queuing work alone is not enough.
			s.failedReplanGeneration = request.generation
			changed = s.planChanged
		}
	}
	s.mu.Unlock()
	tell(changed)
}

func (s *Service) canceledReplan(request replanRequest, stage string) *Plan {
	slog.Debug("mpc: canceled replan",
		"generation", request.generation,
		"mode", request.params.Mode,
		"reason", request.reason,
		"stage", stage,
		"err", request.ctx.Err())
	return s.Latest()
}

// Resolution caps for a replan whose state space carries an EV
// loadpoint. See derateResolutionForLoadpoint.
const (
	loadpointSoCLevelCap    = 101
	loadpointActionLevelCap = 201
)

// derateResolutionForLoadpoint caps the battery grid once a loadpoint
// extends the state space. DP complexity is O(N·S·A·EL·EA), and the EV
// dimensions multiply the battery grid by ~50×: carrying the
// battery-only 201×401 into an EV replan pushes it from ~0.1 s toward
// ~5 s, past the replan budget. The caps hold EV replans near 1 s.
// Grids already at or below them pass through untouched.
func derateResolutionForLoadpoint(socLevels, actionLevels int) (int, int) {
	if socLevels > loadpointSoCLevelCap {
		socLevels = loadpointSoCLevelCap
	}
	if actionLevels > loadpointActionLevelCap {
		actionLevels = loadpointActionLevelCap
	}
	return socLevels, actionLevels
}

func (s *Service) runReplan(request replanRequest) *Plan {
	if !request.accepted {
		request.cancel()
		return s.Latest()
	}
	defer s.finishReplan(request)
	defer s.persistPlanningFailure()
	ctx := request.ctx
	p := request.params
	var slots, forecastInputs, solverInputs []Slot
	var optimizerErr error
	fail := func(stage, message string) *Plan {
		inputs := slots
		if solverInputs != nil {
			inputs = solverInputs
		}
		if len(inputs) == 0 {
			inputs = forecastInputs
		}
		s.recordPlanningFailure(request, stage, message, inputs, p, optimizerErr)
		return s.failedReplan(request, message)
	}
	if request.wasCanceledByService() {
		return s.canceledReplan(request, "start")
	}
	site := request.site
	fuseMaxW, maxExportW := site.FuseMaxW, site.MaxExportW
	if err := validateServiceGridLimits(fuseMaxW, maxExportW); err != nil {
		slog.Error("mpc: invalid grid limits; keeping previous plan",
			"generation", request.generation,
			"mode", request.params.Mode,
			"reason", request.reason,
			"err", err)
		return fail("inputs", err.Error())
	}
	now := s.planningNow()
	s.mu.RLock()
	horizon := s.Horizon
	baseLoad := s.BaseLoad
	s.mu.RUnlock()
	if horizon <= 0 {
		horizon = 48 * time.Hour
	}
	untilMs := now.Add(horizon).UnixMilli()
	sinceMs := now.UnixMilli() - 15*60*1000 // small margin — slot starting ≤15min ago still in-flight

	prices, err := s.Store.LoadPrices(s.Zone, sinceMs, untilMs)
	if err != nil {
		slog.Warn("mpc: load prices", "err", err)
		return fail("inputs", "Could not load electricity prices: "+err.Error())
	}
	if request.wasCanceledByService() {
		return s.canceledReplan(request, "load-prices")
	}
	// The plan covers the published prices and nothing beyond them.
	if len(prices) == 0 {
		slog.Info("mpc: no prices available yet")
		return fail("inputs", "Waiting for electricity prices")
	}

	// Price rows may start up to 15 minutes before now, while weather rows
	// are normally hourly. Include the preceding weather hour so the row that
	// covers an in-flight price slot is not dropped just because its own start
	// is older than the price margin.
	forecastSinceMs := sinceMs - plannerWeatherLookback.Milliseconds()
	forecasts, err := s.Store.LoadForecasts(forecastSinceMs, untilMs)
	if err != nil {
		slog.Warn("mpc: load forecasts", "err", err)
		// continue without PV forecast
	}
	forecasts = usableForecasts(forecasts, now.UnixMilli())

	pv, correct, load := s.PV, s.PVResidualCorrect, s.Load
	var captured ForecastInputs
	if s.ForecastSnapshot != nil {
		captured = s.ForecastSnapshot(now, forecasts)
		pv, correct, load = captured.PV, captured.PVResidualCorrect, captured.Load
		if captured.Weather != nil {
			forecasts = captured.Weather
		}
	}
	slots = buildSlots(prices, forecasts, baseLoad, now.UnixMilli(), pv, correct, load, captured.PVWeight)
	// Resolve receives the complete legacy forecast, so its frozen shadow
	// matches what the previous pipeline would have used.
	legacySlots := append([]Slot(nil), slots...)
	if captured.Resolve != nil && len(slots) > 0 {
		if request.wasCanceledByService() {
			return s.canceledReplan(request, "forecast-start")
		}
		forecastCtx, cancelForecast := context.WithTimeout(ctx, 2*time.Second)
		resolved := captured.Resolve(forecastCtx, append([]Slot(nil), slots...))
		cancelForecast()
		if request.wasCanceledByService() {
			return s.canceledReplan(request, "forecast-resolve")
		}
		if len(resolved) != len(slots) {
			slog.Error("mpc: forecast changed horizon length; keeping previous plan")
			return fail("inputs", "The forecast changed the planning horizon")
		}
		for i := range slots {
			if resolved[i].StartMs != slots[i].StartMs || resolved[i].LenMin != slots[i].LenMin {
				slog.Error("mpc: forecast changed interval; keeping previous plan", "slot", i)
				return fail("inputs", fmt.Sprintf("The forecast changed planning slot %d", i))
			}
			// Forecast selection cannot replace market data or physical limits.
			slots[i].PVW, slots[i].LoadW = resolved[i].PVW, resolved[i].LoadW
		}
	}
	// Keep both forecast paths aligned before deriving any per-slot limits.
	// Off the grid a band is not cut into the timeline: minimum and
	// maximum are both released.
	siteOffGrid := s.SiteOffGrid()
	var socBands []SocBand
	if !siteOffGrid {
		socBands = s.SocBands(now)
	}
	nowMs := now.UnixMilli()
	slots = splitForSocBands(slots, socBands, nowMs)
	legacySlots = splitForSocBands(legacySlots, socBands, nowMs)
	forecastInputs = append([]Slot(nil), slots...)
	liveLoadW, liveLoadOK := s.liveHouseLoadW()
	liveLoadOK = liveLoadOK && finite(liveLoadW) && liveLoadW >= 0
	overlayLiveHouseLoad(slots, liveLoadW, liveLoadOK)
	// After selection, so it also corrects a primary forecast whose worker
	// sees no measured PV of its own. The archive keeps the selected forecast.
	selectedPV := slotPV(slots)
	anchorPVToMeasured(slots, now.UnixMilli(), captured.PVNowcast)
	// The point forecast as selected, with the live meter's in-flight load.
	// A published load that differs from it is Core's recovery.
	pointInputs := append([]Slot(nil), slots...)
	var forecastWarnings []string
	admitted, forecastErr := recoverInvalidForecastLoads(slots, legacySlots, baseLoad)
	if forecastErr != nil {
		s.recordPlanningFailure(request, "forecast_inputs", forecastErr.Error(), slots, p, nil)
		forecastWarnings = append(forecastWarnings, forecastErr.Error())
	}
	slots = admitted
	// Qualified load models own their level. Unqualified historic daily
	// totals must not impose a floor on a changed or low-load household.
	if len(slots) == 0 {
		return fail("inputs", "No current electricity price slots are available")
	}
	requestedSlots := len(slots)
	var inputErr error
	slots, inputErr = planningInputPrefix(slots)
	if loaded, loadErr := houseLoadPrefix(slots); loadErr != nil {
		slots, inputErr = loaded, loadErr
	}
	if inputErr != nil {
		s.recordPlanningFailure(request, "forecast_inputs", inputErr.Error(), forecastInputs, p, nil)
	}
	if len(slots) == 0 {
		slog.Error("mpc: invalid current planning input; keeping previous plan", "err", inputErr)
		return fail("inputs", inputErr.Error())
	}
	// Keep point and caution inputs separate. Both planners retain a valid
	// point plan before trying caution; calibration still uses point errors.
	fallbackSlots := append([]Slot(nil), slots...)
	var pvUncertaintyW, pvRelativeUncertainty float64
	pvUncertainty := s.PVUncertaintyW
	pvRelative := s.PVRelativeUncertainty
	if pvUncertainty != nil {
		// One replan must use one uncertainty snapshot. Reading the live model
		// twice could give the plan and its recorded diagnostic different
		// physics for the same request.
		pvUncertaintyW = pvUncertainty()
	}
	if pvRelative != nil {
		pvRelativeUncertainty = pvRelative()
	}
	if s.ForecastSnapshot != nil {
		pvUncertaintyW, pvRelativeUncertainty = captured.PVUncertaintyW, captured.PVRelativeUncertainty
	}

	// Plumb the site fuse + export ceiling into per-slot limits so the DP
	// joint-plans battery + EV under the grid constraints instead of
	// producing plans dispatch then has to scale at execution time. The DP
	// already honours Slot.Limits.MaxImportW + MaxExportW (mpc.go:450).
	// Import is bounded by the fuse (the breaker trips on |I| regardless of
	// sign); export by the tighter of the fuse and the operator's
	// max_export_w — the latter protects inverters that trip on sustained
	// export below the breaker rating (the recurring Ferroamp 0x8030
	// fault). Pre-fix this only set MaxImportW, producing plans like a
	// 14:45 slot grid=-14.2 kW past an 11 kW fuse.
	clampSlotGridLimits(slots, fuseMaxW, maxExportW)
	clampSlotGridLimits(fallbackSlots, fuseMaxW, maxExportW)
	var phaseImbalanceW float64
	if s.PhaseImbalanceW != nil {
		phaseImbalanceW = s.PhaseImbalanceW()
	}
	limitNearImportForPhases(slots, now, fuseMaxW, phaseImbalanceW)
	limitNearImportForPhases(fallbackSlots, now, fuseMaxW, phaseImbalanceW)
	var importCeiling ImportCeiling
	if s.ImportCeiling != nil {
		importCeiling = s.ImportCeiling()
	}

	if s.PVCurtailmentProbe != nil {
		p.PVCurtailment = s.PVCurtailmentProbe()
	}
	if p.Mode == "" {
		p.Mode = ModeSelfConsumption
	}
	fleet := request.fleet
	// A battery that calibrates itself takes no command and its charge level
	// is its own until it is done, so the plan leaves it out rather than
	// keep a plan made before it began. The control tick replans when it
	// starts and ends (battery_calibration.go in cmd/ftw). Only Energyplan
	// plans a site without storage; Core's own planner keeps the last plan.
	var calibrating []string
	planWithout := func(p Params) (Params, *Plan) {
		if s.Optimizer == nil {
			return p, fail("inputs", calibrationWait(calibrating))
		}
		return withoutBattery(p), nil
	}
	if len(fleet) > 0 {
		if err := validateBatteryFleetMembers(fleet); err != nil {
			slog.Error("mpc: invalid optimization parameters; keeping previous plan", "err", err)
			return fail("inputs", err.Error())
		}
		calibrating = s.calibratingBatteries(fleetDrivers(fleet))
		var ok bool
		p, ok = s.onlineFleetParams(p, fleet, fuseMaxW)
		if !ok && len(calibrating) > 0 {
			var waiting *Plan
			if p, waiting = planWithout(p); waiting != nil {
				return waiting
			}
		} else if !ok {
			slog.Warn("mpc: no online battery capacity with SoC — keeping previous plan")
			return fail("inputs", "Waiting for an online battery with capacity and charge level")
		}
	} else if p.CapacityWh > 0 {
		var ok bool
		p.InitialSoC, ok = currentSoC(s.Tele, p.InitialSoC)
		if !ok {
			calibrating = s.calibratingBatteries(nil)
			if len(calibrating) == 0 {
				return fail("inputs", "Waiting for an online battery with a fresh charge level")
			}
			var waiting *Plan
			if p, waiting = planWithout(p); waiting != nil {
				return waiting
			}
		}
	} else {
		p.InitialSoC = 0
	}

	executionNow := s.planningNow()
	if !trimFirstExecutionSlot(slots, executionNow) {
		return s.expiredReplan(request)
	}
	if len(fallbackSlots) > 0 {
		fallbackSlots[0].ExecutionStartMs = slots[0].ExecutionStartMs
	}

	// Export pricing is per-slot now: pass bonus/fee into Params so
	// the DP can compute `slot.SpotOre + bonus − fee` per slot. Leave
	// p.ExportOrePerKWh at 0 (operators can still set it via Params
	// to force a flat feed-in tariff).
	p.ExportBonusOreKwh = site.ExportBonusOreKwh
	p.ExportFeeOreKwh = site.ExportFeeOreKwh
	p.MinArbitrageSpreadOreKwh = request.minSpread
	p.ExportFloorOreKwh = site.ExportFloorOreKwh
	p.PVForecastSafetyK = request.safetyK
	p.DemandCharges = s.demandChargesFor(site, slots, executionNow)
	p.ImportHours = importHours(slots, importCeiling)
	if p.ImportHours != nil {
		p.ImportMeanW = importCeiling.MeanW
	}
	if pvUncertainty != nil || s.ForecastSnapshot != nil {
		p.PVUncertaintyW = pvUncertaintyW
	}
	if pvRelative != nil || s.ForecastSnapshot != nil {
		p.PVRelativeUncertainty = pvRelativeUncertainty
	}
	// Set when the plan does without its caution forecast. It reaches the
	// published plan only when the planning style asks for caution.
	cautionOff := false
	if cautionErr := validateForecastCaution(p); cautionErr != nil {
		// Preserve the raw optional model/preference before disabling caution.
		// Hardware, telemetry, prices and goals still pass their strict gates.
		s.recordPlanningFailure(request, "risk_inputs", cautionErr.Error(), fallbackSlots, p, nil)
		forecastWarnings = append(forecastWarnings, "Forecast caution is invalid; using the point forecast: "+cautionErr.Error())
		cautionOff = true
		p.PVForecastSafetyK, p.PVUncertaintyW, p.PVRelativeUncertainty = 0, 0, 0
	} else {
		applyPVDownsidePerSlot(fallbackSlots, p.PVForecastSafetyK,
			p.PVRelativeUncertainty, p.PVUncertaintyW)
		if captured.Risk != nil {
			captured.Risk(slots, fallbackSlots, p.PVForecastSafetyK)
		}
	}
	if recovered, err := recoverInvalidForecastLoads(fallbackSlots, slots, baseLoad); err != nil {
		s.recordPlanningFailure(request, "risk_inputs", err.Error(), fallbackSlots, p, nil)
		// The replacements here are the point loads, not legacy or the prior.
		forecastWarnings = append(forecastWarnings, "Forecast caution had invalid load values; using the point forecast for those slots")
		fallbackSlots = recovered
		// Point loads in every slot leave no caution; some slots leave some.
		cautionOff = cautionOff || sameForecast(fallbackSlots, slots)
	}
	// Keep the point forecast distinct from the downside inputs passed to the
	// solver. Calibrating point errors against the risk adjustment biases them.
	baseForecastSlots := append([]Slot(nil), slots...)

	// The owner's backup reserve holds a floor in every slot set, sized on
	// the cautious forecast, and a refill target once the fleet is short.
	var reservePlan *ReservePlan
	if reserve := s.BackupReserve(); reserve.Active() && p.CapacityWh > 0 {
		floors := backupReserveFloors(fallbackSlots, p, reserve, baseLoad)
		shortSince := s.reserveShortfall(p.InitialSoC, floors[0], executionNow)
		reservePlan = applyBackupReserve([][]Slot{slots, fallbackSlots, baseForecastSlots},
			fallbackSlots, p, reserve, baseLoad, shortSince)
	}
	// SoC bands, including the battery goal, are the only per-slot bounds
	// besides the backup reserve. Off the grid they are listed and not
	// applied: minimum and maximum are both released.
	var bandPlans []BandPlan
	if p.CapacityWh > 0 {
		if siteOffGrid {
			if live := s.SocBands(executionNow); len(live) > 0 {
				bandPlans = releasedBandPlans(live, p)
			}
		} else if len(socBands) > 0 {
			bandPlans = applySocBands([][]Slot{slots, fallbackSlots, baseForecastSlots}, slots, p, socBands)
		}
	}

	// Default terminal valuation. Mode-dependent because self-consumption
	// is a constrained game: the battery can only offset local load, not
	// export, so stored energy is worth what it SAVES on future import
	// (retail) MINUS what you'd otherwise have earned exporting surplus
	// PV into the grid. Using the full retail import price as the terminal
	// value overvalues SoC by the export rate, so the DP always picks
	// "idle, import to cover load" over "discharge now, refill from PV
	// tomorrow" (because discharging loses η_rt while the extra retail-
	// priced terminal credit is never realised).
	if p.TerminalSoCPrice <= 0 {
		terminalPrices := prices
		if inputErr != nil {
			terminalPrices = make([]state.PricePoint, len(slots))
			for i, slot := range slots {
				terminalPrices[i] = state.PricePoint{TotalOreKwh: slot.PriceOre, SpotOreKwh: slot.SpotOre}
			}
		}
		switch p.Mode {
		case ModeSelfConsumption, ModeCheapCharge, ModePassiveArbitrage:
			p.TerminalSoCPrice = selfConsumptionTerminalPrice(terminalPrices,
				site.ExportBonusOreKwh, site.ExportFeeOreKwh)
		default:
			// Arbitrage: stored SoC at horizon end will be discharged at
			// the more expensive hours, not at a typical hour. Mean of
			// all prices systematically undervalues this — on a site
			// with a strong evening peak (e.g. 170 öre midday vs 345 öre
			// peak, mean 262), it credits each kWh at 262 öre while the
			// planner could discharge it at 345. The under-credit makes
			// the DP too willing to dump SoC at mediocre prices because
			// holding it "isn't worth much".
			//
			// Use the mean of the upper half of prices instead — a
			// principled proxy for "discharge happens when prices are at
			// or above median". For the 170/345 example this lifts the
			// terminal value from ~262 to ~310, much closer to the
			// realisable discharge value, without being naive about
			// always discharging at the peak.
			p.TerminalSoCPrice = upperHalfMeanPrice(terminalPrices)
		}
	}

	// The mathematical planner consumes every active loadpoint. Loadpoint is
	// also populated with the first entry for the emergency Go-DP fallback.
	var loadpointID string
	if s.Loadpoints != nil || s.Loadpoint != nil {
		if s.Loadpoints != nil {
			p.Loadpoints = s.Loadpoints()
		}
		if len(p.Loadpoints) == 0 && s.Loadpoint != nil {
			if spec := s.Loadpoint(); spec != nil {
				p.Loadpoints = []*LoadpointSpec{spec}
			}
		}
		for _, lp := range p.Loadpoints {
			if lp != nil && !lp.TargetAt.IsZero() {
				lp.TargetSlotIdx = departureSlot(slots, lp.TargetAt)
			}
		}
		priceChargeStarts(p.Loadpoints, slots, forecasts)
	}
	warnings := append(forecastWarnings, limitPlanningLoadpointSteps(&p)...)
	if len(calibrating) > 0 {
		warnings = append(warnings, calibrationWarning(calibrating))
	}
	// The worker's plan was published with the battery making the car's
	// room, because Core cannot plan this site itself (planOverrun).
	heldCarRoom := false
	s.mu.Lock()
	if request.generation == s.latestReplanGeneration {
		s.planningWarnings = warnings
	}
	s.mu.Unlock()
	if s.Loadpoints != nil || s.Loadpoint != nil {
		// Invalid physics must not disappear into a battery-only problem.
		if err := validateLoadpointSpecs(planningLoadpointSpecs(p), make(map[string]string)); err != nil {
			slog.Error("mpc: invalid optimization parameters; keeping previous plan", "err", err)
			return fail("inputs", err.Error())
		}
		active := p.activeLoadpoints()
		if len(active) > 0 {
			p.Loadpoints = active
			p.Loadpoint = active[0]
			loadpointID = active[0].ID
			p.SoCLevels, p.ActionLevels = derateResolutionForLoadpoint(p.SoCLevels, p.ActionLevels)
		}
	}

	prefix, slotErr := planningInputPrefix(slots)
	if slotErr != nil {
		s.recordPlanningFailure(request, "forecast_inputs", slotErr.Error(), slots, p, nil)
	}
	if len(prefix) == 0 {
		return s.failedReplan(request, slotErr.Error())
	}
	if len(prefix) < len(slots) {
		slots, fallbackSlots = slots[:len(prefix)], fallbackSlots[:len(prefix)]
		baseForecastSlots = baseForecastSlots[:len(prefix)]
		inputErr = slotErr
	}
	// Optional risk inputs cannot invalidate or shorten a valid point forecast.
	if riskErr := validatePlanningSlots(fallbackSlots); riskErr != nil {
		s.recordPlanningFailure(request, "risk_inputs", riskErr.Error(), fallbackSlots, p, nil)
		warnings = append(warnings, "Forecast caution inputs are invalid; using the point forecast: "+riskErr.Error())
		fallbackSlots = append([]Slot(nil), slots...)
		cautionOff = true
	}
	if err := validatePlanningParams(p); err != nil {
		slog.Error("mpc: invalid optimization parameters; keeping previous plan", "err", err)
		return fail("inputs", err.Error())
	}
	if planningParamsRequireRecovery(p) {
		// A battery outside its band still needs a plan, whichever planner
		// runs. Clamp onto the band edge and record the real reading; the
		// argument for clamping over refusing is in
		// clampParamsIntoOperatingBand. The worker gets the clamped state too:
		// Energyplan 0.7.0, given a start 0.1 Wh under the floor and a car,
		// published an idle battery for the whole horizon (#2043), and a
		// failed worker could not fall back to Core from an out-of-band start.
		clamped, ok := clampParamsIntoOperatingBand(&p)
		if !ok {
			slog.Error("mpc: battery state is not physically possible; keeping previous plan",
				"soc_start", p.InitialSoC,
				"soc_min", p.SoCMin,
				"soc_max", p.SoCMax)
			return fail("inputs", "Battery charge level cannot be represented within its limits")
		}
		if clamped {
			slog.Warn("mpc: planning from clamped SoC",
				"soc_real", p.InitialSoCUnclamped,
				"soc_clamped", p.InitialSoC,
				"delta_wh", (p.InitialSoC-p.InitialSoCUnclamped)*p.CapacityWh,
				"soc_min", p.SoCMin,
				"soc_max", p.SoCMax)
		}
		// The state is inside the band now, so this is an ordinary solve:
		// baselines, shadows and the Core fallback apply as usual.
	}

	slog.Info("mpc: optimize params",
		"mode", p.Mode,
		"terminal_ore", p.TerminalSoCPrice,
		"max_charge_w", p.MaxChargeW,
		"max_discharge_w", p.MaxDischargeW,
		"capacity_wh", p.CapacityWh,
		"soc_levels", p.SoCLevels,
		"action_levels", p.ActionLevels,
		"soc_start", p.InitialSoC,
		"loadpoint_active", p.Loadpoint != nil,
		"loadpoint_id", loadpointID,
		"phase_imbalance_w", phaseImbalanceW,
	)
	if request.wasCanceledByService() {
		return s.canceledReplan(request, "build-input")
	}
	var plan Plan
	coreChampion := s.Optimizer == nil
	downsidePrimary := usesDownsidePV(s.Optimizer)
	if downsidePrimary {
		slots = fallbackSlots
	}
	if coreChampion {
		// Keep a point plan before trying optional forecast caution.
		slots = fallbackSlots
		solverInputs = baseForecastSlots
		solveStart := time.Now()
		choice, err := corePlanWithForecastRecovery(context.WithoutCancel(ctx), slots, baseForecastSlots, p, baseLoad, liveLoadOK, s.planningNow)
		plan, slots = choice.plan, choice.slots
		cautionOff = cautionOff || choice.withoutCaution
		if choice.warning != "" {
			s.recordPlanningFailure(request, "forecast_recovery", choice.warning, fallbackSlots, p, nil)
			warnings = append(warnings, choice.warning)
			if choice.warning == forecastPriorWarning {
				baseForecastSlots = append([]Slot(nil), slots...)
			}
		}
		fallbackSlots = append([]Slot(nil), slots...)
		if request.wasCanceledByService() {
			return s.canceledReplan(request, "core-recovery")
		}
		if err != nil {
			return fail("core_optimizer", "Core could not build a safe plan: "+err.Error())
		}
		setCoreReserveSolver(&plan, p, msSince(solveStart))
	} else {
		solverInputs = slots
		var candidate Plan
		var err error
		if downsidePrimary {
			choice, solveErr := planWithForecastMargin(ctx, baseForecastSlots, fallbackSlots, p, s.planningNow,
				func(ctx context.Context, inputs []Slot, p Params) (Plan, []Slot, error) {
					plan, err := s.Optimizer.Optimize(ctx, inputs, p)
					return plan, inputs, err
				})
			candidate, slots, err = choice.plan, choice.slots, solveErr
			cautionOff = cautionOff || choice.withoutCaution
			if choice.warning != "" {
				s.recordPlanningFailure(request, "forecast_caution", choice.warning, fallbackSlots, p, choice.marginErr)
				warnings = append(warnings, choice.warning)
			}
			if err == nil {
				fallbackSlots = append([]Slot(nil), slots...)
			}
		} else {
			candidate, err = s.Optimizer.Optimize(ctx, slots, p)
		}
		solverInputs = slots
		optimizerErr = err
		if forecastInfeasible(err) && !request.wasCanceledByService() {
			// Preserve the original failed exchange even when a simpler forecast
			// lets this same optimiser recover. Goals and limits stay unchanged.
			s.recordPlanningFailure(request, "primary_optimizer", err.Error(), slots, p, err)
			retryCtx, cancelRetry := context.WithTimeout(ctx, forecastRecoveryBudget)
			for _, attempt := range forecastRecoveryAttempts(slots, baseForecastSlots, baseLoad, liveLoadOK) {
				if retryCtx.Err() != nil {
					break
				}
				recovered, retryErr := s.Optimizer.Optimize(retryCtx, attempt.slots, p)
				if request.wasCanceledByService() {
					break
				}
				if retryErr == nil {
					// Only a downside planner solved the caution forecast.
					cautionOff = cautionOff || (downsidePrimary && !sameForecast(fallbackSlots, baseForecastSlots))
					candidate, slots, err = recovered, attempt.slots, nil
					baseForecastSlots = append([]Slot(nil), attempt.base...)
					fallbackSlots = append([]Slot(nil), attempt.slots...)
					warnings = append(warnings, attempt.reason)
					slog.Warn("mpc: optimiser recovered with a simpler forecast", "reason", attempt.reason)
					break
				}
				if !forecastInfeasible(retryErr) {
					break
				}
			}
			cancelRetry()
		}
		if request.wasCanceledByService() {
			return s.canceledReplan(request, "primary-solve")
		}
		if err == nil {
			if downsidePrimary || coreDPModelError(p) != nil {
				candidate.DPEvaluationShadow = nil
				candidate.DPShadow = nil
				candidate.Baselines = nil
				slog.Debug("mpc: deferring Core DP comparison",
					"background", downsidePrimary,
					"soc_start", p.InitialSoC,
					"soc_min", p.SoCMin,
					"soc_max", p.SoCMax)
			} else {
				evaluationStart := time.Now()
				dpEvaluation := Optimize(slots, p)
				dpEvaluation.Solver = coreSolverInfo(p, msSince(evaluationStart))
				candidate.DPEvaluationShadow = compareDPShadow(candidate, dpEvaluation)
				candidate.DPEvaluationShadow.ForecastBasis = "same base forecast input"
				candidate.DPEvaluationShadow.Solver = dpEvaluation.Solver
				candidate.DPEvaluationShadow.TotalCostOre = dpEvaluation.TotalCostOre
				candidate.DPEvaluationShadow.ActiveMinusShadowOre = candidate.TotalCostOre - dpEvaluation.TotalCostOre
				if candidate.DPEvaluationShadow.FirstAction != nil {
					mode, _, _ := actionToSlot(*candidate.DPEvaluationShadow.FirstAction, p.Mode)
					candidate.DPEvaluationShadow.FirstAction.EMSMode = mode
				}

				downsideStart := time.Now()
				dpShadow := Optimize(fallbackSlots, p)
				dpShadow.Solver = coreSolverInfo(p, msSince(downsideStart))
				candidate.DPShadow = compareDPShadow(candidate, dpShadow)
				candidate.DPShadow.ForecastBasis = "downside-pv fallback input"
				candidate.DPShadow.Solver = dpShadow.Solver
				candidate.DPShadow.TotalCostOre = dpShadow.TotalCostOre
				candidate.DPShadow.ActiveMinusShadowOre = candidate.TotalCostOre - dpShadow.TotalCostOre
				if candidate.DPShadow.FirstAction != nil {
					mode, _, _ := actionToSlot(*candidate.DPShadow.FirstAction, p.Mode)
					candidate.DPShadow.FirstAction.EMSMode = mode
				}

				optimizerSolveMs := 0.0
				if candidate.Solver != nil {
					optimizerSolveMs = candidate.Solver.SolveMs
				}
				slog.Info("mpc: active optimizer vs DP shadow",
					"optimizer_cost_ore", candidate.TotalCostOre,
					"dp_evaluation_cost_ore", dpEvaluation.TotalCostOre,
					"active_minus_evaluation_ore", candidate.DPEvaluationShadow.ActiveMinusShadowOre,
					"dp_shadow_cost_ore", dpShadow.TotalCostOre,
					"active_minus_shadow_ore", candidate.DPShadow.ActiveMinusShadowOre,
					"optimizer_solve_ms", optimizerSolveMs)
			}
			if request.wasCanceledByService() {
				return s.canceledReplan(request, "dp-shadow")
			}

			plan = candidate
		} else if overrun := (*planOverrun)(nil); errors.As(err, &overrun) && coreDPModelError(p) != nil {
			// Core cannot plan this site itself. The worker's plan keeps
			// every rule but the hours or the car's room. The live limit
			// still holds each hour, and the charger's room leaves battery
			// discharge out where the battery may not cover the car.
			if request.wasCanceledByService() {
				return s.canceledReplan(request, "primary-fallback")
			}
			s.recordPlanningFailure(request, "primary_optimizer", err.Error(), slots, p, optimizerErr)
			plan = overrun.plan
			// planWithForecastMargin returns only a point solve's error, so
			// this plan leaves out a caution forecast that differed.
			if downsidePrimary && !sameForecast(baseForecastSlots, fallbackSlots) {
				cautionOff = true
				warnings = append(warnings, "Forecast caution gave no plan Core could publish; using the point forecast.")
			}
			if overrun.hours != nil {
				p.ImportHours, p.ImportMeanW = nil, 0
				warnings = append(warnings, "Core cannot plan this site itself, so the plan may import more in an hour than the limit allows; Core still holds each hour to it: "+overrun.hours.Error())
			}
			if overrun.carRoom != nil {
				heldCarRoom = true
				warnings = append(warnings, "Core cannot plan this site itself, so the plan lets the battery make room for the car; the charger still leaves that room out: "+overrun.carRoom.Error())
			}
		} else {
			if request.wasCanceledByService() {
				return s.canceledReplan(request, "primary-fallback")
			}
			if modelErr := coreDPModelError(p); modelErr != nil {
				slog.Error("mpc: primary failed and fallback cannot represent this site; keeping previous plan", "err", err, "fallback", modelErr)
				return fail("core_fallback", "Optimizer failed: "+err.Error()+"; fallback unavailable: "+modelErr.Error())
			}
			s.recordPlanningFailure(request, "primary_optimizer", err.Error(), slots, p, optimizerErr)
			slog.Error("mpc: primary optimizer failed; using Core DP fallback", "err", err)
			slots = fallbackSlots
			solverInputs = baseForecastSlots
			solveStart := time.Now()
			choice, fallbackErr := corePlanWithForecastRecovery(context.WithoutCancel(ctx), slots, baseForecastSlots, p, baseLoad, liveLoadOK, s.planningNow)
			plan, slots = choice.plan, choice.slots
			cautionOff = cautionOff || choice.withoutCaution
			if choice.warning != "" {
				warnings = append(warnings, choice.warning)
				if choice.warning == forecastPriorWarning {
					baseForecastSlots = append([]Slot(nil), slots...)
				}
			}
			fallbackSlots = append([]Slot(nil), slots...)
			if request.wasCanceledByService() {
				return s.canceledReplan(request, "core-recovery")
			}
			if fallbackErr != nil {
				return fail("core_fallback", "Optimizer failed: "+err.Error()+"; Core could not build a safe plan: "+fallbackErr.Error())
			}
			setCoreReserveSolver(&plan, p, msSince(solveStart))
			// Mark Core's reserve as a fallback when the operator requested
			// the external planner. Clients use the flag to show that change.
			plan.Solver.Status = "fallback"
			plan.Solver.Fallback = true
			if plan.Solver.FallbackReason != "" {
				plan.Solver.FallbackReason = err.Error() + "; " + plan.Solver.FallbackReason
			} else {
				plan.Solver.FallbackReason = err.Error()
			}
		}
	}
	solverInputs = slots
	var horizonWarning string
	if inputErr != nil {
		horizonWarning = markShortenedPlan(&plan, slots, "Later planning inputs are invalid: "+inputErr.Error()+".")
	}
	if len(slots) < requestedSlots {
		if horizonWarning == "" {
			horizonWarning = plan.Solver.FallbackReason
		}
		warnings = append(warnings, horizonWarning)
		slog.Warn("mpc: publishing a shorter safe plan", "slots", len(slots), "requested_slots", requestedSlots, "reason", horizonWarning)
		baseForecastSlots = baseForecastSlots[:len(slots)]
		fallbackSlots = fallbackSlots[:len(slots)]
	}
	if err := validatePlanSlotAlignment(slots, plan.Actions); err != nil {
		slog.Error("mpc: rejected plan with invalid slot timeline",
			"generation", request.generation,
			"mode", p.Mode,
			"reason", request.reason,
			"err", err)
		return fail("plan_timeline", err.Error())
	}
	if err := ValidatePlan(slots, p, &plan); err != nil && !(heldCarRoom && onlyCarRoom(err)) {
		engine := "go-dp"
		if plan.Solver != nil && plan.Solver.Engine != "" {
			engine = plan.Solver.Engine
		}
		slog.Error("mpc: rejected plan that failed physical replay",
			"generation", request.generation,
			"mode", p.Mode,
			"reason", request.reason,
			"engine", engine,
			"err", err)
		return fail("plan_validation", err.Error())
	}

	// Tag each action with the effective EMS mode so the UI can render
	// a mode-band showing which strategy drives each slot.
	for i := range plan.Actions {
		mode, _, _ := actionToSlot(plan.Actions[i], p.Mode)
		plan.Actions[i].EMSMode = mode
		pvPoint, loadPoint := baseForecastSlots[i].PVW, baseForecastSlots[i].LoadW
		plan.Actions[i].ForecastPVW = &pvPoint
		plan.Actions[i].ForecastLoadW = &loadPoint
	}

	// Baselines — counter-factual dispatch costs over the same horizon
	// so the UI can show savings-vs-X numbers. Skip when already in
	// self-consumption mode: the SC baseline is the plan itself, which
	// makes the badge trivially zero and distracts from the price
	// signal. For SC runs the UI still has the plan cost on its own.
	if p.Mode != ModeSelfConsumption && coreDPModelError(p) == nil && (plan.Solver == nil || (!plan.Solver.Fallback && plan.Solver.Backend != "ev_reserve")) {
		bl := ComputeBaselines(slots, p)
		plan.Baselines = &bl
	}

	// Snapshot the twin predictions that went into this plan so the
	// twin-drift detector can compare today's predictor output against
	// the prediction the plan committed to. Sampled at the same slot
	// timestamps buildSlots used. forecasts cloud lookup mirrors the
	// path buildSlots takes for the PV predictor so the snapshot is
	// apples-to-apples with what's re-sampled later.
	var pp *plannedPredictions
	if captured.Resolve == nil {
		pp = s.snapshotPredictions(slots, forecasts, pv, load)
	}
	// The legacy shadow must not trigger drift replans for a primary forecast
	// it did not produce. Scheduled and live-power replan triggers still apply.

	s.mu.Lock()
	if s.stopping || request.wasCanceledByService() {
		s.mu.Unlock()
		return s.canceledReplan(request, "publish")
	}
	if request.generation != s.latestReplanGeneration {
		latest := s.latestReplanGeneration
		s.mu.Unlock()
		slog.Info("mpc: discarded superseded replan",
			"generation", request.generation,
			"latest_generation", latest,
			"mode", p.Mode,
			"reason", request.reason)
		return s.Latest()
	}
	if firstSlotExpired(plan.Actions, s.planningNow()) {
		s.mu.Unlock()
		return s.expiredReplan(request)
	}

	sanitizePlanLoads(&plan)
	// Every solver path, fallback included, publishes here. No reader has the
	// actions yet, and nothing edits them after this point.
	s.setLivePVSurplusSoCCapsLocked(plan.Actions, p)
	plan.DecisionID = s.nextDecisionIDLocked()
	// A safety_k of 0 asks for no caution; NaN asks for caution it cannot get.
	plan.CautionOff = cautionOff && request.safetyK != 0
	if reservePlan != nil {
		published := *reservePlan
		if published.RefillByMs != 0 {
			published.RefillShortWh = reserveRefillShortWh(slots, plan, published, p.Mode, p.CapacityWh)
		}
		plan.Reserve = &published
	}
	if len(bandPlans) > 0 {
		published := append([]BandPlan(nil), bandPlans...)
		for i := range published {
			if !published[i].Released {
				published[i].ShortWh = bandShortWh(slots, plan, published[i], p)
				published[i].SpillWh = bandSpillWh(slots, plan, published[i])
			}
			if goal := goalPlanFromBand(published[i]); goal != nil {
				plan.Goal = goal
			}
		}
		plan.Bands = published
	}
	cautionChanged := plan.CautionOff != (s.last != nil && s.last.CautionOff)
	s.last = &plan
	if f := s.lastPlanningFailure; f != nil && f.RecoveredDecisionID == "" {
		recovered := *f
		recovered.RecoveredDecisionID = plan.DecisionID
		recovered.RecoveredAtMs = time.Now().UnixMilli()
		s.lastPlanningFailure = &recovered
	}
	s.executionPlan = s.last
	s.lastSlots = slots
	s.lastParams = p
	s.lastLoadpointID = loadpointID
	s.lastReplanAt = time.Now()
	s.plannedPredictions = pp
	s.lastReason = request.reason
	s.publishedReplanGeneration = request.generation
	s.lastPlanningError = ""
	s.planningWarnings = warnings
	reason := request.reason
	replanAtMs := s.lastReplanAt.UnixMilli()
	saveDiag := s.SaveDiag
	changed := s.planChanged
	s.mu.Unlock()
	tell(changed)
	if cautionChanged && plan.CautionOff {
		slog.Warn("mpc: forecast caution off; the plan uses the point forecast",
			"decision_id", plan.DecisionID, "safety_k", request.safetyK, "warnings", warnings)
	} else if cautionChanged {
		slog.Info("mpc: forecast caution back on", "decision_id", plan.DecisionID)
	}
	if captured.Record != nil {
		captured.Record(withSelectedPV(baseForecastSlots, selectedPV), fallbackSlots, recoveredLoads(pointInputs, baseForecastSlots), plan.DecisionID, replanAtMs)
	}
	// Horizon statistics — surfaced in logs so operators can
	// reconstruct "what did the DP know?" without pulling the full
	// Diagnostic JSON: the mean price level, how far the published
	// prices reach, and the capacity envelope.
	var sumPrice float64
	for i := range slots {
		sumPrice += slots[i].PriceOre
	}
	var meanPrice float64
	var pricesUntil time.Time
	if n := len(slots); n > 0 {
		meanPrice = sumPrice / float64(n)
		last := slots[n-1]
		pricesUntil = time.UnixMilli(last.StartMs + int64(last.LenMin)*60*1000)
	}
	slog.Info("mpc: replanned",
		"decision_id", plan.DecisionID,
		"slots", len(slots),
		"soc_start", p.InitialSoC,
		"cost_ore", plan.TotalCostOre,
		"reason", reason,
		"mean_price_ore", meanPrice,
		"prices_until", pricesUntil,
		"terminal_soc_price_ore", p.TerminalSoCPrice,
		"capacity_wh", p.CapacityWh,
		"max_charge_w", p.MaxChargeW,
		"max_discharge_w", p.MaxDischargeW)

	// Persist a diagnostic snapshot so operators can time-travel to
	// this replan later. Best-effort: errors log and continue so a
	// flaky disk never blocks planning.
	//
	// Build from the local plan/slots/p accepted by the generation check,
	// not from s.last via Diagnose(). This keeps each persisted plan paired
	// with the params and reason from the same request. Once accepted, every
	// active plan gets a historical diagnostic even if another request starts
	// before this disk write completes. A never-active plan does not reach this
	// hook, and the service mutex is not held across disk I/O.
	if saveDiag != nil {
		if d := buildDiagnostic(&plan, slots, p, s.Zone, replanAtMs, reason); d != nil {
			if err := saveDiag(d, reason); err != nil {
				slog.Warn("mpc: persist diagnostic failed", "err", err)
			}
		}
	}
	// The plan is published and persisted before the challenger starts, so the
	// shadow can only ever add a measurement to it. `plan` is copied by value
	// and its actions are read-only from here on.
	if downsidePrimary && !plan.Solver.Fallback {
		s.startCoreDPShadow(plan, slots, p, reason, replanAtMs)
	}
	s.startReserveCost(plan, slots, p)
	return &plan
}

// msSince reports elapsed milliseconds with sub-millisecond resolution — a DP
// solve on a small grid finishes in a fraction of a millisecond and must not
// report as zero.
func msSince(start time.Time) float64 {
	return float64(time.Since(start).Microseconds()) / 1000.0
}

// coreSolverInfo labels a plan the in-process Go DP produced. The grid travels
// with it because the discretization is what bounds the DP's distance from a
// continuous optimum: at 201×401 the terminal-corrected replay bench put it
// within 12.7 öre per plan of the external MILP across 12 site snapshots.
func coreSolverInfo(p Params, solveMs float64) *SolverInfo {
	return &SolverInfo{
		Engine: "core", Backend: "dp", Status: "optimal",
		Formulation:  "discrete-dp",
		SoCLevels:    p.SoCLevels,
		ActionLevels: p.ActionLevels,
		SolveMs:      solveMs,
	}
}

// nextDecisionIDLocked returns an opaque ID for a plan that has passed the
// latest-generation publish gate. Callers hold s.mu so tests can replace the
// factory without adding another lock to the replan hot path.
func (s *Service) nextDecisionIDLocked() string {
	if s.decisionIDFactory != nil {
		if id := s.decisionIDFactory(); id != "" {
			return id
		}
	}
	return uuid.NewString()
}

func compareDPShadow(active, shadow Plan) *ShadowPlan {
	n := min(len(active.Actions), len(shadow.Actions))
	out := &ShadowPlan{ComparedSlots: n}
	if n == 0 {
		return out
	}
	first := shadow.Actions[0]
	out.FirstAction = &first
	for i := 0; i < n; i++ {
		delta := math.Abs(active.Actions[i].BatteryW - shadow.Actions[i].BatteryW)
		out.MeanAbsBatteryDeltaW += delta
		out.MaxAbsBatteryDeltaW = math.Max(out.MaxAbsBatteryDeltaW, delta)
		if shadowDirection(active.Actions[i].BatteryW) != shadowDirection(shadow.Actions[i].BatteryW) {
			out.DirectionDisagreements++
		}
	}
	out.MeanAbsBatteryDeltaW /= float64(n)
	return out
}

func shadowDirection(powerW float64) int {
	if powerW > IdleGateThresholdW {
		return 1
	}
	if powerW < -IdleGateThresholdW {
		return -1
	}
	return 0
}

// LastReplanInfo returns when the most recent replan ran and why.
// Exposed for the UI so operators see "reactive-pv 12s ago" vs
// "scheduled 11m ago" and understand why the plan changed.
func (s *Service) LastReplanInfo() (time.Time, string) {
	if s == nil {
		return time.Time{}, ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastReplanAt, s.lastReason
}

// buildSlots joins price rows with forecast rows by start time. Prices drive
// slot count + duration; forecast PV is interpolated forward (last valid
// value carries) because forecast is usually hourly while prices are 15-min.
//
// If `pv` is non-nil, the planner uses the learned twin's prediction
// (fed with the forecast's cloud cover) instead of the naive pv_w_estimated
// that the forecast service stored at fetch time. This lets the model
// learn system-specific orientation/shading/soiling and drive planning
// off the better signal without re-fetching weather.
func buildSlots(prices []state.PricePoint, forecasts []state.ForecastPoint, baseLoad float64, nowMs int64, pv PVPredictor, pvCorrect PVResidualCorrector, load LoadPredictor, weights ...func(time.Time) float64) []Slot {
	out := make([]Slot, 0, len(prices))
	now := time.UnixMilli(nowMs).UTC()
	for _, pr := range prices {
		slotLen := pr.SlotLenMin
		if slotLen <= 0 {
			slotLen = 60
		}
		slotEnd := pr.SlotTsMs + int64(slotLen)*60*1000
		if slotEnd <= nowMs {
			continue // past slot
		}
		slotT := time.UnixMilli(pr.SlotTsMs).UTC()
		// Slot midpoint feeds the residual ramp-off: dt measured from
		// the middle of the slot is a better proxy for the average
		// correction applied across the slot than dt-from-start (which
		// under-counts the slot's slice of the 30-min full-on plateau).
		slotMidMs := pr.SlotTsMs + int64(slotLen)*30*1000 // start + half-slot in ms
		slotMidT := time.UnixMilli(slotMidMs).UTC()
		var pvW float64
		forecastPVW, forecastInput := lookupPVInput(forecasts, pr.SlotTsMs)
		var weatherInput *state.ForecastPoint
		if pv != nil {
			cloud, cloudInput := lookupCloudInput(forecasts, pr.SlotTsMs)
			weatherInput = cloudInput
			if forecastInput == nil && cloudInput == nil {
				// A learned model may refine a covered weather row. It cannot
				// turn a missing provider interval into valid forecast PV.
				pvW = 0
			} else {
				radiationBacked := lookupHasRadiation(forecasts, pr.SlotTsMs)
				base := pv(slotT, cloud)
				if pvCorrect != nil {
					// Correction returns generation-positive W (same as `base`).
					// Floor the corrected base at 0 — a residual large enough
					// to push it negative is a sign-flip, not a plausible PV
					// prediction.
					corrected := base + pvCorrect(now, slotMidT, base)
					if corrected < 0 {
						corrected = 0
					}
					base = corrected
				}
				weight := PlannerRadiationWeight
				if len(weights) > 0 && weights[0] != nil {
					weight = weights[0](slotT)
				}
				pvW = selectPlannerPVWithWeight(forecastPVW, base, radiationBacked, weight)
			}
		} else {
			weatherInput = forecastInput
			pvW = forecastPVW
		}
		loadW := baseLoad
		if load != nil {
			loadW = load(slotT)
		}
		slot := Slot{
			StartMs:                 pr.SlotTsMs,
			LenMin:                  slotLen,
			PriceOre:                pr.TotalOreKwh,
			SpotOre:                 pr.SpotOreKwh,
			PVW:                     -math.Abs(pvW),
			LoadW:                   loadW,
			InputProvenanceSchema:   inputProvenanceSchemaVersion,
			PriceInputSource:        pr.Source,
			PriceInputAvailableAtMs: pr.FetchedAtMs,
		}
		if weatherInput != nil {
			slot.WeatherRowSource = weatherInput.Source
			slot.WeatherRowAvailableAtMs = weatherInput.FetchedAtMs
		}
		out = append(out, slot)
	}
	return out
}

// applyPVDownsidePerSlot is the proportional form: each slot loses k·σ_rel of
// its OWN expected generation rather than one flat watt figure repeated across
// the horizon. The flat form erased the morning and evening shoulders outright
// and hedged a possibly-clear tomorrow with today's cloudy-sky σ; on real
// snapshots that cost 25-65 SEK per 48 h plan.
//
// sigmaRel ≤ 0 means the twin has not learned its relative error yet (or the
// value is not finite) — fall back to the flat haircut so a fresh site is
// never less hedged than before.
func applyPVDownsidePerSlot(slots []Slot, k, sigmaRel, sigmaAbsW float64) {
	if !(sigmaRel > 0) {
		applyPVDownside(slots, k, sigmaAbsW)
		return
	}
	if k <= 0 {
		return
	}
	for i := range slots {
		gen := -slots[i].PVW // PVW is site-signed (≤ 0); -PVW is generation
		if gen <= 0 {
			continue // night: nothing to shave, and never add generation
		}
		gen -= k * sigmaRel * gen
		if gen < 0 {
			gen = 0 // k·σ_rel may exceed 1; negative generation is not physical
		}
		slots[i].PVW = -gen
	}
}

// applyPVDownside is the flat fallback: it reduces every slot's planned PV
// generation by the same k·σ (the recent PV forecast error std, in W),
// flooring at zero. Planning the DP against a downside is the Alt-2 safety
// mechanism — the optimizer won't run the battery down betting on PV that may
// not arrive, so a reserve emerges from the forecast uncertainty itself rather
// than from a flat SoC %. k=0 or σ=0 → raw forecast (no hedge, e.g. operators
// who want "use the battery you have"). Night slots (PVW=0) are unaffected —
// the haircut only ever shaves real generation. Prefer applyPVDownsidePerSlot;
// this form only runs where the twin has no relative error yet.
func applyPVDownside(slots []Slot, k, sigmaW float64) {
	if k <= 0 || sigmaW <= 0 {
		return
	}
	haircut := k * sigmaW
	for i := range slots {
		gen := -slots[i].PVW - haircut // PVW is site-signed (≤ 0); -PVW is generation
		if gen < 0 {
			gen = 0
		}
		slots[i].PVW = -gen
	}
}

const (
	// When the learned PV twin collapses to (near) zero while the weather
	// forecast still expects material daylight output, the planner
	// degenerates into "import full load, battery idle". Fall back to the
	// stored forecast in that quantifiable failure mode instead of trusting
	// a near-zero model output.
	plannerMinForecastPVFallbackW = 200.0
	plannerMaxCollapsedPVW        = 50.0
	plannerMaxCollapsedPVFrac     = 0.10
)

// selfConsumptionTerminalPrice is the per-kWh öre value of leftover SoC at
// the end of the horizon, for self-consumption mode. Returns the mean
// retail-import price across the horizon — matching the mpc/CLAUDE.md
// design intent: "every kWh kept in the battery at horizon end is worth
// what it would have cost to import during a typical hour".
//
// The prior implementation returned mean(import) − mean(export) — the
// arbitrage spread. That understates self-consumption value by ~2× on
// realistic SE retail tariffs (210 öre/kWh import, 100 öre/kWh export;
// spread = 110 öre, mean import = 210 öre). On 2026-05-25 the
// understatement let the DP pick "idle — export PV surplus" over
// "charge from PV" by a 1-öre margin in a slot where SoC was 7.5 %
// (below operator floor) and 4 kW of PV surplus was available.
//
// Grid-charging is not encouraged by the larger terminal credit
// because mpc.go's strict self-consumption bias (line 583) triples the
// cost of HOUSE-driven grid import — including the implicit import
// required to grid-charge. PV-fed charging stays free and dominates.
//
// bonus/fee are accepted for signature compatibility with the arbitrage
// path; they don't enter the self-consumption value because the
// operator never sells stored energy in this mode.
func selfConsumptionTerminalPrice(prices []state.PricePoint, bonus, fee float64) float64 {
	_ = bonus
	_ = fee
	if len(prices) == 0 {
		return 0
	}
	var importSum float64
	for _, pr := range prices {
		importSum += pr.TotalOreKwh
	}
	return importSum / float64(len(prices))
}

// upperHalfMeanPrice returns the arithmetic mean of the upper half of
// retail prices over the horizon — proxy for "this kWh of stored SoC
// will be discharged when prices are at or above median". Used as the
// arbitrage-mode terminal credit; biases the DP toward retaining SoC
// for the more expensive hours instead of dumping it at the mean.
//
// Falls back to the plain mean for tiny horizons (≤ 4 slots) where
// "upper half" loses statistical meaning. Returns 0 on empty input.
func upperHalfMeanPrice(prices []state.PricePoint) float64 {
	if len(prices) == 0 {
		return 0
	}
	if len(prices) <= 4 {
		var sum float64
		for _, pr := range prices {
			sum += pr.TotalOreKwh
		}
		return sum / float64(len(prices))
	}
	// Sort a copy ascending — caller's slice is shared with other
	// price-using paths (cost calc, export math) and must not mutate.
	vals := make([]float64, len(prices))
	for i, pr := range prices {
		vals[i] = pr.TotalOreKwh
	}
	sort.Float64s(vals)
	half := vals[len(vals)/2:]
	var sum float64
	for _, v := range half {
		sum += v
	}
	return sum / float64(len(half))
}

// PlannerRadiationWeight is how much the RLS twin's prediction
// contributes when the forecast is backed by a measured-radiation
// (or direct-PV) signal. The rest comes from the forecast itself.
//
// The twin's job in that regime is per-site calibration: orientation,
// soiling, inverter derate — a multiplicative correction on top of an
// already physically-grounded prediction. Letting it contribute more
// than ~30 % re-introduces the very brittleness we switched off
// cloud-only forecasts to escape (an under-trained twin can produce
// wild predictions from the time-of-day features alone when fed
// non-representative training data).
const PlannerRadiationWeight = 0.3

func selectPlannerPVWithWeight(forecastPVW, predictedPVW float64, radiationBacked bool, weight float64) float64 {
	if math.IsNaN(forecastPVW) || math.IsInf(forecastPVW, 0) || forecastPVW < 0 {
		forecastPVW = 0
	}
	if math.IsNaN(predictedPVW) || math.IsInf(predictedPVW, 0) || predictedPVW < 0 {
		return forecastPVW
	}
	if radiationBacked {
		if forecastPVW == 0 {
			return 0
		}
		if math.IsNaN(weight) || math.IsInf(weight, 0) {
			weight = 0
		}
		weight = math.Max(0, math.Min(1, weight))
		return (1-weight)*forecastPVW + weight*predictedPVW
	}
	if forecastPVW < plannerMinForecastPVFallbackW {
		return predictedPVW
	}
	// Fade a collapsed cloud-only model into the provider continuously.
	ceiling := math.Max(plannerMaxCollapsedPVW, forecastPVW*plannerMaxCollapsedPVFrac)
	trust := math.Min(1, predictedPVW/ceiling)
	return (1-trust)*forecastPVW + trust*predictedPVW
}

// lookupHasRadiation reports whether the forecast row covering `ts` has
// a measured-radiation or direct-PV signal from the provider (as
// opposed to a cloud-derated naive estimate). Used by the planner to
// decide how much to trust the forecast vs the RLS twin. Anchors on
// the same slot-boundary rules as lookupPVInput.
func lookupHasRadiation(forecasts []state.ForecastPoint, ts int64) bool {
	for _, f := range forecasts {
		slotLen := f.SlotLenMin
		if slotLen <= 0 {
			slotLen = 60
		}
		end := f.SlotTsMs + int64(slotLen)*60*1000
		if ts >= f.SlotTsMs && ts < end {
			return f.PVWEstimated != nil && (f.SolarWm2 != nil || f.Source == "forecast_solar")
		}
	}
	return false
}

// lookupCloud returns the cloud cover (%) for the forecast row covering
// `ts`. 50% is the neutral prior if no forecast covers the interval.
func lookupCloud(forecasts []state.ForecastPoint, ts int64) float64 {
	cloud, _ := lookupCloudInput(forecasts, ts)
	return cloud
}

// lookupCloudInput returns the cloud value and the cached row consulted for
// that value. A row with no cloud value still counts as consulted and yields
// the neutral 50% prior; this prevents a later row from being mislabeled as
// the slot's weather input.
func lookupCloudInput(forecasts []state.ForecastPoint, ts int64) (float64, *state.ForecastPoint) {
	if len(forecasts) == 0 {
		return 50, nil
	}
	for i := range forecasts {
		f := &forecasts[i]
		slotLen := f.SlotLenMin
		if slotLen <= 0 {
			slotLen = 60
		}
		end := f.SlotTsMs + int64(slotLen)*60*1000
		if ts >= f.SlotTsMs && ts < end {
			if f.CloudCoverPct != nil {
				return *f.CloudCoverPct, f
			}
			return 50, f
		}
		if ts < f.SlotTsMs {
			return 50, nil
		}
	}
	return 50, nil
}

// lookupPVInput finds the forecast row whose slot covers ts and returns its PV
// estimate (W, non-negative) and that row. It returns 0 and no row when no
// forecast or estimate covers ts. It strictly respects slot boundaries and does
// not carry PV backward before the first row or forward after the last row,
// because doing so would project stale PV into nighttime or far-future slots
// the forecast did not cover.
func lookupPVInput(forecasts []state.ForecastPoint, ts int64) (float64, *state.ForecastPoint) {
	if len(forecasts) == 0 {
		return 0, nil
	}
	// Binary-search would be faster, but len is typically ≤ 49 (met.no).
	for i := range forecasts {
		f := &forecasts[i]
		slotLen := f.SlotLenMin
		if slotLen <= 0 {
			slotLen = 60
		}
		end := f.SlotTsMs + int64(slotLen)*60*1000
		if ts >= f.SlotTsMs && ts < end {
			if f.PVWEstimated != nil {
				return *f.PVWEstimated, f
			}
			return 0, f
		}
		if ts < f.SlotTsMs {
			return 0, nil
		}
	}
	// After last row — return 0 (no forecast coverage).
	return 0, nil
}

// currentSoC averages fresh online battery SoC (0–1). A caller without a
// telemetry source can plan from its supplied state. A live store must not
// turn missing measurements into that configured initial state.
func currentSoC(t *telemetry.Store, fallback float64) (float64, bool) {
	if t == nil {
		return fallback, true
	}
	bats := t.ReadingsByType(telemetry.DerBattery)
	var sum float64
	var n int
	for _, b := range bats {
		h := t.DriverHealth(b.Driver)
		if (h == nil || h.CanControl()) && freshBatterySoC(b) {
			sum += *b.SoC
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

func freshBatterySoC(r *telemetry.DerReading) bool {
	if r == nil || r.SoC == nil || !finite(*r.SoC) || *r.SoC < 0 || *r.SoC > 1 || r.SoCUpdatedAt.IsZero() {
		return false
	}
	age := time.Since(r.SoCUpdatedAt)
	return age >= 0 && age <= telemetry.BatterySoCMaxAge
}

// onlineFleetParams takes fuseMaxW from the replan's copy, so the battery
// clamp and the slot grid limits of one plan use the same fuse.
func (s *Service) onlineFleetParams(p Params, fleet []BatteryFleetMember, fuseMaxW float64) (Params, bool) {
	if s == nil || s.Tele == nil {
		return p, false
	}
	var totalCap, sumSoCWh, maxCharge, maxDischarge float64
	storages := make([]StorageAssetSpec, 0, len(fleet))
	for _, b := range fleet {
		if b.Driver == "" || b.CapacityWh <= 0 {
			continue
		}
		h := s.Tele.DriverHealth(b.Driver)
		if h == nil || !h.CanControl() {
			continue
		}
		r := s.Tele.Get(b.Driver, telemetry.DerBattery)
		if !freshBatterySoC(r) {
			continue
		}
		totalCap += b.CapacityWh
		initialEnergyWh := *r.SoC * b.CapacityWh
		sumSoCWh += initialEnergyWh
		maxCharge += b.MaxChargeW
		maxDischarge += b.MaxDischargeW
		var learned LearnedLimits
		if s.LearnedBatteryLimits != nil {
			tempC, voltageV := batteryPackNow(r.Data)
			learned = learnedLimits(s.LearnedBatteryLimits(b.Driver, tempC), voltageV)
		}
		storages = append(storages, StorageAssetSpec{
			ID:                  b.Driver,
			CapacityWh:          b.CapacityWh,
			InitialEnergyWh:     initialEnergyWh,
			MinEnergyWh:         b.CapacityWh * p.SoCMin,
			MaxEnergyWh:         b.CapacityWh * p.SoCMax,
			MaxChargeW:          b.MaxChargeW,
			MaxDischargeW:       b.MaxDischargeW,
			ChargeEfficiency:    p.ChargeEfficiency,
			DischargeEfficiency: p.DischargeEfficiency,
			Learned:             learned,
		})
	}
	if totalCap <= 0 {
		return p, false
	}
	p.CapacityWh = totalCap
	p.InitialSoC = sumSoCWh / totalCap
	p.MaxChargeW = maxCharge
	p.MaxDischargeW = maxDischarge
	if fuseMaxW > 0 {
		if p.MaxChargeW > fuseMaxW {
			p.MaxChargeW = fuseMaxW
		}
		if p.MaxDischargeW > fuseMaxW {
			p.MaxDischargeW = fuseMaxW
		}
	}
	// Preserve the existing aggregate fleet clamp inside the per-asset model.
	// Scaling retains each device's configured share while guaranteeing that
	// the optimizer cannot produce a candidate the aggregate validator rejects.
	chargeScale, dischargeScale := 1.0, 1.0
	if maxCharge > 0 && p.MaxChargeW < maxCharge {
		chargeScale = p.MaxChargeW / maxCharge
	}
	if maxDischarge > 0 && p.MaxDischargeW < maxDischarge {
		dischargeScale = p.MaxDischargeW / maxDischarge
	}
	for i := range storages {
		storages[i].MaxChargeW *= chargeScale
		storages[i].MaxDischargeW *= dischargeScale
	}
	p.Storages = storages
	return withDeviceSoCCeilings(withDeviceSoCFloors(p, s.Tele), s.Tele), true
}
