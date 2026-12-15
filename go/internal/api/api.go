// Package api is the HTTP surface for FTW: control endpoints,
// telemetry queries, config get/set, battery-model introspection, self-tune
// orchestration, static file serving for the web UI.
//
// All responses are JSON (or raw file content for /static). All mutation
// endpoints accept JSON bodies. No WebSockets yet — clients poll.
package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	// appproto for one constant: the name of the command that changes the
	// site mode, so Via can tell the app what to send instead of
	// POST /api/mode. The dependency runs this way only — appproto reaches
	// this package through an interface and must never import it.
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/cars"
	"github.com/srcfl/ftw/go/internal/communitycase"
	"github.com/srcfl/ftw/go/internal/components"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/configreload"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/coverage"
	"github.com/srcfl/ftw/go/internal/diskcheck"
	"github.com/srcfl/ftw/go/internal/drivercontrol"
	"github.com/srcfl/ftw/go/internal/driverrepo"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/energyreport"
	"github.com/srcfl/ftw/go/internal/evcloud"
	"github.com/srcfl/ftw/go/internal/events"
	"github.com/srcfl/ftw/go/internal/fleetping"
	"github.com/srcfl/ftw/go/internal/forecast"
	"github.com/srcfl/ftw/go/internal/gridstate"
	"github.com/srcfl/ftw/go/internal/ha"
	"github.com/srcfl/ftw/go/internal/heatrun"
	"github.com/srcfl/ftw/go/internal/loadmodel"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/localzone"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/notifications"
	"github.com/srcfl/ftw/go/internal/ocpp"
	"github.com/srcfl/ftw/go/internal/onboarding"
	"github.com/srcfl/ftw/go/internal/prices"
	"github.com/srcfl/ftw/go/internal/pvmodel"
	"github.com/srcfl/ftw/go/internal/research"
	"github.com/srcfl/ftw/go/internal/scanner"
	"github.com/srcfl/ftw/go/internal/selftune"
	"github.com/srcfl/ftw/go/internal/selfupdate"
	"github.com/srcfl/ftw/go/internal/standby"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
	"github.com/srcfl/ftw/go/internal/units"
	v2xpolicy "github.com/srcfl/ftw/go/internal/v2x"
	"github.com/srcfl/ftw/go/protocol"
)

const (
	// evPasswordKey is the state.db key for the EV charger password
	// (stored outside config.yaml for security).
	evPasswordKey = "ev_charger_password"
	// maskedPlaceholder is sent to the UI to indicate a password is set
	// without revealing the actual value.
	maskedPlaceholder = "••••••••"
)

// Deps is the full set of runtime dependencies the API handlers need.
// One instance is shared across all handlers; mutations use the contained
// mutexes from each package.
type Deps struct {
	HistoryMeasurementSources func() telemetry.ForecastOptions
	// SiteMeasurementSources reuses the configured physical-flow inventory.
	// These are source declarations, never forecast values or derived load.
	SiteMeasurementSources func() telemetry.ForecastOptions

	// MutationPolicy protects every state-changing route at the shared
	// Handler boundary. Production requires tokens for non-local hostnames;
	// the zero value retains local/test embedding compatibility.
	MutationPolicy MutationPolicy
	Tel            *telemetry.Store
	// LogRing is the in-memory log buffer wired in main.go. Nil makes
	// /api/drivers/{name}/logs and /api/support/dump return 503.
	LogRing             *telemetry.LogRing
	Ctrl                *control.State
	CtrlMu              *sync.Mutex
	State               *state.Store
	CapMu               *sync.RWMutex
	Capacities          map[string]float64 // driver → battery_capacity_wh (controllable pool)
	TelemetryCapacities map[string]float64 // all site batteries incl. observe_only (SoC weighting)

	// BatteryIdentity resolves the live driver to its current hardware.
	BatteryIdentity func(driver string) (deviceID string, ok bool)

	// AppEnroll mints pairing codes for the FTW app. Nil when app_link is off,
	// which the pairing routes report rather than hiding.
	AppEnroll AppEnroller

	// Agents is the box page's view of agent grants (docs/agents.md). Nil
	// when the app link is off; the routes then answer 503.
	Agents AgentAdmin

	// Claim is the box's claim code (ADR 0014), for its welcome page and
	// Settings → Access. Nil before the box has one; the routes then
	// answer 404, as on a box that runs no such build.
	Claim ClaimAdmin

	// FleetPing is the once-a-day anonymous count. Held so Settings can render
	// the exact payload the sender would post, rather than a second rendering
	// that could quietly disagree with it. Nil in tests and minimal
	// embeddings; GET /api/fleet-ping then says so.
	FleetPing *fleetping.Pinger

	// DriverUsage says how many boxes run each driver version, for the lists
	// of drivers. Nil leaves the numbers off.
	DriverUsage *fleetping.Usage

	// EnergyReport is the anonymous daily energy report, held for the same
	// reason: Settings shows the report it would send. Nil leaves it out.
	EnergyReport *energyreport.Sender
	// Research is the owner's research-sharing choice and its uploads. Nil
	// in tests and when the state store is missing.
	Research *research.Sharer

	// Cloud is the box's FTW Cloud grant and uplink. Nil in tests and
	// minimal embeddings; the /api/cloud routes then say it is unavailable.
	Cloud CloudGrant

	CfgMu                *sync.RWMutex
	Cfg                  *config.Config
	ConfigPath           string
	DriverDir            string // where to scan for Lua drivers (default: <config-dir>/drivers)
	UserDriverDir        string // persistent user-drivers overlay; searched before DriverDir
	Models               map[string]*battery.Model
	ModelsMu             *sync.Mutex
	ModelWrites          *state.ControlWrites
	SelfTune             *selftune.Coordinator
	DtS                  float64                                   // control interval seconds (for model τ / age displays)
	SaveConfig           func(path string, c *config.Config) error // injection for testability
	SaveConfigWithValues func(path string, c *config.Config, values map[string]string, reviewedJSON []byte, beforeSave func() error) error
	// ConfigApplier is main.go's config-applied callback — the same
	// closure the configreload watcher runs (registry reload with SoC
	// bounds, capacities, inverter groups, fuse and mpc/loadmodel
	// site-meter sync). Injected so POST /api/config applies a saved
	// config exactly like a file edit would. Nil (tests, minimal
	// embeddings) still applies control-level fields via
	// configreload.Apply; only the callback's extras are skipped.
	ConfigApplier configreload.Applier
	WebDir        string // static assets root (default "web")
	ColdDir       string // cold-storage root for parquet rolloff; empty disables cold fallback
	DataDir       string // complete persistent-data root used by portable backups
	StatePath     string // absolute primary SQLite path used by portable backups
	BackupDir     string // full .ftwbak output; may be an externally mounted path
	// BackupEveryDays is how often Core makes a backup by itself while
	// BackupDir is on another disk; 0 is never.
	BackupEveryDays int
	// AnotherDisk replaces diskcheck.OnAnotherDisk in tests.
	AnotherDisk       func(dir, other string) (bool, error)
	DataMaintenanceMu *sync.Mutex // excludes Parquet rolloff/pruning while a full backup is captured
	// SnapshotDir holds the rollback points the older Docker line saved
	// before each update. Native Core only lists and deletes them. main.go
	// passes an absolute path; empty disables both.
	SnapshotDir string

	// Optional: spot prices + weather forecast services. Nil if disabled.
	Prices   *prices.Service
	Forecast *forecast.Service

	// Optional: MPC planner. Nil if disabled or a buildMPC gate skipped it.
	MPC *mpc.Service

	// PlannerPrefs is the live household planner object (forecast trust +
	// battery export). Nil treats GET as balanced + unknown.
	PlannerPrefs *config.PlannerPrefs

	// Optional: PV digital-twin self-learner.
	PVModel *pvmodel.Service

	// Optional: load digital-twin self-learner.
	LoadModel *loadmodel.Service
	// Optional: shadow thermal twins of declared room sensors.
	ThermalTwin *thermaltwin.Service
	// HeatPlan is the heat zones' plan; nil when Core runs none.
	HeatPlan *heatrun.Service
	// ControlHolds, when set, is shared with Core's heat control so planned
	// values and an operator's hold go through one lock. Nil gives the API
	// holds of its own.
	ControlHolds     *drivercontrol.Holds
	ForecastLearning ForecastLearning

	// Optional: EV loadpoint state consumed by the API and MPC.
	Loadpoints *loadpoint.Manager

	// Cars are the owners' cars apart from the chargers (docs/cars.md).
	// Nil on a box without them: the charger routes then show no car.
	Cars CarViews

	// LoadpointCtrl is the dispatch controller. The diagnostics
	// endpoint POST /api/loadpoints/{id}/manual_hold uses it to
	// install a temporary override that bypasses the MPC budget
	// path until expiry. Nil disables the endpoint.
	LoadpointCtrl *loadpoint.Controller

	// OCPPChargers snapshots the OCPP central system's charger map for
	// GET /api/ocpp/chargers. Nil when the OCPP server is disabled or
	// failed to start; the endpoint then reports an empty list.
	OCPPChargers func() map[string]ocpp.ChargerView

	// EVSend delivers a command to an EV charger by name, routing an OCPP
	// charge point past the driver registry it is not in. Nil falls back to
	// Registry.Send, which is correct for a build with no OCPP server and
	// wrong for one with a charger that has no driver — the dashboard's
	// Pause / Resume / Force start would find no such driver and fail.
	EVSend func(ctx context.Context, name string, payload []byte) error

	// GridState is the site's grid state the control tick observes from the
	// inverters (package gridstate). Nil reports unknown.
	GridState *gridstate.Tracker
	// OffGridHeld reports the off-grid actuation latch. True means FTW
	// sends no device writes but the chargers' 0 W hold and a charge the
	// operator forced, including through config reload and an unknown grid
	// reading. Nil means the latch is not wired.
	OffGridHeld func() bool
	// OffGridForce holds the one-off forced charges (force_off_grid on the
	// EV and V2X commands). Production wires the driver registry. Nil
	// refuses every force.
	OffGridForce OffGridForcer

	// SiteDispatchBlocked evaluates the control tick's pre-dispatch
	// freshness gate now and returns why physical dispatch is inhibited, or
	// "" when it is allowed. Operator setpoints that bypass the tick (the
	// manual V2X command) check it. Nil refuses those setpoints.
	SiteDispatchBlocked func() string
	// SetupControlReady checks live measurement and identity against the
	// exact draft before its first transition from measurement to control.
	SetupControlReady           func(*config.Config) error
	SetupMeterIdentity          func(string) (string, bool)
	SetupRuntimeMeasurementOnly func() bool

	// Optional: returns the running HA MQTT bridge, or nil when HA is
	// disabled or not connected yet. Nil func means HA is not wired.
	HA func() *ha.Bridge
	// Optional: the broker, as host:port, that the HA bridge uses for these
	// saved settings, which in the Home Assistant app may be Home
	// Assistant's own. "" while none is known. Nil means the saved broker.
	HABroker func(saved *config.HomeAssistant) string

	// Driver registry — used by lifecycle endpoints (restart/disable/enable)
	// and EV command dispatch. Nil disables those endpoints (returns 503).
	Registry *drivers.Registry
	// DriverRepository manages signed, content-addressed Lua artifacts. Nil
	// keeps bundled/local-only operation and returns 503 from repository APIs.
	DriverRepository *driverrepo.Manager
	// Factories mirrored from the runtime registry so /api/drivers/test can
	// run a short-lived probe without persisting config.
	DriverMQTTFactory   func(name string, c *config.MQTTConfig) (drivers.MQTTCap, error)
	DriverModbusFactory func(name string, c *config.ModbusConfig) (drivers.ModbusCap, error)
	DriverARPLookup     func(host string) (mac string, ok bool)

	// The separate community outbox keeps confirmed fixes and reports outside state.db.
	CommunityCases   *communitycase.Box
	CommunityRuntime string

	// Optional: background version check and native update. Nil disables
	// every /api/version/* endpoint (returns 503).
	SelfUpdate *selfupdate.Checker

	// Events is the shared pub/sub bus. Nil is a safe no-op for
	// handlers that publish (e.g. /api/notifications/test).
	Events *events.Bus

	// Optional: outbound push-notification service. Nil disables
	// /api/notifications/* endpoints.
	Notifications *notifications.Service
	// DiskCheck returns the last check of the disk FTW runs from. Nil
	// leaves it out of /api/health.
	DiskCheck func() diskcheck.Report
	// StandbyStatus returns the passive-standby failover state when this box
	// is configured as a standby node. Nil leaves it out of /api/health.
	StandbyStatus func() standby.Status
	// StandbyTakeover and StandbyRelease confirm or release manual failover.
	StandbyTakeover func() (standby.Status, error)
	StandbyRelease  func() (standby.Status, error)

	// Optional: the web-push provider. Nil disables GET
	// /api/notifications/vapid — the subscription routes need only State.
	WebPush *notifications.WebPush

	// PushResync sends FTW Cloud a new roster after a subscription change,
	// so the pre-encrypted rows it holds track what is stored here. Nil
	// when the link is off; the routes work without it.
	PushResync func()

	// Restart triggers a graceful process restart from POST /api/restart.
	// Implementations:
	//   - Home Assistant add-on: signal main() to shut down cleanly, then
	//     re-exec the binary in-process. Supervisor does not restart a
	//     stopped app unless Watchdog is on, so exiting would leave the
	//     app stopped.
	//   - dev / systemd: signal main() to return with a non-zero exit
	//     code; docker (unless-stopped) and systemd (on-failure) bring
	//     the binary back up.
	// nil disables /api/restart (returns 503).
	Restart func(ctx context.Context) error

	// Bundle describes single-image packaging (e.g. the Home Assistant
	// add-on) whose host platform owns update and rollback. Nil means a
	// native install; /api/components then reports each component
	// separately.
	Bundle *components.Bundle

	Version string
}

// Server wraps the http.ServeMux and adds shared middleware (logging,
// no-cache headers on static assets).
type Server struct {
	configWriteMu        sync.Mutex // Covers persistence and apply for every config writer.
	limitsMu             sync.Mutex // Covers persistence and apply of the site limits.
	deps                 *Deps
	mux                  *http.ServeMux
	setup                *onboarding.Service
	setupRestartRevision int64 // Protected by configWriteMu; a lost reply must not queue another restart.

	planNowState planNowTracker

	// dailyCache memoizes per-local-day energy totals keyed by "YYYY-MM-DD".
	// Past days are immutable once the day ends, so we only ever recompute
	// today. Lives for process lifetime; /api/energy/daily?days=31 drops from
	// ~30 SQL round-trips with ~500k rows shipped to Go to at most one.
	dailyCacheMu sync.Mutex
	dailyCache   map[string]state.DayEnergy
	// dailyCoverage keeps each closed day's recorded time beside it, by the
	// same key, so a month asked again reads no history rows at all.
	dailyCoverage map[string]int64

	// savingsCache mirrors dailyCache for /api/savings/daily. Same
	// immutable-past-day rationale. Lazily allocated on first request
	// because the savings endpoint is opt-in (no-op without a configured
	// price zone), so most boots never need the map.
	savingsCacheMu sync.Mutex
	savingsCache   map[string]daySavings

	// peaksCache keeps /api/energy/peaks for months that are over, by
	// month and the tariff's hour rule.
	peaksCacheMu sync.Mutex
	peaksCache   map[string]peaksMonth
	// peaksDays keeps each day of a month under way once it is over, so
	// the month reads only the days still open.
	peaksDays map[string]mpc.DayPeak

	// controlHolds serializes command dispatch, default dispatch, and hold
	// transitions per driver. Process-lifetime only; see drivercontrol.
	controlHolds *drivercontrol.Holds

	// beforeDriverControlSend is a package-test seam for reproducing a
	// lifecycle change between request validation and registry dispatch. It is
	// nil in production; SendWithGeneration still binds every real dispatch to
	// the selected running generation.
	beforeDriverControlSend func()

	versionUpdateMu sync.Mutex
	driverUpdateMu  sync.Mutex
	backupMu        sync.Mutex

	// Timers that put a driver back after an edit has been tried for its
	// window. The record on disk is what survives a restart; these only make
	// the revert prompt while the process lives.
	drafts          *driverDrafts
	driverLab       *driverLab
	communityDrafts *communityDrafts
	coreFix         coreFixState

	// marks is what a route says about itself beyond its method and path,
	// keyed by the mux pattern. Written once at registration and read-only
	// afterwards. See RouteMark.
	marks map[string]routeMark
}

// New creates a new API server.
func New(deps *Deps) *Server {
	restoreLANSessions(deps.State)
	if deps.Version == "" {
		deps.Version = "dev"
	}
	if deps.WebDir == "" {
		deps.WebDir = "web"
	}
	s := &Server{
		deps:            deps,
		mux:             http.NewServeMux(),
		dailyCache:      make(map[string]state.DayEnergy),
		drafts:          newDriverDrafts(),
		driverLab:       newDriverLab(),
		communityDrafts: &communityDrafts{items: make(map[string]communityDraft)},
		marks:           make(map[string]routeMark),
	}
	if deps.ControlHolds != nil {
		s.controlHolds = deps.ControlHolds
	} else {
		s.controlHolds = drivercontrol.New(s.controlRegistry)
	}
	s.setup = onboarding.NewWithSecrets(deps.State, s.preserveSetupSecrets, filepath.Dir(deps.ConfigPath))
	if deps.SaveConfigWithValues == nil && deps.State != nil {
		deps.SaveConfigWithValues = func(path string, cfg *config.Config, values map[string]string, reviewedJSON []byte, beforeSave func() error) error {
			return config.SaveStoredReviewedWithCheck(deps.State, path, cfg, values, reviewedJSON, beforeSave)
		}
	}
	if deps.Registry != nil {
		// Registry removal is the lifecycle boundary for a driver generation.
		// Clear the API hold before a replacement instance can be added.
		deps.Registry.SetLifecycleHook(s.controlHolds.Clear)
	}
	s.routes()
	// A draft's timer died with the previous process, so anything left behind
	// goes back now. What runs after a restart should be the driver that was
	// chosen, not a forgotten experiment.
	s.RevertDraftsOnStart()
	return s
}

// Handler returns the http.Handler suitable for http.ListenAndServe.
func (s *Server) Handler() http.Handler {
	return WithSecurityHeaders(Authenticate(s.signInDoor(s.mux), s.deps.MutationPolicy))
}

// ServeHTTP runs one request through the same handler the listener serves,
// trust boundary included.
//
// It exists so an in-process caller — the app session's passthrough — reaches
// the API by the same door as everything else. Reaching past it to the bare
// mux would be a second door with fewer checks on the same handlers.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Handler().ServeHTTP(w, r)
}

// Route says what a route costs before it runs.
//
// The tier is read off the route's own registration and nowhere else. The
// method is not consulted: a GET can hand out a password and a POST can drive
// a battery, and both did. See apiauth.Tier.
//
// A path with no tier — registered past handle(), or matched by nothing at
// all — comes back TierLocal, which the passthrough refuses. That is the
// wrong-safe direction: the cost of getting it wrong is a view the app cannot
// draw until somebody names the path, not a control a stranger can reach.
//
// The caller is the passthrough, which needs the answer before it runs
// anything. The LAN and public-host path does not consult it: Authenticate
// guards reads by protectedReadPath, and a test keeps every Local and
// Configure GET on that list.
func (s *Server) Route(r *http.Request) apiauth.RouteFacts {
	facts := apiauth.RouteFacts{Tier: apiauth.TierLocal}

	// The mux is asked which pattern matched rather than a second matcher
	// being written here. A route marked "actuate" that a hand-rolled matcher
	// failed to recognise would be an actuation the passthrough let through,
	// so the only acceptable matcher is the one that also picks the handler.
	if _, pattern := s.mux.Handler(r); pattern != "" {
		if mark, ok := s.marks[pattern]; ok {
			if mark.tier.Known() {
				facts.Tier = mark.tier
			}
			facts.CmdOp = mark.cmdOp
			facts.ReplacesAll = mark.replacesAll
			facts.NoStepUp = mark.noStepUp
			facts.Static = mark.static
		}
	}
	return facts
}

// routes is the whole route table, and every line names what its route costs.
//
// The tier is a fact about the HANDLER, never about the verb. Ask what the
// code on the other side does:
//
//	Read      answers a question, changes nothing, and hands back nothing that
//	          could be replayed as authority. A shared viewer may ask for it.
//	Configure changes a setting. Owner. A late execution is the same
//	          instruction, only later. Usually with a step-up; mark
//	          NoStepUp when login is already enough.
//	Actuate   moves energy, or takes control of what is moving it. Refused
//	          through the passthrough — the app sends a cmd, which carries an
//	          expiry the box revalidates. Add Via(op) to name that command.
//	Local     the session does not carry it at all: the answer holds a
//	          credential or a whole file, or doing it needs somebody standing
//	          at the box. Neither a role nor a ceremony changes that.
//
// The method used to decide this, and it was wrong twice in one review: a GET
// that hands out a CalDAV password, which is a write channel into dispatch,
// and a POST that drives every battery through ±3000 W for minutes. Both read
// as ordinary from their verb alone. Neither is.
//
// ReplacesAll is a separate mark rather than a tier: it says the body replaces
// a whole document instead of editing part of one. NoStepUp is the same kind
// of mark: owner is still required, the ceremony is not.
func (s *Server) routes() {
	// ---- JSON endpoints ----
	s.handle("GET  /api/health", Read, s.handleHealth)
	s.handle("POST /api/standby/takeover", Configure, s.handleStandbyTakeover)
	s.handle("POST /api/standby/release", Configure, s.handleStandbyRelease)
	s.handle("GET  /api/status", Read, s.handleStatus)
	s.handle("GET  /api/auth/status", Read, s.handleAuthStatus)
	s.handle("POST /api/auth/login", Configure, s.handleAuthLogin)
	s.handle("POST /api/auth/logout", Configure, s.handleAuthLogout)
	s.handle("POST /api/auth/password", Configure, s.handleAuthPassword, Access)
	s.handle("GET  /api/system/info", Read, s.handleSysInfo)
	s.handle("GET  /api/storage/inventory", Read, s.handleStorageInventory)
	s.handle("GET  /api/config", Local, s.handleGetConfig)
	s.handle("POST /api/config", Configure, s.handlePostConfig, ReplacesAll)
	s.handle("POST /api/drivers/verify_tesla", Configure, s.handleVerifyTesla)
	s.handle("GET /api/oauth/myuplink/start", Local, s.handleMyUplinkOAuthStart)
	s.handle("GET /api/oauth/myuplink/callback", Local, s.handleMyUplinkOAuthCallback)
	s.handle("POST /api/oauth/myuplink/exchange", Local, s.handleMyUplinkOAuthExchange)
	s.handle("GET  /api/mode", Read, s.handleGetMode)
	s.handle("GET  /api/app-link/status", Read, s.handleAppLinkStatus)
	s.handle("POST /api/app-link/pairing", Configure, s.handleAppLinkPairing)
	s.handle("GET  /api/app-link/devices", Read, s.handleAppLinkDevices)
	s.handle("DELETE /api/app-link/devices/{id}", Configure, s.handleAppLinkDeviceRevoke, Access)
	s.handle("PATCH  /api/app-link/devices/{id}", Configure, s.handleAppLinkDeviceRole, Access)
	s.handle("GET  /api/fleet-ping", Read, s.handleFleetPing)
	s.cloudRoutes()
	s.agentRoutes()
	s.claimRoutes()
	s.setupRoutes()
	s.handle("POST /api/mode", Actuate, s.handleSetMode, Via(appproto.OpSetMode))
	s.handle("GET  /api/planner/prefs", Read, s.handleGetPlannerPrefs)
	s.handle("POST /api/planner/prefs", Actuate, s.handleSetPlannerPrefs, Via(appproto.OpPlannerPrefsSet))
	s.handle("GET  /api/backup_reserve", Read, s.handleGetBackupReserve)
	s.handle("POST /api/backup_reserve", Actuate, s.handleSetBackupReserve, Via(appproto.OpBatteryReserveSet))
	s.handle("GET  /api/battery/goal", Read, s.handleGetBatteryGoal)
	s.handle("POST /api/battery/goal", Actuate, s.handleSetBatteryGoal, Via(appproto.OpBatteryGoalSet))
	s.handle("DELETE /api/battery/goal", Actuate, s.handleClearBatteryGoal, Via(appproto.OpBatteryGoalSet))
	s.handle("GET  /api/battery/soc-bands", Read, s.handleGetSocBands)
	s.handle("POST /api/battery/soc-bands", Actuate, s.handlePostSocBand, Via(appproto.OpBatterySocBandSet))
	s.handle("DELETE /api/battery/soc-bands", Actuate, s.handleClearSocBands, Via(appproto.OpBatterySocBandSet))
	s.handle("DELETE /api/battery/soc-bands/{id}", Actuate, s.handleDeleteSocBand, Via(appproto.OpBatterySocBandSet))
	s.handle("GET  /api/modes", Read, s.handleModes)
	s.handle("POST /api/target", Actuate, s.handleSetTarget, Via(appproto.OpSiteLimitsSet))
	s.handle("POST /api/peak_limit", Actuate, s.handleSetPeakLimit, Via(appproto.OpSiteLimitsSet))
	s.handle("POST /api/peak_import_ceiling", Actuate, s.handleSetPeakImportCeiling, Via(appproto.OpSiteLimitsSet))
	s.handle("POST /api/ev_charging", Actuate, s.handleSetEVCharging)
	s.handle("POST /api/battery_covers_ev", Configure, s.handleSetBatteryCoversEV)
	s.handle("GET  /api/drivers", Read, s.handleDrivers)
	s.handle("GET  /api/drivers/catalog", Read, s.handleDriversCatalog)
	s.handle("POST /api/drivers/test", Configure, s.handleDriverTest)
	s.handle("GET  /api/drivers/{id}/source", Local, s.handleDriverSource)
	s.handle("POST /api/drivers/{id}/lint", Local, s.handleDriverLint)
	s.handle("POST /api/drivers/{id}/draft", Local, s.handleDriverDraft)
	s.handle("GET  /api/drivers/{id}/draft", Read, s.handleDriverDraftStatus)
	s.handle("POST /api/drivers/{id}/draft/keep", Local, s.handleDriverDraftKeep)
	s.handle("POST /api/drivers/{id}/draft/revert", Local, s.handleDriverDraftRevert)
	s.handle("POST /api/drivers/{id}/own_file/set_aside", Configure, s.handleOwnFileSetAside)
	s.handle("POST /api/drivers/{id}/own_file/use", Configure, s.handleOwnFileUse)
	s.handle("POST /api/driver-lab/review", Local, s.handleDriverLabReview)
	s.handle("POST /api/community/cases", Local, s.handleCommunityCases)
	s.handle("POST /api/drivers/fingerprint", Configure, s.handleDriverFingerprint)
	s.handle("GET  /api/drivers/{name}", Read, s.handleDriverDetail)
	s.handle("GET  /api/drivers/{name}/logs", Local, s.handleDriverLogs)
	s.handle("GET  /api/logs", Local, s.handleGlobalLogs)
	s.handle("GET  /api/support/dump", Local, s.handleSupportDump)
	s.handle("GET  /api/ocpp/chargers", Local, s.handleOCPPChargers)
	s.handle("GET  /api/support/report", Local, s.handleSupportReport)
	s.handle("POST   /api/drivers/{name}/control", Actuate, s.handleDriverControl, Via(appproto.OpDriverControl))
	s.handle("DELETE /api/drivers/{name}/control", Actuate, s.handleDriverControlRelease, Via(appproto.OpDriverControl))
	s.handle("POST /api/drivers/{name}/restart", Configure, s.handleDriverRestart)
	s.handle("POST /api/drivers/{name}/disable", Configure, s.handleDriverDisable)
	s.handle("POST /api/drivers/{name}/enable", Configure, s.handleDriverEnable)
	s.handle("GET  /api/device_repository/status", Read, s.handleDeviceRepositoryStatus)
	s.handle("GET  /api/device_repository/catalog", Read, s.handleDeviceRepositoryCatalog)
	s.handle("POST /api/device_repository/refresh", Configure, s.handleDeviceRepositoryRefresh)
	s.handle("POST /api/device_repository/drivers/{id}/install", Configure, s.handleDeviceRepositoryInstall)
	s.handle("POST /api/device_repository/drivers/{id}/rollback", Configure, s.handleDeviceRepositoryRollback)
	s.handle("POST /api/device_repository/drivers/{id}/use_bundled", Configure, s.handleDeviceRepositoryUseBundled)
	s.handle("GET  /api/device_repository/drivers/{id}/versions", Read, s.handleDeviceRepositoryVersions)
	s.handle("POST /api/device_repository/drivers/{id}/activate", Configure, s.handleDeviceRepositoryActivate)
	s.handle("GET  /api/components", Read, s.handleComponents)
	s.handle("GET  /api/components/history", Read, s.handleComponentHistory)
	s.handle("GET  /api/ha/status", Read, s.handleHAStatus)
	s.handle("GET  /api/notifications/status", Read, s.handleNotificationsStatus)
	s.handle("GET  /api/notifications/defaults", Read, s.handleNotificationsDefaults)
	s.handle("GET  /api/notifications/history", Read, s.handleNotificationsHistory)
	s.handle("GET  /api/control/journal", Read, s.handleControlJournal)
	s.handle("POST /api/notifications/test", Configure, s.handleNotificationsTest)
	s.handle("GET  /api/notifications/vapid", Read, s.handleNotificationsVAPID)
	s.handle("POST   /api/notifications/subscriptions", Configure, s.handlePushSubscribe, Access)
	s.handle("DELETE /api/notifications/subscriptions/{id}", Configure, s.handlePushUnsubscribe, Access)
	s.handle("GET  /api/notifications/rules", Read, s.handleNotificationsRulesGet)
	s.handle("PUT  /api/notifications/rules", Configure, s.handleNotificationsRulesPut)
	s.handle("GET  /api/battery_models", Read, s.handleGetModels)
	s.handle("POST /api/battery_models/reset", Configure, s.handleResetModel)
	s.handle("POST /api/self_tune/start", Actuate, s.handleSelfTuneStart, Via(appproto.OpBatterySelfTestStart))
	s.handle("GET  /api/self_tune/status", Read, s.handleSelfTuneStatus)
	s.handle("POST /api/self_tune/cancel", Actuate, s.handleSelfTuneCancel)
	s.handle("GET  /api/history", Read, s.handleHistory)
	s.handle("GET  /api/energy/daily", Read, s.handleEnergyDaily)
	s.handle("GET  /api/energy/peaks", Read, s.handleEnergyPeaks)
	s.handle("GET  /api/energy/assets", Read, s.handleEnergyAssets)
	s.handle("GET  /api/energy/history", Read, s.handleEnergyHistory)
	s.handle("GET  /api/energy/history.csv", Read, s.handleEnergyHistoryCSV)
	s.handle("GET  /api/energy/battery-return", Read, s.handleBatteryReturn)
	s.handle("GET  /api/energy/battery-return.csv", Read, s.handleBatteryReturnCSV)
	s.handle("GET  /api/savings/daily", Read, s.handleSavingsDaily)
	s.handle("GET  /api/savings/night", Read, s.handleSavingsNight)
	s.handle("GET  /api/prices", Read, s.handlePrices)
	s.handle("GET  /api/prices/zones", Read, s.handlePriceZones)
	s.handle("GET  /api/forecast", Read, s.handleForecast)
	s.handle("GET  /api/data-sources", Read, s.handleDataSources)
	s.handle("GET  /api/mpc/plan", Read, s.handleMPCPlan)
	s.handle("POST /api/mpc/replan", Configure, s.handleMPCReplan)
	s.handle("GET  /api/mpc/diagnose", Read, s.handleMPCDiagnose)
	s.handle("GET  /api/mpc/diagnose/history", Read, s.handleMPCDiagnoseHistory)
	s.handle("GET  /api/mpc/diagnose/at", Read, s.handleMPCDiagnoseAt)
	s.handle("GET  /api/pvmodel", Read, s.handlePVModel)
	s.handle("POST /api/pvmodel/reset", Configure, s.handlePVModelReset)
	s.handle("GET  /api/loadmodel", Read, s.handleLoadModel)
	s.handle("GET  /api/thermal/twins", Read, s.handleThermalTwins)
	s.handle("GET  /api/heat/plan", Read, s.handleHeatPlan)
	s.handle("POST /api/loadmodel/profile", Configure, s.handleLoadModelProfile)
	s.handle("POST /api/loadmodel/reset", Configure, s.handleLoadModelReset)
	s.handle("GET  /api/research/load/dump", Read, s.handleLoadResearchDump)
	s.handle("GET  /api/research/share", Read, s.handleResearchShare)
	// NoStepUp: an owner's session is enough to say yes or no, from the
	// box's page or a phone, as for the Cloud terms.
	s.handle("POST /api/research/share", Configure, s.handleResearchShareSet, NoStepUp, Access)
	s.handle("GET  /api/research/share/preview", Read, s.handleResearchSharePreview)
	s.handle("GET  /api/series", Read, s.handleSeries)
	s.handle("GET  /api/series/catalog", Read, s.handleSeriesCatalog)
	s.handle("GET  /api/devices", Read, s.handleDevices)
	s.handle("GET  /api/scan", Configure, s.handleScan)
	s.handle("GET  /api/ev/status", Read, s.handleEVStatus)
	s.handle("POST /api/ev/command", Actuate, s.handleEVCommand)
	s.handle("GET  /api/v2x/policy", Read, s.handleV2XPolicy)
	s.handle("POST /api/v2x/command", Actuate, s.handleV2XCommand)
	s.handle("POST /api/ev/chargers", Configure, s.handleEVChargers)
	s.handle("GET  /api/ev/providers", Read, s.handleEVProviders)
	s.handle("GET  /api/loadpoints", Read, s.handleLoadpoints)
	s.handle("GET  /api/cars", Read, s.handleCars)
	// The box page keeps the owner's cars with the same ops as the owner's
	// app (docs/cars.md). Local: a phone sends the ops as cmd frames, with
	// their id and expiry, and never these routes through the passthrough.
	s.handle("POST   /api/cars", Local, s.handleCarAdd)
	s.handle("PATCH  /api/cars/{id}", Local, s.handleCarUpdate)
	s.handle("DELETE /api/cars/{id}", Local, s.handleCarRemove)
	s.handle("PUT    /api/cars/{id}/goal", Local, s.handleCarGoalSet)
	// The one tap. It changes what the charger plans for, so it is
	// actuation; a phone sends the op.
	s.handle("POST /api/loadpoints/{id}/car", Actuate, s.handleSessionCarSet, Via(protocol.OpSessionCarSet))
	// Via names the one field of this body the session can set. The target
	// level and its deadline still have no command; the passthrough refuses
	// the whole route either way.
	s.handle("POST /api/loadpoints/{id}/target", Actuate, s.handleLoadpointTarget, Via(appproto.OpLoadpointSurplusOnlySet))
	// The schedule is configuration where its sibling target is
	// actuation: a schedule saved late is the same instruction, only
	// later, while target/soc/force_start move energy now. The split is
	// what lets a phone save one through the passthrough. NoStepUp:
	// the session already proved who is asking, and Face ID is the
	// wrong cost for a ready time.
	s.handle("POST /api/loadpoints/{id}/vehicle", Configure, s.handleLoadpointVehicle)
	s.handle("PUT    /api/loadpoints/{id}/schedule", Configure, s.handleLoadpointSchedulePut, NoStepUp)
	s.handle("DELETE /api/loadpoints/{id}/schedule", Configure, s.handleLoadpointScheduleClear, NoStepUp)
	s.handle("POST /api/loadpoints/{id}/soc", Actuate, s.handleLoadpointSoC, Via(appproto.OpLoadpointSoCSet))
	s.handle("POST /api/loadpoints/{id}/force_start", Actuate, s.handleLoadpointForceStart)
	s.handle("POST /api/loadpoints/{id}/manual_hold", Actuate, s.handleLoadpointManualHold, Via(appproto.OpLoadpointHold))
	s.handle("DELETE /api/loadpoints/{id}/manual_hold", Actuate, s.handleLoadpointManualHoldClear, Via(appproto.OpLoadpointHold))
	s.handle("GET  /api/loadpoints/{id}/manual_hold", Read, s.handleLoadpointManualHoldGet)
	s.handle("POST /api/loadpoints/{id}/battery_boost", Actuate, s.handleLoadpointBatteryBoostEnable, Via(appproto.OpLoadpointBoost))
	s.handle("DELETE /api/loadpoints/{id}/battery_boost", Actuate, s.handleLoadpointBatteryBoostCancel, Via(appproto.OpLoadpointBoost))
	s.handle("GET  /api/loadpoints/{id}/battery_boost", Read, s.handleLoadpointBatteryBoostStatus)
	s.handle("POST /api/battery/manual_hold", Actuate, s.handleBatteryManualHold, Via(appproto.OpBatteryHold))
	s.handle("DELETE /api/battery/manual_hold", Actuate, s.handleBatteryManualHoldClear, Via(appproto.OpBatteryHold))
	s.handle("GET  /api/battery/manual_hold", Read, s.handleBatteryManualHoldGet)
	s.handle("POST /api/pv/manual_hold", Actuate, s.handlePVManualHold, Via(appproto.OpPVHold))
	s.handle("DELETE /api/pv/manual_hold", Actuate, s.handlePVManualHoldClear, Via(appproto.OpPVHold))
	s.handle("GET  /api/pv/manual_hold", Read, s.handlePVManualHoldGet)
	// Owner, since ?force=1 asks GitHub on the box's behalf. NoStepUp: a
	// phone reads it to say whether a newer Core exists, and Face ID is the
	// wrong cost for a question. The update itself keeps its ceremony.
	s.handle("GET  /api/version/check", Configure, s.handleVersionCheck, NoStepUp)
	s.handle("POST /api/version/channel", Configure, s.handleVersionChannel)
	s.handle("POST /api/version/skip", Configure, s.handleVersionSkip)
	s.handle("POST /api/version/unskip", Configure, s.handleVersionUnskip)
	s.handle("POST /api/version/update", Configure, s.handleVersionUpdate)
	s.handle("POST /api/version/restart", Configure, s.handleVersionRestart)
	s.handle("GET  /api/version/update/status", Read, s.handleVersionUpdateStatus)
	s.handle("GET  /api/version/snapshots", Read, s.handleVersionSnapshots)
	s.handle("DELETE /api/version/snapshots/{id}", Configure, s.handleVersionSnapshotDelete)
	s.handle("GET  /api/backups", Read, s.handleBackups, Access)
	s.handle("POST /api/backups", Configure, s.handleBackupCreate, Access)
	s.handle("GET  /api/backups/{id}", Local, s.handleBackupDownload, Access)
	s.handle("DELETE /api/backups/{id}", Configure, s.handleBackupDelete, Access)
	s.handle("POST /api/backups/{id}/verify", Configure, s.handleBackupVerify, Access)
	s.handle("POST /api/version/binary-rollback", Configure, s.handleVersionBinaryRollback)
	s.handle("GET  /api/version/fix", Read, s.handleVersionFix)
	s.handle("POST /api/version/fix/keep", Configure, s.handleVersionFixKeep)
	s.handle("POST /api/version/fix/revert", Configure, s.handleVersionFixRevert)
	s.handle("POST /api/restart", Configure, s.handleRestart)

	// ---- Static web UI ----
	// Everything not matched above falls through to the static server.
	s.mux.HandleFunc("/", s.handleStatic)
	// Marked so the app's passthrough can refuse it by what the router says
	// rather than by what happens to be on disk. A path under /api/ that no
	// handler claims lands here, and the day somebody adds web/api/anything
	// it would otherwise become reachable from a phone.
	s.marks[staticPattern] = routeMark{static: true}
}

// staticPattern is the catch-all the static file server is registered under.
const staticPattern = "/"

// The four tiers, spelled short so the table above reads as a table. They are
// apiauth's values, not a second set: a copy here would be the second
// authorisation namespace this codebase has already paid for once.
const (
	Read      = apiauth.TierRead
	Configure = apiauth.TierConfigure
	Actuate   = apiauth.TierActuate
	Local     = apiauth.TierLocal
)

// handle wires "METHOD path" to a handler at an explicit tier. Uses Go 1.22+
// method-scoped routing so GET + POST on the same path can be registered
// independently.
//
// The tier is a required argument rather than an optional mark, which is the
// whole point: leaving it out does not compile. Before this it was optional
// and inferred from the method, and two routes were quietly mispriced for it —
// a credential served as a read and a battery step-test served as ordinary
// configuration.
//
// A route may carry further marks. They are written here, beside the handler
// they govern, and never in a second list that has to be kept in step.
func (s *Server) handle(methodPath string, tier apiauth.Tier, h http.HandlerFunc, marks ...RouteMark) {
	if !tier.Known() {
		// At startup, not on the first request. A box that will not start is a
		// box nobody is quietly over-trusting.
		panic(fmt.Sprintf("api: route %q registered at unknown tier %q; it must be one of %v",
			methodPath, tier, apiauth.Tiers))
	}
	parts := strings.SplitN(strings.TrimSpace(methodPath), " ", 2)
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	method, path := parts[0], parts[1]
	pattern := method + " " + path
	s.mux.HandleFunc(pattern, h)

	mark := routeMark{tier: tier}
	for _, apply := range marks {
		apply(&mark)
	}
	s.marks[pattern] = mark
}

// routeMark is what a route says about itself beyond its method and path.
type routeMark struct {
	tier        apiauth.Tier
	cmdOp       string
	replacesAll bool
	noStepUp    bool
	static      bool
	access      bool
}

// RouteMark is one such fact, applied at registration.
type RouteMark func(*routeMark)

// Via names the command that does what an Actuate route does, so the app is
// told what to send instead of being told only "no". A route with no Via is
// one the box has no command for yet, and the honest answer to the app is that
// this control is not available over the session.
//
// The rule for whoever adds the next route, and the reason Actuate exists: if
// a late execution would be a DIFFERENT INSTRUCTION, it is actuation and
// belongs on cmd. "Charge at 10 kW", arriving three hours late out of a
// tunnel, is not the instruction the user gave. If a late execution is merely
// a LATE SETTING, it is Configure and the passthrough carries it.
func Via(op string) RouteMark {
	return func(m *routeMark) { m.cmdOp = op }
}

// ReplacesAll marks a route whose body replaces a whole document.
//
// POST /api/config is the case: it writes the entire configuration, so
// anything the sender's idea of the document lacked is dropped. On the LAN
// that is survivable — the browser loaded the whole document from this box
// seconds earlier — and it has still cost this project one silent regression.
// Over a session, from a phone that may be running a build older than the box
// by a year, it is a way to wipe settings its caller never knew about. The
// passthrough refuses these outright rather than trusting the round trip.
func ReplacesAll(m *routeMark) { m.replacesAll = true }

// NoStepUp marks a configure route that needs owner but not a ceremony.
// The charging schedule is the case: login already proved who is asking,
// and a second Face ID is the wrong cost for a ready time. A write
// accepted this way does not open the step-up window.
func NoStepUp(m *routeMark) { m.noStepUp = true }

// Access marks a route that changes who has access to the box or its data:
// a phone, an assistant, FTW Cloud, the house password, the claim, a browser
// that receives the home's alerts, research uploads, or a backup, which
// holds the box's keys. signInDoor guards every such route in one place.
func Access(m *routeMark) { m.access = true }

// ---- Common helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

const maxJSONBody = 1 << 20

func readJSON(r *http.Request, v any) error {
	body, err := readJSONBody(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

// Settings contain opaque vendor identifiers. Other API payloads keep their
// existing decoder and numeric types.
func readSettingsJSON(r *http.Request, v any) error {
	body, err := readJSONBody(r)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("send one settings object")
	}
	return nil
}

func readJSONBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxJSONBody))
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, errors.New("empty body")
	}
	return body, nil
}

// ---- /api/health ----

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	health := s.deps.Tel.AllHealth()
	now := time.Now()
	var ok, deg, off, fault int
	for _, h := range health {
		if h.DeviceFault {
			fault++
			continue
		}
		switch h.ShownStatus(now) {
		case telemetry.StatusOk:
			ok++
		case telemetry.StatusDegraded:
			deg++
		case telemetry.StatusOffline:
			off++
		}
	}
	status := "ok"
	if off > 0 || fault > 0 {
		status = "degraded"
	}
	resp := map[string]any{
		"status":           status,
		"drivers_ok":       ok,
		"drivers_degraded": deg,
		"drivers_offline":  off,
		"drivers_faulted":  fault,
	}
	// disk: the last nightly check of the disk itself. Damage is a problem
	// of the box even while every device answers.
	if s.deps.DiskCheck != nil {
		disk := s.deps.DiskCheck()
		resp["disk"] = disk
		if disk.Status == diskcheck.StatusDamaged {
			resp["status"] = "degraded"
		}
	}
	if s.deps.StandbyStatus != nil {
		if sb := s.deps.StandbyStatus(); sb.Enabled {
			resp["standby"] = sb
		}
	}
	// storage: surface DB corruption-recovery events from this boot so a
	// corrupt database is never a silent, blank-dashboard failure again.
	if s.deps.State != nil {
		storage := map[string]any{"state": "ok", "cache": "ok", "history": "ok"}
		for _, ev := range s.deps.State.HealEvents() {
			if ev.Tier == "forecast_archive" {
				continue // shown in forecast_archive; it must not replace a boot event
			}
			storage[ev.Tier] = ev.Action // "rebuilt" | "restored"
			storage["last_event_ms"] = ev.AtMs
			storage["detail"] = ev.Detail
		}
		resp["storage"] = storage
	}
	if s.deps.State != nil {
		resp["history_storage"] = s.deps.State.HistoryBackend()
		writer := s.deps.State.HistoryWriterStatus()
		if writer.LastError != "" || writer.MaintenanceError != "" || s.deps.State.HistoryMaintenanceStatus().LastError != "" || (writer.LastRejectMS > 0 && time.Now().UnixMilli()-writer.LastRejectMS < time.Minute.Milliseconds()) {
			resp["status"] = "degraded"
		}
		// The long-term forecast archive is informational. A full disk or a
		// rebuilt file must not mark the box degraded.
		if archive, ok := s.deps.State.ForecastLongArchiveStatus(); ok {
			resp["forecast_archive"] = archive
		}
	}
	writeJSON(w, 200, resp)
}

func (s *Server) handleStandbyTakeover(w http.ResponseWriter, r *http.Request) {
	if s.deps.StandbyTakeover == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "standby mode is not enabled"})
		return
	}
	st, err := s.deps.StandbyTakeover()
	if err != nil {
		code := http.StatusConflict
		if errors.Is(err, standby.ErrStandbyDisabled) {
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, map[string]any{"error": err.Error(), "standby": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"standby": st})
}

func (s *Server) handleStandbyRelease(w http.ResponseWriter, r *http.Request) {
	if s.deps.StandbyRelease == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "standby mode is not enabled"})
		return
	}
	st, err := s.deps.StandbyRelease()
	if err != nil {
		code := http.StatusConflict
		if errors.Is(err, standby.ErrStandbyDisabled) {
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, map[string]any{"error": err.Error(), "standby": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"standby": st})
}

// ---- /api/status ----

// statusStaleAfter is how long a device's reading stays live: the site
// watchdog, as the app link uses it. Call it with CfgMu held.
func statusStaleAfter(cfg *config.Config) time.Duration {
	if cfg != nil && cfg.Site.WatchdogTimeoutS > 0 {
		return time.Duration(cfg.Site.WatchdogTimeoutS) * time.Second
	}
	return 60 * time.Second
}

func statusDriverOnline(tel *telemetry.Store, name string) bool {
	if tel == nil || name == "" {
		return false
	}
	h := tel.DriverHealth(name)
	return h != nil && h.IsOnline()
}

// statusDriverTelemetryUsable reports whether a driver is still delivering
// trustworthy telemetry. DeviceFault deliberately does not fail this check:
// that flag means a reachable device cannot actuate, not that its meter data is
// stale. This distinction keeps a faulted hybrid inverter's site-meter reading
// visible while statusDriverOnline still excludes its battery/PV actuators.
func statusDriverTelemetryUsable(tel *telemetry.Store, name string) bool {
	if tel == nil || name == "" {
		return false
	}
	h := tel.DriverHealth(name)
	return h != nil && h.Status != telemetry.StatusOffline
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.deps.CtrlMu.Lock()
	ctrl := *s.deps.Ctrl // copy for consistency
	lastTargets := append([]control.DispatchTarget{}, s.deps.Ctrl.LastTargets...)
	s.deps.CtrlMu.Unlock()

	s.deps.CapMu.RLock()
	capSrc := s.deps.TelemetryCapacities
	if len(capSrc) == 0 {
		capSrc = s.deps.Capacities
	}
	caps := make(map[string]float64, len(capSrc))
	for k, v := range capSrc {
		caps[k] = v
	}
	s.deps.CapMu.RUnlock()

	s.deps.CfgMu.RLock()
	observeOnly := config.ObserveOnlyDriverSet(s.deps.Cfg)
	staleAfter := statusStaleAfter(s.deps.Cfg)
	luaByDriver := map[string]string{}
	if s.deps.Cfg != nil {
		for _, dc := range s.deps.Cfg.Drivers {
			luaByDriver[dc.Name] = dc.Lua
		}
	}
	s.deps.CfgMu.RUnlock()

	// Aggregate live readings. Offline readings stay in telemetry so detailed
	// driver views can show the last known value, but they must not leak into
	// the live site balance.
	gridW := 0.0
	haveGrid := false
	if statusDriverTelemetryUsable(s.deps.Tel, ctrl.SiteMeterDriver) {
		if r := s.deps.Tel.Get(ctrl.SiteMeterDriver, telemetry.DerMeter); r != nil {
			gridW = r.SmoothedW
			haveGrid = true
		}
	}
	var pvW, batW float64
	for _, r := range s.deps.Tel.ReadingsByType(telemetry.DerPV) {
		if !statusDriverOnline(s.deps.Tel, r.Driver) {
			continue
		}
		pvW += r.SmoothedW
	}
	for _, r := range s.deps.Tel.ReadingsByType(telemetry.DerBattery) {
		if !statusDriverOnline(s.deps.Tel, r.Driver) {
			continue
		}
		batW += r.SmoothedW
	}

	evW := s.deps.Tel.SumOnlineEVW()
	v2xW := s.deps.Tel.SumOnlineV2XW()

	// Weighted average SoC by capacity. A device fault means the inverter
	// cannot take a setpoint; the pack's SoC is still a measurement.
	// statusDriverOnline is the control predicate (IsOnline) and is the
	// wrong one here: a FoxESS island reports register 39067 = 0x0980,
	// IsOnline becomes false, and this average collapsed to 0. Watchdog-
	// offline readings stay out, so a dead driver cannot hold a stale SoC.
	var totalCap, weightedSoC float64
	for _, b := range s.deps.Tel.ReadingsByType(telemetry.DerBattery) {
		if !statusDriverTelemetryUsable(s.deps.Tel, b.Driver) {
			continue
		}
		cap, ok := caps[b.Driver]
		if !ok {
			continue
		}
		totalCap += cap
		soc := 0.0
		if b.SoC != nil {
			soc = *b.SoC
		}
		weightedSoC += soc * cap
	}
	avgSoC := 0.0
	if totalCap > 0 {
		avgSoC = weightedSoC / totalCap
	}

	// Per-driver details
	drivers := make(map[string]any)
	now := time.Now()
	for name, h := range s.deps.Tel.AllHealth() {
		// A device fault overrides the emit-based status: the driver keeps
		// emitting (Status stays ok) but the device can't actuate, so surface
		// "fault" prominently so the dashboard doesn't show a faulted hub as ok.
		// A broker down past its grace shows degraded; src_state below still
		// follows the readings.
		status := h.ShownStatus(now).String()
		if h.DeviceFault {
			status = "fault"
		}
		d := map[string]any{
			"status":             status,
			"consecutive_errors": h.ConsecutiveErrors,
			"tick_count":         h.TickCount,
			// Freshness as an app session grades it: the overview's LIVE
			// is lit only while every device here says live.
			"src_state": appproto.DriverSourceState(&h, staleAfter, now),
		}
		if h.LastSuccess != nil {
			d["last_ok_age_ms"] = max(now.Sub(*h.LastSuccess).Milliseconds(), 0)
		}
		if statusVehicleOnly(luaByDriver[name], s.deps.Tel, name) {
			d["vehicle_only"] = true
		}
		if h.DeviceFault {
			d["device_fault"] = true
			if h.DeviceFaultReason != "" {
				d["device_fault_reason"] = h.DeviceFaultReason
			}
		}
		if e := h.ShownError(now); e != "" {
			d["last_error"] = e
		}
		if r := s.deps.Tel.Get(name, telemetry.DerMeter); r != nil {
			d["meter_w"] = r.SmoothedW
		}
		if r := s.deps.Tel.Get(name, telemetry.DerPV); r != nil {
			d["pv_w"] = r.SmoothedW
		}
		if r := s.deps.Tel.Get(name, telemetry.DerBattery); r != nil {
			d["bat_w"] = r.SmoothedW
			if r.SoC != nil {
				d["bat_soc"] = *r.SoC
			}
		}
		if observeOnly[name] {
			d["observe_only"] = true
		}
		// Vehicle (DerVehicle) — read-only BMS readings emitted by
		// drivers like tesla_vehicle.lua. Surfaced so the per-driver
		// card can render SoC + charge_limit + charging_state. RawW
		// is always 0 for vehicle readings (no power channel).
		if r := s.deps.Tel.Get(name, telemetry.DerVehicle); r != nil {
			var v struct {
				SoC                  *float64 `json:"soc"`
				ChargeLimit          *float64 `json:"charge_limit"`
				ChargeLimitPct       *float64 `json:"charge_limit_pct"`
				ChargingState        *string  `json:"charging_state"`
				TimeToFullMin        *int     `json:"time_to_full_min"`
				ChargeAmps           *float64 `json:"charge_amps"`
				ChargerActualCurrent *float64 `json:"charger_actual_current"`
				Stale                *bool    `json:"stale"`
			}
			if r.Data != nil && json.Unmarshal(r.Data, &v) == nil {
				// Drivers send a fraction or a percent; the store holds the
				// fraction, and the card shows a percent.
				if r.SoC != nil {
					d["vehicle_soc"] = units.PercentFromFraction(*r.SoC)
				} else if v.SoC != nil {
					d["vehicle_soc"] = units.PercentFromFraction(units.FractionFromLegacyPercent(*v.SoC))
				}
				if v.ChargeLimit != nil || v.ChargeLimitPct != nil {
					var canonical, legacy float64
					if v.ChargeLimit != nil {
						canonical = *v.ChargeLimit
					}
					if v.ChargeLimitPct != nil {
						legacy = *v.ChargeLimitPct
					}
					d["vehicle_charge_limit_pct"] = units.PercentFromFraction(units.DecodeJSONFraction(canonical, legacy))
				}
				if v.ChargingState != nil {
					d["vehicle_charging_state"] = *v.ChargingState
				}
				if v.TimeToFullMin != nil {
					d["vehicle_time_to_full_min"] = *v.TimeToFullMin
				}
				if v.ChargeAmps != nil {
					d["vehicle_charge_amps"] = *v.ChargeAmps
				}
				if v.ChargerActualCurrent != nil {
					d["vehicle_charger_actual_current"] = *v.ChargerActualCurrent
				}
				if v.Stale != nil {
					d["vehicle_stale"] = *v.Stale
				}
			}
		}
		if r := s.deps.Tel.Get(name, telemetry.DerEV); r != nil {
			d["ev_w"] = r.SmoothedW
			// Surface the structured fields the driver put in Data so the
			// UI can render a proper EV card (plug state, reason, limits).
			// All labels are rendered by the driver itself — the UI
			// just displays strings verbatim. Codes are also surfaced
			// for anyone who wants to filter/route on them.
			var ev struct {
				Connected            *bool    `json:"connected"`
				Charging             *bool    `json:"charging"`
				SessionWh            *float64 `json:"session_wh"`
				OpMode               *int     `json:"op_mode"`
				StateLabel           *string  `json:"state_label"`
				ReasonNoCurrent      *int     `json:"reason_no_current"`
				ReasonNoCurrentLabel *string  `json:"reason_no_current_label"`
				IsOnline             *bool    `json:"is_online"`
				CableLocked          *bool    `json:"cable_locked"`
				MaxA                 *float64 `json:"max_a"`
				Phases               *int     `json:"phases"`
				ActualAmpsPerPhase   *float64 `json:"actual_amps_per_phase"`
			}
			if r.Data != nil && json.Unmarshal(r.Data, &ev) == nil {
				if ev.Connected != nil {
					d["ev_connected"] = *ev.Connected
				}
				if ev.Charging != nil {
					d["ev_charging"] = *ev.Charging
				}
				if ev.SessionWh != nil {
					d["ev_session_wh"] = *ev.SessionWh
				}
				if ev.OpMode != nil {
					d["ev_op_mode"] = *ev.OpMode
				}
				if ev.StateLabel != nil {
					d["ev_state_label"] = *ev.StateLabel
				}
				if ev.ReasonNoCurrent != nil {
					d["ev_reason_no_current"] = *ev.ReasonNoCurrent
				}
				if ev.ReasonNoCurrentLabel != nil {
					d["ev_reason_no_current_label"] = *ev.ReasonNoCurrentLabel
				}
				if ev.IsOnline != nil {
					d["ev_is_online"] = *ev.IsOnline
				}
				if ev.CableLocked != nil {
					d["ev_cable_locked"] = *ev.CableLocked
				}
				if ev.MaxA != nil {
					d["ev_max_a"] = *ev.MaxA
				}
				if ev.Phases != nil {
					d["ev_phases"] = *ev.Phases
				}
				if ev.ActualAmpsPerPhase != nil {
					d["ev_actual_amps_per_phase"] = *ev.ActualAmpsPerPhase
				}
			}
		}
		if r := s.deps.Tel.Get(name, telemetry.DerV2X); r != nil {
			d["v2x_w"] = r.SmoothedW
			if r.SoC != nil {
				d["v2x_vehicle_soc"] = *r.SoC
			}
			var v2x struct {
				Connected          *bool    `json:"connected"`
				PlugConnected      *bool    `json:"plug_connected"`
				VehicleSoC         *float64 `json:"vehicle_soc"`
				VehicleSoCFract    *float64 `json:"vehicle_soc_fract"`
				DCW                *float64 `json:"dc_w"`
				DCV                *float64 `json:"dc_v"`
				DCA                *float64 `json:"dc_a"`
				SessionChargeWh    *float64 `json:"session_charge_wh"`
				SessionDischargeWh *float64 `json:"session_discharge_wh"`
				TotalChargeWh      *float64 `json:"total_charge_wh"`
				TotalDischargeWh   *float64 `json:"total_discharge_wh"`
				ChargePowerMinW    *float64 `json:"charge_power_min_w"`
				ChargePowerMaxW    *float64 `json:"charge_power_max_w"`
				DischargePowerMinW *float64 `json:"discharge_power_min_w"`
				DischargePowerMaxW *float64 `json:"discharge_power_max_w"`
				EVMaxEnergyReqWh   *float64 `json:"ev_max_energy_req_wh"`
				EVMinEnergyReqWh   *float64 `json:"ev_min_energy_req_wh"`
				CapacityWh         *float64 `json:"capacity_wh"`
				RatedPowerW        *float64 `json:"rated_power_w"`
				Status             *string  `json:"status"`
				ControlMode        *string  `json:"control_mode"`
				Protocol           *string  `json:"protocol"`
			}
			if r.Data != nil && json.Unmarshal(r.Data, &v2x) == nil {
				if v2x.Connected != nil {
					d["v2x_connected"] = *v2x.Connected
				} else if v2x.PlugConnected != nil {
					d["v2x_connected"] = *v2x.PlugConnected
				}
				if v2x.VehicleSoC != nil {
					d["v2x_vehicle_soc"] = *v2x.VehicleSoC
				} else if v2x.VehicleSoCFract != nil {
					d["v2x_vehicle_soc"] = *v2x.VehicleSoCFract
				}
				if v2x.DCW != nil {
					d["v2x_dc_w"] = *v2x.DCW
				}
				if v2x.DCV != nil {
					d["v2x_dc_v"] = *v2x.DCV
				}
				if v2x.DCA != nil {
					d["v2x_dc_a"] = *v2x.DCA
				}
				if v2x.SessionChargeWh != nil {
					d["v2x_session_charge_wh"] = *v2x.SessionChargeWh
				}
				if v2x.SessionDischargeWh != nil {
					d["v2x_session_discharge_wh"] = *v2x.SessionDischargeWh
				}
				if v2x.TotalChargeWh != nil {
					d["v2x_total_charge_wh"] = *v2x.TotalChargeWh
				}
				if v2x.TotalDischargeWh != nil {
					d["v2x_total_discharge_wh"] = *v2x.TotalDischargeWh
				}
				if v2x.ChargePowerMinW != nil {
					d["v2x_charge_power_min_w"] = *v2x.ChargePowerMinW
				}
				if v2x.ChargePowerMaxW != nil {
					d["v2x_charge_power_max_w"] = *v2x.ChargePowerMaxW
				}
				if v2x.DischargePowerMinW != nil {
					d["v2x_discharge_power_min_w"] = *v2x.DischargePowerMinW
				}
				if v2x.DischargePowerMaxW != nil {
					d["v2x_discharge_power_max_w"] = *v2x.DischargePowerMaxW
				}
				if v2x.EVMaxEnergyReqWh != nil {
					d["v2x_ev_max_energy_req_wh"] = *v2x.EVMaxEnergyReqWh
				}
				if v2x.EVMinEnergyReqWh != nil {
					d["v2x_ev_min_energy_req_wh"] = *v2x.EVMinEnergyReqWh
				}
				if v2x.CapacityWh != nil {
					d["v2x_capacity_wh"] = *v2x.CapacityWh
				}
				if v2x.RatedPowerW != nil {
					d["v2x_rated_power_w"] = *v2x.RatedPowerW
				}
				if v2x.Status != nil {
					d["v2x_status"] = *v2x.Status
				}
				if v2x.ControlMode != nil {
					d["v2x_control_mode"] = *v2x.ControlMode
				}
				if v2x.Protocol != nil {
					d["v2x_protocol"] = *v2x.Protocol
				}
			}
		}
		// The inverter stream is a battery or hybrid's AC stage. It sits
		// beside the driver's readings and is never added to them. Shown
		// only while the driver is live, with when it was read.
		if metrics := s.deps.Tel.LatestMetricsByDriver(name); len(metrics) > 0 {
			sort.Slice(metrics, func(i, j int) bool { return metrics[i].Name < metrics[j].Name })
			d["metrics"] = metrics
		}
		if inv, ok := s.deps.Tel.LiveInverter(name); ok {
			d["inverter_updated_at_ms"] = inv.UpdatedAt.UnixMilli()
			if inv.W != nil {
				d["inverter_w"] = *inv.W
			}
			if inv.AvailableImportW != nil {
				d["inverter_available_import_w"] = *inv.AvailableImportW
			}
			if inv.AvailableExportW != nil {
				d["inverter_available_export_w"] = *inv.AvailableExportW
			}
		}
		drivers[name] = d
	}
	// Merge config drivers that aren't in the registry so the UI can
	// render them with a Restart or Enable button. A driver can be absent
	// from the registry because (a) it's disabled in yaml, or (b) the
	// initial Add failed (e.g. cloud auth error). Running drivers already
	// populated above take precedence.
	s.deps.CfgMu.RLock()
	for _, dc := range s.deps.Cfg.Drivers {
		if _, ok := drivers[dc.Name]; ok {
			continue
		}
		if dc.Disabled {
			drivers[dc.Name] = map[string]any{
				"status":   "disabled",
				"disabled": true,
			}
		} else {
			// Configured but not running — spawn probably failed. Show
			// as offline so the user sees it and can Restart.
			drivers[dc.Name] = map[string]any{
				"status":      "offline",
				"not_running": true,
				"src_state":   appproto.SourceNever,
			}
		}
	}
	s.deps.CfgMu.RUnlock()

	// Dispatch targets
	dispatch := make([]map[string]any, 0, len(lastTargets))
	for _, t := range lastTargets {
		dispatch = append(dispatch, map[string]any{
			"driver":   t.Driver,
			"target_w": t.TargetW,
			"clamped":  t.Clamped,
		})
	}

	var pvPredictW, loadPredictW float64
	if s.deps.PVModel != nil {
		pvPredictW = -s.deps.PVModel.PredictNow() // site-sign: negative
	}
	if s.deps.LoadModel != nil {
		loadPredictW = s.deps.LoadModel.Predict(time.Now())
	}

	// Energy today: integrate history points since midnight local time.
	// Keep this on the SQL aggregate path instead of loading raw history
	// rows: /api/status polls every 2 s, and reading every sample since
	// midnight made late-day dashboard loads visibly stall on Pi-sized DBs.
	//
	// Current slot: same integration over the fixed local 15-minute
	// settlement window (00/15/30/45). This is deliberately observational:
	// it lets the UI show whether second-to-second import/export is material
	// over the billing window without changing dispatch semantics.
	var energyToday map[string]any
	var energyCurrentSlot map[string]any
	if s.deps.State != nil {
		now := time.Now()
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		d, err := s.deps.State.LiveDayEnergy(midnight.UnixMilli(), now.UnixMilli())
		if err == nil {
			// Only surface today's totals once at least one integration
			// interval exists. Right after local midnight the range has
			// 0–1 history rows, so the SQL COALESCEs every sum to a vacuous
			// 0; rendering that as a hard "0 Wh" looks like a real reading
			// instead of "no data yet". Mirror the old `len(pts) > 1` guard.
			if d.Intervals > 0 {
				energyToday = energyTodayFields(d)
			}
		} else {
			slog.Warn("failed to integrate today's energy", "err", err)
		}
		slot, err := currentGridEnergySlot(s.deps.State, now)
		if err == nil {
			energyCurrentSlot = slot
		} else {
			slog.Warn("failed to integrate current grid energy slot", "err", err)
		}
	}

	// Fuse + site meter details (used by the dashboard to render per-phase
	// amperage bars). We expose the fuse config verbatim so the frontend
	// doesn't need a second /api/config fetch, and pull per-phase readings
	// from the site meter driver's raw emit payload.
	s.deps.CfgMu.RLock()
	troubleshootingMode := s.deps.Cfg.Site.TroubleshootingMode
	fuseCfg := map[string]any{
		"max_amps": s.deps.Cfg.Fuse.MaxAmps,
		"phases":   s.deps.Cfg.Fuse.Phases,
		"voltage":  s.deps.Cfg.Fuse.Voltage,
	}
	priceNote := priceAreaNote(s.deps.Cfg.Price, s.deps.Prices)
	s.deps.CfgMu.RUnlock()

	phaseAmps := siteMeterPhaseAmps(s.deps.Tel, ctrl.SiteMeterDriver)
	var v2xGridW *float64
	if haveGrid {
		gridCopy := gridW
		v2xGridW = &gridCopy
	}
	v2xPolicy := s.v2xPolicyStatus(v2xGridW)

	trust, export, safetyK, mappedMode := s.plannerPrefsSnapshot()

	controlAt := time.Now()
	controlRows := s.controlFeedback(controlAt)
	planNow := s.planNow(controlAt, controlRows)
	markOnPlan(controlRows, planNow)

	resp := map[string]any{
		"version":               s.deps.Version,
		"mode":                  ctrl.Mode,
		"forecast_trust":        trust,
		"battery_export":        export,
		"safety_k":              safetyK,
		"planner_mapped_k":      safetyK,
		"planner_mapped_mode":   mappedMode,
		"troubleshooting_mode":  troubleshootingMode,
		"plan_stale":            ctrl.PlanStale,
		"pv_w":                  pvW,
		"pv_w_predicted":        pvPredictW,
		"bat_w":                 batW,
		"ev_w":                  evW,
		"v2x_w":                 v2xW,
		"load_w_predicted":      loadPredictW,
		"bat_soc":               avgSoC,
		"grid_target_w":         ctrl.GridTargetW,
		"peak_limit_w":          ctrl.PeakLimitW,
		"peak_import_ceiling_w": ctrl.PeakImportCeilingW,
		"ev_charging_w":         ctrl.EVChargingW,
		"battery_covers_ev":     ctrl.BatteryCoversEV,
		// True when an EV charger password is persisted in state.db. The
		// Settings UI uses this to show a "credentials saved" badge so the
		// operator can tell apart "never entered" from "saved but masked".
		"ev_credentials_saved": func() bool {
			if s.deps.State == nil {
				return false
			}
			pw, ok := s.deps.State.LoadConfig(evPasswordKey)
			return ok && pw != ""
		}(),
		"fuse":         fuseCfg,
		"phase_amps":   phaseAmps,
		"phase_powers": siteMeterPhasePowers(s.deps.Tel, ctrl.SiteMeterDriver),
		"v2x_policy":   v2xPolicy,
		"drivers":      drivers,
		"dispatch":     dispatch,
		// Observability counters for the per-slot Wh tracker. Pure
		// diagnostic — incremented when actual fleet delivery diverges
		// from the plan's BatteryEnergyWh by > 50 % (over) or < 50 %
		// (under). Idle slots (|planned| ≤ 50 Wh) are ignored.
		"control_feedback":    controlRows,
		"plan_now":            planNow,
		"slot_delivery_stats": ctrl.SlotDeliveryStats,
	}
	// The ceiling that switching on applies, so a client shows the box's
	// value instead of keeping its own (#1674). Null until one was on.
	resp["peak_import_ceiling_last_w"] = s.peakImportCeilingLastW(ctrl.PeakImportCeilingW)
	// The operator's cap for storing live PV surplus, 0 when unset. Dispatch
	// prefers it to the plan's per-slot cap, so the Plan card needs it to say
	// where extra sun goes.
	resp["pv_surplus_absorb_soc_cap"] = ctrl.PVSurplusAbsorbSoCCap
	// Each battery's minimum charge levels with their source, and the backup
	// energy above the off-grid ones (api_battery_floors.go).
	resp["battery_floors"], resp["backup"] = s.batteryFloorsStatus(&ctrl, caps, time.Now())
	// Reserve windows and the floor they hold now. Absent without a planner.
	if bands := s.socBandsStatus(time.Now()); bands != nil {
		resp["soc_bands"] = bands
	}
	// On grid, islanded or unknown, from the inverters' own status (#2125).
	resp["grid_state"] = s.deps.GridState.Status()
	// control_held is why FTW is not actuating. It stays off_grid while the
	// grid reading is unknown, including across a config reload, so the app
	// does not treat that gap as permission to control.
	// control_authority is who is steering the site. mode stays the saved
	// strategy (planner_arbitrage and the rest) and is not live authority:
	// a client that shows the mode as "in control" while this is "inverter"
	// is wrong. control_suspended_reason names why, when it is not ftw.
	// off_grid_forced lists the chargers and V2X drivers the operator
	// forced to charge; it does not hand control back to FTW.
	if s.deps.OffGridHeld != nil && s.deps.OffGridHeld() {
		resp["control_authority"] = "inverter"
		resp["control_suspended_reason"] = "off_grid"
		resp["control_held"] = "off_grid"
		forced := []string{}
		if s.deps.OffGridForce != nil {
			forced = append(forced, s.deps.OffGridForce.OffGridForcedDrivers()...)
		}
		resp["off_grid_forced"] = forced
	} else {
		resp["control_authority"] = "ftw"
	}
	if priceNote != "" {
		resp["price_area_note"] = priceNote
	}
	// The import ceiling caps each clock hour's mean import: what is left of
	// this hour's budget and the import limit it sets now. Null while off.
	resp["peak_import_hour_left_wh"], resp["peak_import_limit_w"] = nil, nil
	if left, limit, ok := ctrl.ImportHourStatus(ctrl.SiteFuseAmps * ctrl.SiteFuseVoltage * float64(ctrl.SiteFusePhases)); ok {
		resp["peak_import_hour_left_wh"], resp["peak_import_limit_w"] = left, limit
	}
	if energyToday != nil || energyCurrentSlot != nil {
		energy := map[string]any{}
		if energyToday != nil {
			energy["today"] = energyToday
		}
		if energyCurrentSlot != nil {
			energy["current_slot"] = energyCurrentSlot
		}
		resp["energy"] = energy
	}
	s.qualifyStatusHistory(resp, ctrl.SiteMeterDriver)
	writeJSON(w, 200, resp)
}

// currentGridEnergySlot integrates per-direction grid energy across the
// active 15-minute settlement window. Under 15-min settlement the bill is
//
//	import_wh × import_price  +  export_wh × export_price
//
// — import and export are independent accumulators, never netted.
// `net_wh` is kept as a backwards-compat observational delta only; UI and
// downstream consumers MUST render or price import_wh and export_wh
// separately, never `net_wh` alone.
func currentGridEnergySlot(st *state.Store, now time.Time) (map[string]any, error) {
	slotStart := now.Truncate(15 * time.Minute)
	slotEnd := slotStart.Add(15 * time.Minute)
	d, err := st.LiveDayEnergy(slotStart.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	if d.Intervals == 0 {
		d.Missing |= state.MissingGrid
	}
	return map[string]any{
		"slot_start_ms": slotStart.UnixMilli(),
		"slot_end_ms":   slotEnd.UnixMilli(),
		"elapsed_s":     now.Sub(slotStart).Seconds(),
		"import_wh":     d.Missing.Value(state.MissingGrid, d.ImportWh),
		"export_wh":     d.Missing.Value(state.MissingGrid, d.ExportWh),
		// Observational only — see comment above. Do not bill against this.
		"net_wh": d.Missing.Value(state.MissingGrid, d.ImportWh-d.ExportWh),
	}, nil
}

// siteMeterPhaseAmps pulls per-phase L1/L2/L3 current (in amps) from the
// site meter driver's emit payload. Returns an empty slice if the site
// meter isn't reporting per-phase data — the frontend falls back to a
// total-amps bar in that case. Signed: negative = export on that phase.
func siteMeterPhaseAmps(tel *telemetry.Store, siteMeter string) []float64 {
	if siteMeter == "" {
		return nil
	}
	r := tel.Get(siteMeter, telemetry.DerMeter)
	if r == nil || len(r.Data) == 0 {
		return nil
	}
	var payload struct {
		L1A *float64 `json:"l1_a"`
		L2A *float64 `json:"l2_a"`
		L3A *float64 `json:"l3_a"`
	}
	if err := json.Unmarshal(r.Data, &payload); err != nil {
		return nil
	}
	out := make([]float64, 0, 3)
	if payload.L1A != nil {
		out = append(out, *payload.L1A)
	}
	if payload.L2A != nil {
		out = append(out, *payload.L2A)
	}
	if payload.L3A != nil {
		out = append(out, *payload.L3A)
	}
	return out
}

// siteMeterPhasePowers pulls per-phase L1/L2/L3 active power (W) from
// the site meter driver's emit payload. Mirrors siteMeterPhaseAmps —
// signed values, negative = export on that phase. UI uses these to
// display a per-phase W reading next to the per-phase A bar so the
// operator can see one phase importing while another exports
// (typical when a 1Φ EV is on L1 and PV is balanced across L2/L3).
func siteMeterPhasePowers(tel *telemetry.Store, siteMeter string) []float64 {
	if siteMeter == "" {
		return nil
	}
	r := tel.Get(siteMeter, telemetry.DerMeter)
	if r == nil || len(r.Data) == 0 {
		return nil
	}
	var payload struct {
		L1W *float64 `json:"l1_w"`
		L2W *float64 `json:"l2_w"`
		L3W *float64 `json:"l3_w"`
	}
	if err := json.Unmarshal(r.Data, &payload); err != nil {
		return nil
	}
	out := make([]float64, 0, 3)
	if payload.L1W != nil {
		out = append(out, *payload.L1W)
	}
	if payload.L2W != nil {
		out = append(out, *payload.L2W)
	}
	if payload.L3W != nil {
		out = append(out, *payload.L3W)
	}
	return out
}

// ---- /api/config ----

func configETag(revision int64) string { return fmt.Sprintf("\"%d\"", revision) }

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	s.deps.CfgMu.RLock()
	cfg := *s.deps.Cfg
	s.deps.CfgMu.RUnlock()
	w.Header().Set("ETag", configETag(cfg.Revision))
	w.Header().Set("Cache-Control", "no-store")
	masked := cfg.MaskSecrets()
	// Strip resolved driver paths back to config-relative form so the UI
	// doesn't display (and round-trip) paths like "../drivers/foo.lua".
	masked.UnresolveDriverPaths(filepath.Dir(s.deps.ConfigPath))
	// Signal a saved EV charger password to the UI
	// that a password is set by using a masked placeholder (MaskSecrets
	// blanked it to "").
	if masked.EVCharger != nil {
		if cfg.EVCharger.Password != "" {
			cp := *masked.EVCharger
			cp.Password = maskedPlaceholder
			masked.EVCharger = &cp
		}
	}
	// Mask driver-declared config_secrets (e.g. sonnen api_token) so
	// the UI never sees the plaintext token in /api/config. The
	// settings tab renders an empty input + "Saved" badge; on POST the
	// PreserveMaskedSecrets pass restores the real value when the
	// browser sends back the placeholder (or an empty string).
	maskDriverConfigSecrets(&masked, s.driverSecretKeys())
	writeJSON(w, 200, struct {
		config.Config
		FixedChargers map[string]config.FixedCharger `json:"fixed_chargers,omitempty"`
	}{masked, cfg.FixedChargers()})
}

// driverSecretKeys returns a map[lua-path]→[]secret-key built from the
// drivers/ catalog. Used by handleGetConfig + handlePostConfig to scope
// which `Driver.Config[*]` keys participate in the mask/restore cycle.
// On catalog read errors returns nil. maskDriverConfigSecrets then
// blanks every string in Driver.Config (fail-closed) instead of
// leaving undeclared tokens in the GET body.
func (s *Server) driverSecretKeys() map[string][]string {
	dir := s.deps.DriverDir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(s.deps.ConfigPath), "drivers")
	}
	entries, err := drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), dir)
	if err != nil {
		return nil
	}
	out := make(map[string][]string, len(entries))
	for _, e := range entries {
		keys := e.ConfigSecrets
		if keys == nil {
			keys = []string{}
		}
		path := filepath.ToSlash(e.Path)
		out[path] = keys
		base := filepath.ToSlash(filepath.Base(dir))
		if rel, ok := strings.CutPrefix(path, base+"/"); ok {
			// Config round-trips paths resolved via -drivers as
			// "drivers/<rel>" regardless of the actual directory name.
			// Keep catalog secret matching on that portable alias too.
			out[filepath.ToSlash(filepath.Join("drivers", rel))] = keys
		}
	}
	return out
}

// maskDriverConfigSecrets walks each driver in `cfg.Drivers` and, for
// every key listed in the catalog's config_secrets for that driver,
// replaces a non-empty stored value with maskedPlaceholder. Mirrors
// MaskSecrets for fields the config package can't know about (the
// catalog isn't a config-package dependency on purpose).
func maskDriverConfigSecrets(cfg *config.Config, secretsByLua map[string][]string) {
	if cfg == nil {
		return
	}
	if secretsByLua == nil {
		maskAllDriverConfigStrings(cfg)
		return
	}
	for i := range cfg.Drivers {
		keys, known := secretsByLua[cfg.Drivers[i].Lua]
		if !known {
			maskOneDriverConfigStrings(&cfg.Drivers[i])
			continue
		}
		if cfg.Drivers[i].Config == nil {
			continue
		}
		// Defensive copy so we don't mutate the live cfg.Drivers map
		// (callers pass a value copy of Config, but the inner Config
		// map is by-reference).
		cp := make(map[string]any, len(cfg.Drivers[i].Config))
		for k, v := range cfg.Drivers[i].Config {
			cp[k] = v
		}
		for k, v := range cp {
			if !isDriverSecretKey(k, keys) {
				continue
			}
			if s, ok := v.(string); ok && s != "" {
				cp[k] = maskedPlaceholder
			}
		}
		cfg.Drivers[i].Config = cp
	}
}

// secretKeyFragments are the substrings that mark a driver config key as
// a credential whether or not the driver's DRIVER block lists it under
// config_secrets. The catalog list is the contract; this is the floor
// under it, because the installed copy of a driver can lag the source
// (a signed channel build without the declaration served myuplink's
// client_secret and refresh_token in clear text over the LAN, #1057).
var secretKeyFragments = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api_key", "private_key"}

// isDriverSecretKey reports whether a Driver.Config key takes part in the
// mask/restore cycle: either the catalog declared it, or its name says
// credential. Case-insensitive on the name.
func isDriverSecretKey(key string, declared []string) bool {
	for _, d := range declared {
		if d == key {
			return true
		}
	}
	// "Api-Key" and "api_key" are the same intent; fold the separator
	// before matching.
	lk := strings.ReplaceAll(strings.ToLower(key), "-", "_")
	for _, frag := range secretKeyFragments {
		if strings.Contains(lk, frag) {
			return true
		}
	}
	return strings.HasSuffix(lk, "_key")
}

func maskAllDriverConfigStrings(cfg *config.Config) {
	for i := range cfg.Drivers {
		maskOneDriverConfigStrings(&cfg.Drivers[i])
	}
}

func maskOneDriverConfigStrings(d *config.Driver) {
	if d == nil || d.Config == nil {
		return
	}
	cp := make(map[string]any, len(d.Config))
	for k, v := range d.Config {
		if s, ok := v.(string); ok && s != "" {
			cp[k] = maskedPlaceholder
		} else {
			cp[k] = v
		}
	}
	d.Config = cp
}

func restoreAllBlankDriverConfigStrings(incoming, existing *config.Config) {
	if incoming == nil || existing == nil {
		return
	}
	for i := range incoming.Drivers {
		restoreOneDriverBlankStrings(&incoming.Drivers[i], existing)
	}
}

func restoreOneDriverBlankStrings(incoming *config.Driver, existing *config.Config) {
	if incoming == nil || existing == nil {
		return
	}
	var ed *config.Driver
	for j := range existing.Drivers {
		if existing.Drivers[j].Name == incoming.Name {
			ed = &existing.Drivers[j]
			break
		}
	}
	if ed == nil || ed.Config == nil {
		return
	}
	if incoming.Config == nil {
		incoming.Config = map[string]any{}
	}
	for k, existingV := range ed.Config {
		existingS, ok := existingV.(string)
		if !ok || existingS == "" {
			continue
		}
		incomingV, hasI := incoming.Config[k]
		incomingS, _ := incomingV.(string)
		if !hasI || incomingS == "" || incomingS == maskedPlaceholder {
			incoming.Config[k] = existingS
		}
	}
}

// restoreDriverConfigSecrets is the symmetric POST-side step: for each
// driver, any catalog-declared secret value the UI sent back as the
// masked placeholder OR as an empty string (with a non-empty existing
// value) gets restored from `existing`. Without this, blanking the
// password input in the Settings tab would clobber the saved token.
func restoreDriverConfigSecrets(incoming, existing *config.Config, secretsByLua map[string][]string) {
	if incoming == nil || existing == nil {
		return
	}
	if secretsByLua == nil {
		restoreAllBlankDriverConfigStrings(incoming, existing)
		return
	}
	for i := range incoming.Drivers {
		keys, known := secretsByLua[incoming.Drivers[i].Lua]
		if !known {
			restoreOneDriverBlankStrings(&incoming.Drivers[i], existing)
			continue
		}
		// Match the existing driver by Name (same key PreserveMaskedSecrets uses).
		var ed *config.Driver
		for j := range existing.Drivers {
			if existing.Drivers[j].Name == incoming.Drivers[i].Name {
				ed = &existing.Drivers[j]
				break
			}
		}
		if ed == nil || ed.Config == nil {
			continue
		}
		if incoming.Drivers[i].Config == nil {
			incoming.Drivers[i].Config = map[string]any{}
		}
		for k, existingV := range ed.Config {
			if !isDriverSecretKey(k, keys) {
				continue
			}
			existingS, _ := existingV.(string)
			if existingS == "" {
				continue
			}
			incomingV, hasI := incoming.Drivers[i].Config[k]
			incomingS, _ := incomingV.(string)
			if !hasI || incomingS == "" || incomingS == maskedPlaceholder {
				incoming.Drivers[i].Config[k] = existingS
			}
		}
	}
}

func (s *Server) handlePostConfig(w http.ResponseWriter, r *http.Request) {
	s.handlePostConfigWith(w, r, false, s.deps.SaveConfig, nil)
}

func (s *Server) handlePostConfigWith(w http.ResponseWriter, r *http.Request, reviewed bool, save func(string, *config.Config) error, saved func(*config.Config, []string)) {
	s.configWriteMu.Lock()
	defer s.configWriteMu.Unlock()
	var posted struct {
		config.Config
		AppLink json.RawMessage `json:"app_link"`
	}
	if err := readSettingsJSON(r, &posted); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid config: " + err.Error()})
		return
	}
	newCfg := posted.Config
	if err := newCfg.DecodeDriverNumbers(); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid config: " + err.Error()})
		return
	}
	if posted.AppLink != nil {
		if bytes.Equal(bytes.TrimSpace(posted.AppLink), []byte("null")) {
			newCfg.AppLink = &config.AppLink{Enabled: false}
		} else if err := json.Unmarshal(posted.AppLink, &newCfg.AppLink); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid config: app_link: " + err.Error()})
			return
		}
	}
	if !reviewed && newCfg.EVCharger != nil && newCfg.EVCharger.Password == maskedPlaceholder {
		newCfg.EVCharger.Password = ""
	}
	// Preserve secrets the UI sent back as empty (masked) values.
	s.deps.CfgMu.RLock()
	if match := r.Header.Get("If-Match"); match != "" && match != configETag(s.deps.Cfg.Revision) {
		s.deps.CfgMu.RUnlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Settings changed. Close and reopen Settings before saving."})
		return
	}
	if reviewed {
		// Setup already resolved masks against the draft's stable owners.
		// Only private runtime state comes from the live configuration here.
		newCfg.ConfigDatabase = s.deps.Cfg.ConfigDatabase
		newCfg.Revision = s.deps.Cfg.Revision
		newCfg.LANPasswordHash = s.deps.Cfg.LANPasswordHash
		newCfg.ModbusProxyWriteOwners = s.deps.Cfg.ModbusProxyWriteOwners
	} else {
		newCfg.PreserveMaskedSecrets(s.deps.Cfg)
		// Restore catalog-declared driver secrets (api_token etc.) the UI
		// returned as maskedPlaceholder or empty. Same semantics as
		// PreserveMaskedSecrets but scoped to keys the driver itself
		// declared via DRIVER.config_secrets — keeps config-package
		// catalog-agnostic.
		restoreDriverConfigSecrets(&newCfg, s.deps.Cfg, s.driverSecretKeys())
		// A reviewed draft must save exactly as reviewed; the next load
		// fills its unset timings instead.
		newCfg.Site.FillUnsetTimings()
	}
	s.deps.CfgMu.RUnlock()

	if err := newCfg.Validate(); err != nil {
		writeJSON(w, 400, map[string]string{"error": "validation: " + err.Error()})
		return
	}
	// API input carries portable paths, while the registry and file watcher
	// use resolved paths. Resolve before comparing or applying so an unrelated
	// settings edit cannot restart every driver with a missing relative file.
	newCfg.ResolveDriverPaths(filepath.Dir(s.deps.ConfigPath))
	// Diff against the live config BEFORE we mutate the shared pointer —
	// otherwise the comparison would always come back empty.
	s.deps.CfgMu.RLock()
	oldCfg := *s.deps.Cfg
	s.deps.CfgMu.RUnlock()
	if s.deps.SetupRuntimeMeasurementOnly != nil && !s.deps.SetupRuntimeMeasurementOnly() && !(newCfg.Fuse.MaxAmps > 0) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "Keep a positive main fuse while control is active. Save measurement mode, restart, then change unknown connection values."})
		return
	}
	if oldCfg.MeasurementOnly() && !newCfg.MeasurementOnly() {
		if s.deps.SetupControlReady == nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "Live commissioning check is unavailable; keep measurement mode on."})
			return
		}
		if err := s.deps.SetupControlReady(&newCfg); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
	}
	// The house-password flag only moves through POST /api/auth/password.
	// A whole-document save must not turn the lock on (or off) by itself.
	newCfg.API.LANAuth = oldCfg.API.LANAuth
	// Turning the app link off cuts every paired phone off, so it changes
	// who has access. The route also carries every ordinary setting, which
	// stays open, so it takes no Access mark and asks here instead.
	if oldCfg.AppLink.On() && !newCfg.AppLink.On() && s.signInNeeded(w, r) {
		return
	}
	restartReasons := config.RestartRequiredFor(&oldCfg, &newCfg)

	// Persist atomically (Password has yaml:"-" so it won't appear in YAML)
	if err := save(s.deps.ConfigPath, &newCfg); err != nil {
		var denied *setupAccessError
		if errors.As(err, &denied) {
			writeJSON(w, denied.status, map[string]string{"error": denied.Error()})
			return
		}
		status := http.StatusInternalServerError
		if errors.Is(err, config.ErrReviewedConfigChanged) {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"error": "save failed: " + err.Error()})
		return
	}
	// Apply the committed config through the same path as all Settings writers.
	configreload.Apply(s.deps.CfgMu, s.deps.Cfg, s.deps.CtrlMu, s.deps.Ctrl,
		&newCfg, s.deps.ConfigApplier)
	if s.deps.ConfigApplier == nil && s.deps.Registry != nil {
		// Minimal embeddings without main.go's callback still need the
		// new driver set running.
		s.deps.Registry.Reload(r.Context(), newCfg.Drivers, newCfg.Site.TroubleshootingMode)
	}
	w.Header().Set("ETag", configETag(newCfg.Revision))
	slog.Info("config updated via API", "restart_required", len(restartReasons) > 0)
	if restartReasons == nil {
		restartReasons = []string{}
	}
	if saved != nil {
		saved(&newCfg, restartReasons)
		return
	}
	writeJSON(w, 200, map[string]any{
		"status":           "ok",
		"restart_required": len(restartReasons) > 0,
		"restart_reasons":  restartReasons,
		"warnings":         newCfg.LoadpointWarnings,
		"fixed_chargers":   newCfg.FixedChargers(),
		"loadpoints":       newCfg.Loadpoints,
	})
}

// ---- /api/mode ----

func (s *Server) handleGetMode(w http.ResponseWriter, r *http.Request) {
	s.deps.CtrlMu.Lock()
	defer s.deps.CtrlMu.Unlock()
	writeJSON(w, 200, map[string]any{
		"mode":          s.deps.Ctrl.Mode,
		"grid_target_w": s.deps.Ctrl.GridTargetW,
	})
}

func (s *Server) handleSetMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	m := control.Mode(req.Mode)
	// Validate against the canonical mode list. control.AllModes is the
	// single source of truth — the same list the HA discovery `select`
	// options derive from — so the validator and the HA bridge can't drift.
	if !control.IsValidMode(m) {
		writeJSON(w, 400, map[string]string{"error": "unknown mode: " + req.Mode})
		return
	}
	// Whether the battery may sell is stored before ApplyMode drops the hold
	// that stands, so an agent's hold set right after reads the new word.
	if s.deps.PlannerPrefs != nil && s.deps.State != nil {
		s.deps.PlannerPrefs.ApplyExportFromMode(req.Mode, s.deps.State.SaveConfig)
	}
	// control.ApplyMode is the one door into a mode change: it drops any
	// active manual hold and resets the PI integrator along with setting the
	// mode. See its comment for what leaving either out has already cost.
	s.deps.CtrlMu.Lock()
	applyErr := s.deps.Ctrl.ApplyMode(m)
	s.deps.CtrlMu.Unlock()
	if applyErr != nil {
		writeJSON(w, 400, map[string]string{"error": applyErr.Error()})
		return
	}
	if err := s.deps.State.SaveConfig("mode", req.Mode); err != nil {
		slog.Warn("failed to persist mode", "err", err)
	}
	// Propagate to MPC if switching to a planner mode and request a
	// background replan. control.PlannerMPCMode is the single source of the
	// ModePlanner* → mpc.Mode mapping; ok is false for non-planner modes (and
	// for any planner mode that hasn't been wired into the mapping), so an
	// unmapped mode skips the MPC push instead of silently coercing it to the
	// zero-value mpc.Mode("").
	if mm, ok := control.PlannerMPCMode(m); ok && s.deps.MPC != nil {
		s.deps.MPC.SetMode(mm)
	}
	writeJSON(w, 200, map[string]string{"status": "ok", "mode": req.Mode})
}

// ---- /api/target ----

func (s *Server) handleSetTarget(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GridTargetW float64 `json:"grid_target_w"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := s.applyLimits(appproto.SiteLimits{GridTargetW: &req.GridTargetW}); err != nil {
		writeControlRefusal(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "grid_target_w": req.GridTargetW})
}

// ---- /api/peak_limit ----
//
// Peak-shaving mode's import threshold. Validated against the site's
// fuse — a limit above the breaker can never bind, and a negative one
// would order export. See control.State.SetPeakLimit for the rules and
// why 0 stays a real threshold here rather than "disabled".
func (s *Server) handleSetPeakLimit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PeakLimitW float64 `json:"peak_limit_w"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := s.applyLimits(appproto.SiteLimits{PeakLimitW: &req.PeakLimitW}); err != nil {
		writeControlRefusal(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "peak_limit_w": req.PeakLimitW})
}

// ---- /api/peak_import_ceiling ----
//
// Import ceiling on each clock hour's mean import, in every mode. Default
// 0 = disabled. When > 0, dispatch's import-side clamps (joint EV/battery
// allocator, applyFuseGuard import branch, forceFuseDischarge, the EV hard
// limit) use the tighter of the fuse and the hour's import limit.
// Persisted in state.db so the operator's tariff stays armed across
// restarts. See control.State.PeakImportCeilingW.
func (s *Server) handleSetPeakImportCeiling(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PeakImportCeilingW float64 `json:"peak_import_ceiling_w"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := s.applyLimits(appproto.SiteLimits{ImportCeilingW: &req.PeakImportCeilingW}); err != nil {
		writeControlRefusal(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "peak_import_ceiling_w": req.PeakImportCeilingW})
}

// peakImportCeilingLastKey holds the last import ceiling that was on.
const peakImportCeilingLastKey = "peak_import_ceiling_last_w"

// peakImportCeilingLastW is the ceiling switching on applies: the current one
// while on, else the last one that was on. Nil when none ever was.
func (s *Server) peakImportCeilingLastW(currentW float64) *float64 {
	if currentW > 0 {
		return &currentW
	}
	if s.deps.State == nil {
		return nil
	}
	v, ok := s.deps.State.LoadConfig(peakImportCeilingLastKey)
	if !ok {
		return nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return nil
	}
	return &f
}

// ---- /api/ev_charging ----

func (s *Server) handleSetEVCharging(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PowerW float64 `json:"power_w"`
		Active bool    `json:"active"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.deps.CtrlMu.Lock()
	s.deps.Ctrl.SetManualEVCharging(req.PowerW, req.Active)
	s.deps.CtrlMu.Unlock()
	writeJSON(w, 200, map[string]any{"status": "ok", "ev_charging_w": req.PowerW})
}

// ---- /api/battery_covers_ev ----
//
// When enabled, dispatch skips its usual subtraction of EVChargingW from
// the meter reading so batteries discharge into the EV. Default off
// preserves the traditional "battery never feeds the car" behaviour.
// See control.State.BatteryCoversEV for the full rationale.
func (s *Server) handleSetBatteryCoversEV(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.deps.CtrlMu.Lock()
	s.deps.Ctrl.BatteryCoversEV = req.Enabled
	s.deps.CtrlMu.Unlock()
	if s.deps.State != nil {
		val := "false"
		if req.Enabled {
			val = "true"
		}
		_ = s.deps.State.SaveConfig("battery_covers_ev", val)
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "battery_covers_ev": req.Enabled})
}

// ---- /api/drivers ----

func (s *Server) handleDrivers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.deps.Tel.AllHealth())
}

// GET /api/drivers/catalog — list of available drivers from the
// drivers/ directory, parsed from each .lua file's DRIVER metadata.
// Used by the Settings UI to offer an "Add from catalog" dropdown.
func (s *Server) handleDriversCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.driverCatalogReply())
}

func (s *Server) driverCatalogReply() map[string]any {
	// Default is next to the config file; overridable via -drivers for
	// deployments (Docker) where drivers live in the image, not the data volume.
	dir := s.deps.DriverDir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(s.deps.ConfigPath), "drivers")
	}
	managedDir := ""
	if s.deps.DriverRepository != nil {
		managedDir = s.deps.DriverRepository.EffectiveDir()
	}
	// Local override > owner's selected signed driver > the release's own driver.
	entries, err := drivers.LoadCatalogSources(
		drivers.CatalogSource{Dir: s.deps.UserDriverDir, Source: "local"},
		drivers.CatalogSource{Dir: managedDir, Source: "managed"},
		drivers.CatalogSource{Dir: dir, Source: "bundled"},
	)
	if err != nil {
		return map[string]any{"path": dir, "entries": []any{}, "error": err.Error()}
	}
	if s.deps.DriverRepository != nil {
		entries = s.deps.DriverRepository.EnrichCatalog(entries)
	}
	// A configured driver runs the file its resolved path names. Matching
	// by file name would credit a catalog entry with an operator's file of
	// the same name kept elsewhere.
	if s.deps.Cfg != nil && s.deps.CfgMu != nil {
		sourceDirs := map[string]string{"local": s.deps.UserDriverDir, "managed": managedDir, "bundled": dir}
		usedBy := make(map[string][]string)
		s.deps.CfgMu.RLock()
		for _, d := range s.deps.Cfg.Drivers {
			if !d.Disabled && d.Lua != "" {
				usedBy[filepath.Clean(d.Lua)] = append(usedBy[filepath.Clean(d.Lua)], d.Name)
			}
		}
		s.deps.CfgMu.RUnlock()
		for i := range entries {
			root := sourceDirs[entries[i].Source]
			if root == "" {
				continue
			}
			rel := filepath.FromSlash(strings.TrimPrefix(entries[i].Path, "drivers/"))
			entries[i].UsedBy = usedBy[filepath.Clean(filepath.Join(root, rel))]
		}
	}
	for i := range entries {
		if entries[i].Source != "managed" && entries[i].Source != "local" {
			continue
		}
		rel := strings.TrimPrefix(entries[i].Path, "drivers/")
		if release, err := drivers.ParseCatalogFile(filepath.Join(dir, filepath.FromSlash(rel))); err == nil {
			entries[i].ReleaseVersion = release.Version
		}
		if entries[i].Source == "managed" && s.deps.DriverRepository != nil {
			entries[i].Chosen = s.deps.DriverRepository.Chosen(entries[i].Path, entries[i].Version)
		}
	}
	// How many run each version, from one and up. A driver is a driver: the
	// count is all this says about it. An operator's own file is not in it.
	counts := s.deps.DriverUsage.Counts(context.Background())
	if counts != nil {
		for i := range entries {
			if entries[i].Source == "local" {
				continue
			}
			n := counts[strings.TrimSuffix(entries[i].Filename, ".lua")+"@"+entries[i].Version]
			entries[i].RunBy = &n
		}
	}
	return map[string]any{"path": dir, "entries": entries, "run_by": counts}
}

// POST /api/drivers/{name}/restart — stop + re-add the driver so it
// re-runs driver_init. Useful to force a cloud driver to re-authenticate
// after you've updated credentials without restarting the whole process.
func (s *Server) handleDriverRestart(w http.ResponseWriter, r *http.Request) {
	if s.deps.Registry == nil {
		writeJSON(w, 503, map[string]string{"error": "registry unavailable"})
		return
	}
	name := r.PathValue("name")
	if name == "" {
		writeJSON(w, 400, map[string]string{"error": "missing driver name"})
		return
	}
	// Look up the latest config from the in-memory cfg so the restart
	// picks up anything the UI just changed (e.g. a new EV password
	// injected from state.db on config POST).
	s.deps.CfgMu.RLock()
	var cfg *config.Driver
	for i := range s.deps.Cfg.Drivers {
		if s.deps.Cfg.Drivers[i].Name == name {
			c := s.deps.Cfg.Drivers[i]
			cfg = &c
			break
		}
	}
	s.deps.CfgMu.RUnlock()
	if cfg == nil {
		// Fall back to whatever the registry has — still lets you restart
		// a driver that isn't in cfg.yaml (e.g. injected EV charger).
		if err := s.deps.Registry.RestartByName(r.Context(), name); err != nil {
			writeJSON(w, 404, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "restarted", "source": "registry"})
		return
	}
	if err := s.restartDriverWithBatterySoCBounds(r.Context(), *cfg); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"status": "restarted", "source": "config"})
}

// POST /api/drivers/{name}/disable — set the Disabled flag in the
// config and persist, stopping the running driver. Survives restarts.
func (s *Server) handleDriverDisable(w http.ResponseWriter, r *http.Request) {
	s.setDriverDisabled(w, r, true)
}

// POST /api/drivers/{name}/enable — clear the Disabled flag and spawn
// the driver (if it's not already running).
func (s *Server) handleDriverEnable(w http.ResponseWriter, r *http.Request) {
	s.setDriverDisabled(w, r, false)
}

func (s *Server) setDriverDisabled(w http.ResponseWriter, r *http.Request, disabled bool) {
	if s.deps.Registry == nil {
		writeJSON(w, 503, map[string]string{"error": "registry unavailable"})
		return
	}
	name := r.PathValue("name")
	if name == "" {
		writeJSON(w, 400, map[string]string{"error": "missing driver name"})
		return
	}
	s.configWriteMu.Lock()
	defer s.configWriteMu.Unlock()
	s.deps.CfgMu.RLock()
	cfgCopy := *s.deps.Cfg
	cfgCopy.Drivers = append([]config.Driver(nil), s.deps.Cfg.Drivers...)
	s.deps.CfgMu.RUnlock()
	found := false
	for i := range cfgCopy.Drivers {
		if cfgCopy.Drivers[i].Name == name {
			cfgCopy.Drivers[i].Disabled = disabled
			found = true
			break
		}
	}
	if !found {
		writeJSON(w, 404, map[string]string{"error": "driver not found in config"})
		return
	}
	if err := s.deps.SaveConfig(s.deps.ConfigPath, &cfgCopy); err != nil {
		writeJSON(w, 500, map[string]string{"error": "save failed: " + err.Error()})
		return
	}
	configreload.Apply(s.deps.CfgMu, s.deps.Cfg, s.deps.CtrlMu, s.deps.Ctrl, &cfgCopy, s.deps.ConfigApplier)
	if s.deps.ConfigApplier == nil {
		s.deps.Registry.Reload(r.Context(), cfgCopy.Drivers, cfgCopy.Site.TroubleshootingMode)
	}

	action := "disabled"
	if !disabled {
		action = "enabled"
	}
	writeJSON(w, 200, map[string]string{"status": action, "driver": name})
}

// GET /api/ha/status — is the HA MQTT bridge connected?
// Used by the Settings UI to show a live connection indicator
// instead of silently relying on "it's saved".
func (s *Server) handleHAStatus(w http.ResponseWriter, r *http.Request) {
	var bridge *ha.Bridge
	if s.deps.HA != nil {
		bridge = s.deps.HA()
	}
	enabled := bridge != nil
	broker := ""
	if s.deps.Cfg != nil {
		if s.deps.CfgMu != nil {
			s.deps.CfgMu.RLock()
		}
		if cfg := s.deps.Cfg.HomeAssistant; cfg != nil {
			enabled = cfg.Enabled
			switch {
			case s.deps.HABroker != nil:
				broker = s.deps.HABroker(cfg)
			case cfg.Broker != "":
				broker = fmt.Sprintf("%s:%d", cfg.Broker, cfg.Port)
			}
		} else {
			enabled = false
		}
		if s.deps.CfgMu != nil {
			s.deps.CfgMu.RUnlock()
		}
	}
	if !enabled {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	if bridge == nil {
		writeJSON(w, 200, map[string]any{
			"enabled":   true,
			"connected": false,
			"broker":    broker,
		})
		return
	}
	writeJSON(w, 200, map[string]any{
		"enabled":           true,
		"connected":         bridge.IsConnected(),
		"broker":            bridge.BrokerAddr(),
		"last_publish_ms":   bridge.LastPublishMs(),
		"sensors_announced": bridge.SensorsAnnounced(),
	})
}

// ---- /api/battery_models ----

func (s *Server) handleGetModels(w http.ResponseWriter, r *http.Request) {
	s.deps.ModelsMu.Lock()
	defer s.deps.ModelsMu.Unlock()
	out := make(map[string]any, len(s.deps.Models))
	for name, m := range s.deps.Models {
		out[name] = map[string]any{
			"tau_s":                 m.TimeConstantS(s.deps.DtS),
			"gain":                  m.SteadyStateGain(),
			"deadband_w":            m.DeadbandW,
			"n_samples":             m.NSamples,
			"confidence":            m.Confidence(),
			"health_score":          m.HealthScore(),
			"health_drift_per_day":  m.HealthDriftPerDay(),
			"baseline_gain":         m.BaselineGain,
			"baseline_tau_s":        m.BaselineTauS,
			"last_calibrated_ts_ms": m.LastCalibrated,
			"last_updated_ts_ms":    m.LastUpdatedMs,
			"max_charge_curve":      m.MaxChargeCurve,
			"max_discharge_curve":   m.MaxDischargeCurve,
			"a":                     m.A,
			"b":                     m.B,
			// What the battery has shown it can do when short of an order.
			"plateaus": m.Plateaus.View(),
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleResetModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Battery string `json:"battery"`
		All     bool   `json:"all"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.deps.ModelsMu.Lock()
	var reset []string
	if req.All {
		for name := range s.deps.Models {
			s.deps.Models[name] = battery.New(name)
			reset = append(reset, name)
		}
	} else if req.Battery != "" {
		if _, ok := s.deps.Models[req.Battery]; !ok {
			s.deps.ModelsMu.Unlock()
			writeJSON(w, 404, map[string]string{"error": "battery not found: " + req.Battery})
			return
		}
		s.deps.Models[req.Battery] = battery.New(req.Battery)
		reset = append(reset, req.Battery)
	} else {
		s.deps.ModelsMu.Unlock()
		writeJSON(w, 400, map[string]string{"error": "provide 'battery' or 'all'"})
		return
	}
	// Queue while the model lock still orders this reset against training.
	// Disk work and the acknowledgement wait never hold ModelsMu.
	snapshots := map[string]string{}
	var saveErr error
	for _, name := range reset {
		if m, ok := s.deps.Models[name]; ok {
			if data, err := json.Marshal(m); err == nil {
				snapshots[name] = string(data)
				if s.deps.ModelWrites != nil {
					key := name
					if s.deps.BatteryIdentity != nil {
						if id, ok := s.deps.BatteryIdentity(name); ok {
							key = id
						}
					}
					if err := s.deps.ModelWrites.SaveConfig(key, string(data)); err != nil && !errors.Is(err, state.ErrWritePending) {
						saveErr = err
					}
				}
			}
		}
	}
	s.deps.ModelsMu.Unlock()
	if s.deps.ModelWrites != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.deps.ModelWrites.Flush(ctx); err != nil {
			saveErr = err
		}
	} else {
		for name, data := range snapshots {
			if err := s.deps.State.SaveBatteryModel(name, data); err != nil {
				saveErr = err
			}
		}
	}
	if saveErr != nil {
		writeJSON(w, 503, map[string]string{"error": "Models reset in memory, but FTW could not confirm they were saved."})
		return
	}
	writeJSON(w, 200, map[string]any{"reset": reset})
}

// ---- /api/self_tune/* ----

func (s *Server) handleSelfTuneStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Batteries []string `json:"batteries"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := s.checkSelfTune(req.Batteries); err != nil {
		writeControlRefusal(w, err)
		return
	}
	if err := s.startSelfTune(req.Batteries); err != nil {
		writeControlRefusal(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"status": "started", "batteries": req.Batteries})
}

func (s *Server) handleSelfTuneStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.deps.SelfTune.Status())
}

func (s *Server) handleSelfTuneCancel(w http.ResponseWriter, r *http.Request) {
	s.deps.SelfTune.Cancel()
	slog.Info("self-tune cancelled")
	writeJSON(w, 200, map[string]string{"status": "cancelled"})
}

// ---- /api/history ----

// historyMaxPoints bounds the rows one /api/history or /api/series read
// asks for. It is the bucket budget /api/energy/history already uses.
const historyMaxPoints = energyHistoryMaxBuckets

// parseHistoryPoints reads ?points=. Omitted gives dflt. A larger value is
// clamped to historyMaxPoints, so a client that asks for more still gets an
// answer, at a coarser step. A value that is not a whole number, or is
// negative, is refused.
func parseHistoryPoints(r *http.Request, dflt int) (int, error) {
	raw := r.URL.Query().Get("points")
	if raw == "" {
		return dflt, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("points must be a whole number, 0 or more")
	}
	return min(n, historyMaxPoints), nil
}

// handleHistory returns time-series points from state DB.
// Query params: range=5m|15m|1h|6h|24h|3d, points=N (0 or omitted: 200;
// at most historyMaxPoints)
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	rangeStr := r.URL.Query().Get("range")
	if rangeStr == "" {
		rangeStr = "5m"
	}
	points, err := parseHistoryPoints(r, 200)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if points == 0 {
		points = 200
	}

	windowMs := parseRange(rangeStr)
	nowMs := time.Now().UnixMilli()
	since := nowMs - windowMs
	rows, err := s.deps.State.LoadHistoryContext(r.Context(), since, nowMs, points)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		// Row.JSON is a blob from record_history; deserialize if valid
		var inner map[string]any
		if row.JSON != "" {
			_ = json.Unmarshal([]byte(row.JSON), &inner)
		}
		if inner == nil {
			inner = map[string]any{}
		}
		inner["ts"] = row.TsMs
		// Fill from flat columns for charting
		inner["grid_w"] = row.Missing.Value(state.MissingGrid, row.GridW)
		inner["pv_w"] = row.Missing.Value(state.MissingPV, row.PVW)
		inner["bat_w"] = row.Missing.Value(state.MissingBattery, row.BatW)
		inner["load_w"] = row.Missing.Value(state.MissingLoad, row.LoadW)
		inner["bat_soc"] = row.Missing.Value(state.MissingSoC, row.BatSoC)
		inner["load_house_w"] = inner["load_w"]
		for field, flag := range map[string]state.HistoryMissing{"ev_w": state.MissingEV, "v2x_w": state.MissingV2X} {
			if row.Missing&flag != 0 {
				inner[field] = nil
			}
		}
		inner["history_quality"] = row.Missing.Quality()
		inner["n"] = row.N
		inner["resolution_ms"] = row.ResolutionMS
		inner["first_ms"] = row.FirstMS
		inner["detail_ts"] = row.TsMs
		items = append(items, inner)
	}
	writeJSON(w, 200, map[string]any{"items": items, "range": rangeStr})
}

func parseRange(s string) int64 {
	switch s {
	case "5m":
		return 5 * 60 * 1000
	case "15m":
		return 15 * 60 * 1000
	case "1h":
		return 60 * 60 * 1000
	case "6h":
		return 6 * 60 * 60 * 1000
	case "24h":
		return 24 * 60 * 60 * 1000
	case "48h":
		return 48 * 60 * 60 * 1000
	case "3d":
		return 3 * 24 * 60 * 60 * 1000
	}
	// Generic "<N><unit>" (m/h/d/w/y) so charts + energy-period windows can ask
	// for longer spans (e.g. 30d for the month temp graph, 366d for "this year"
	// energy). Capped at 2 years to bound the TS-DB scan.
	if len(s) >= 2 {
		if n, err := strconv.Atoi(s[:len(s)-1]); err == nil && n > 0 {
			var mult int64
			switch s[len(s)-1] {
			case 'm':
				mult = 60 * 1000
			case 'h':
				mult = 60 * 60 * 1000
			case 'd':
				mult = 24 * 60 * 60 * 1000
			case 'w':
				mult = 7 * 24 * 60 * 60 * 1000
			case 'y':
				mult = 365 * 24 * 60 * 60 * 1000
			}
			if mult > 0 {
				maxMs := int64(2) * 365 * 24 * 60 * 60 * 1000
				// Cap before multiplication so an attacker-controlled, very large
				// N cannot overflow int64 and turn the requested window negative.
				if int64(n) > maxMs/mult {
					return maxMs
				}
				return int64(n) * mult
			}
		}
	}
	return 5 * 60 * 1000
}

// ---- /api/energy/daily ----
//
// Query params: days=N (default 7, capped at 90)
// Response: {"days": [{"day":"YYYY-MM-DD","import_wh":..., "export_wh":...,
//
//	"pv_wh":..., "bat_charged_wh":..., "bat_discharged_wh":...,
//	"load_wh":...}], "tz": "Europe/Stockholm"}
//
// Buckets are local-day. Today is the last entry. Mirrors the integration
// loop in handleStatus's energy-today block — same site convention, same
// W*dt math — but per local day across the requested range. Designed for
// the dashboard's history cards (Imported / Consumed / Exported).
func (s *Server) handleEnergyDaily(w http.ResponseWriter, r *http.Request) {
	if s.deps.State == nil {
		writeJSON(w, 200, map[string]any{"days": []any{}})
		return
	}
	now := time.Now()
	processLoc := now.Location()
	todayMidnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, processLoc)
	// month=YYYY-MM selects the box's calendar month and takes precedence over days.
	month := r.URL.Query().Get("month")
	days := 7
	if month != "" {
		boxLoc, err := time.LoadLocation(localzone.Name())
		if err != nil {
			http.Error(w, "configured timezone is unavailable", http.StatusInternalServerError)
			return
		}
		now = now.In(boxLoc)
		nowYear, nowMonth, nowDay := now.Date()
		todayMidnight = time.Date(nowYear, nowMonth, nowDay, 0, 0, 0, 0, boxLoc)
		start, end, err := calendarMonthBounds(month, now)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// The loop below walks backwards from an inclusive day boundary.
		if start.Year() == nowYear && start.Month() == nowMonth {
			days = nowDay
		} else {
			todayMidnight = end.AddDate(0, 0, -1)
			days = start.AddDate(0, 1, -1).Day()
		}
	}
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && month == "" {
			days = n
		}
	}
	if days > 90 {
		days = 90
	}
	sourceThrough, sourceMode, err := s.deps.State.HistorySourceProgress(r.Context())
	if err != nil {
		http.Error(w, "history load failed", http.StatusInternalServerError)
		return
	}

	// Walk day-by-day: past days hit the immutable-day cache, today always
	// recomputes (in-progress). Each cache miss / today fire is one SQL
	// round-trip that returns a single pre-integrated row — no raw samples
	// shipped to Go.
	out := make([]map[string]any, 0, days)
	for i := days - 1; i >= 0; i-- {
		dayStart := todayMidnight.AddDate(0, 0, -i)
		dayKey := dayStart.Format("2006-01-02")
		cacheKey := dayKey
		if sourceMode {
			cacheKey += ":source_interval_balance_v1"
		}
		// A bounded balance episode can close just after midnight. Let its
		// final intervals arrive before treating the previous day as immutable.
		cacheReady := dailyEnergyCacheReady(dayStart, now) && (!sourceMode || sourceThrough >= dayStart.AddDate(0, 0, 1).UnixMilli())

		var de state.DayEnergy
		if !cacheReady {
			d, err := s.deps.State.DailyEnergy(dayStart.UnixMilli(), min(now.UnixMilli(), dayStart.AddDate(0, 0, 1).UnixMilli()))
			if err != nil {
				slog.Error("handleEnergyDaily: DailyEnergy failed", "err", err, "day", dayKey)
				http.Error(w, "history load failed", http.StatusInternalServerError)
				return
			}
			de = d
		} else {
			// Two-tier cache: in-memory first, then the persistent
			// energy_daily table. The persistent layer survives
			// restarts — the 2026-05-25 baseline was 25 s for
			// days=30 cold-start because every closed day re-ran a
			// per-day DailyEnergy SQL pass; with the table populated
			// the same query reduces to N PK lookups.
			s.dailyCacheMu.Lock()
			cached, ok := s.dailyCache[cacheKey]
			s.dailyCacheMu.Unlock()
			if ok {
				de = cached
			} else if persisted, present, err := s.deps.State.LoadDailyEnergy(dayKey); err == nil && present {
				de = persisted
				s.dailyCacheMu.Lock()
				s.dailyCache[cacheKey] = de
				s.dailyCacheMu.Unlock()
			} else {
				dayEnd := dayStart.AddDate(0, 0, 1)
				d, err := s.deps.State.DailyEnergy(dayStart.UnixMilli(), dayEnd.UnixMilli())
				if err != nil {
					slog.Error("handleEnergyDaily: DailyEnergy failed", "err", err, "day", dayKey)
					http.Error(w, "history load failed", http.StatusInternalServerError)
					return
				}
				de = d
				s.dailyCacheMu.Lock()
				s.dailyCache[cacheKey] = de
				s.dailyCacheMu.Unlock()
				// Persist for next restart. Closed days only —
				// today is excluded via the isToday branch above.
				// Best-effort: a write failure is logged but not
				// surfaced to the operator since the in-memory
				// cache still serves this request.
				if err := s.deps.State.SaveDailyEnergyForSourceMode(dayKey, de, sourceMode); err != nil {
					slog.Warn("handleEnergyDaily: persist daily aggregate failed", "err", err, "day", dayKey)
				}
			}
		}

		if de.Intervals == 0 {
			de.Missing |= state.MissingPower
		}
		periodEnd := min(now.UnixMilli(), dayStart.AddDate(0, 0, 1).UnixMilli())
		s.dailyCacheMu.Lock()
		coverage, ok := s.dailyCoverage[cacheKey]
		s.dailyCacheMu.Unlock()
		if !ok || !cacheReady {
			coverage, err = s.deps.State.HistoryEnergyCoverage(r.Context(), dayStart.UnixMilli(), periodEnd)
			if err != nil {
				http.Error(w, "history coverage unavailable", http.StatusInternalServerError)
				return
			}
			if cacheReady {
				s.dailyCacheMu.Lock()
				if s.dailyCoverage == nil {
					s.dailyCoverage = make(map[string]int64)
				}
				s.dailyCoverage[cacheKey] = coverage
				s.dailyCacheMu.Unlock()
			}
		}
		out = append(out, map[string]any{
			"coverage_ms":       coverage,
			"period_ms":         periodEnd - dayStart.UnixMilli(),
			"history_quality":   de.Missing.Quality(),
			"day":               dayKey,
			"import_wh":         de.Missing.Value(state.MissingGrid, de.ImportWh),
			"export_wh":         de.Missing.Value(state.MissingGrid, de.ExportWh),
			"pv_wh":             de.Missing.Value(state.MissingPV, de.PVWh),
			"bat_charged_wh":    de.Missing.Value(state.MissingBattery, de.BatChargedWh),
			"bat_discharged_wh": de.Missing.Value(state.MissingBattery, de.BatDischargedWh),
			"load_wh":           de.Missing.Value(state.MissingLoad, de.LoadWh),
		})
	}
	writeJSON(w, 200, map[string]any{"days": out, "tz": localzone.Name()})
}

// ---- /api/prices ----
//
// Query params:
//
//	range=24h|48h|3d  — window starting NOW unless since_ms given
//	since_ms=…        — explicit start
//	until_ms=…        — explicit end (default: now + 48h)
//
// Response: {"zone": "...", "items": [{slot_ts_ms, slot_len_min, spot_ore_kwh, total_ore_kwh, ...}]}
func (s *Server) handlePrices(w http.ResponseWriter, r *http.Request) {
	if s.deps.Prices == nil {
		writeJSON(w, 200, map[string]any{"items": []any{}, "enabled": false})
		return
	}
	q := r.URL.Query()
	nowMs := time.Now().UnixMilli()
	var since, until int64
	since = nowMs - 1*3600*1000  // default 1h lookback
	until = nowMs + 48*3600*1000 // default 48h lookahead
	if v := q.Get("since_ms"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			since = n
		}
	}
	if v := q.Get("until_ms"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			until = n
		}
	}
	if rng := q.Get("range"); rng != "" {
		since = nowMs
		until = nowMs + parseRange(rng)
	}
	rows, err := s.deps.Prices.Load(since, until)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"zone":     s.deps.Prices.Zone,
		"currency": s.deps.Prices.Currency,
		"items":    rows,
		"enabled":  true,
	})
}

// ---- /api/prices/zones ----
//
// The bidding zones a household can pick, with the currency each one is
// billed in. Served from the same table the fetchers use, so the picker
// can't offer a zone the providers don't know.
//
// Response: {"zones": [{code, country, currency, name}]}
func (s *Server) handlePriceZones(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"zones": priceZoneItems()})
}

func priceZoneItems() []map[string]string {
	all := prices.Zones()
	items := make([]map[string]string, 0, len(all))
	for _, z := range all {
		items = append(items, map[string]string{
			"code":     z.Code,
			"country":  z.Country,
			"currency": z.Currency,
			"name":     z.Name(),
		})
	}
	return items
}

// ---- /api/forecast ----
//
// Query params: range=24h|48h|3d (default 48h lookahead).
// Response: {"items": [{slot_ts_ms, cloud_cover_pct, temp_c, pv_w_estimated, ...}]}
func (s *Server) handleForecast(w http.ResponseWriter, r *http.Request) {
	if s.deps.Forecast == nil {
		writeJSON(w, 200, map[string]any{"items": []any{}, "enabled": false})
		return
	}
	q := r.URL.Query()
	nowMs := time.Now().UnixMilli()
	since, until := nowMs-time.Hour.Milliseconds(), nowMs+48*3600*1000
	if rng := q.Get("range"); rng != "" {
		since = nowMs
		until = nowMs + parseRange(rng)
	}
	rows, err := s.deps.Forecast.Load(since, until)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"items": rows, "enabled": true})
}

// ---- MPC planner ----

func (s *Server) mpcDisabledPayload() map[string]any {
	body := map[string]any{"enabled": false}
	if reason := s.mpcUnavailableReason(); reason != "" {
		body["reason"] = reason
	}
	return body
}

func (s *Server) mpcUnavailableReason() string {
	if s.deps.MPC != nil {
		return ""
	}
	var plannerOn bool
	var supportsBatteryless bool
	var priceProvider string
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
	}
	if s.deps.Cfg != nil {
		plannerOn = s.deps.Cfg.Planner != nil && s.deps.Cfg.Planner.Enabled
		supportsBatteryless = s.deps.Cfg.Planner.EngineForBuild(s.deps.Version, runtime.GOOS, runtime.GOARCH) == config.PlannerEngineEnergyplan
		if s.deps.Cfg.Price != nil {
			priceProvider = s.deps.Cfg.Price.Provider
		}
	}
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RUnlock()
	}
	var totalCap float64
	if s.deps.CapMu != nil {
		s.deps.CapMu.RLock()
	}
	for _, capWh := range s.deps.Capacities {
		if capWh > 0 {
			totalCap += capWh
		}
	}
	if s.deps.CapMu != nil {
		s.deps.CapMu.RUnlock()
	}
	return mpc.UnavailableReason(plannerOn, priceProvider, totalCap, supportsBatteryless)
}

func (s *Server) handleMPCPlan(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 200, s.mpcDisabledPayload())
		return
	}
	snapshot := s.deps.MPC.PlanSnapshot()
	plan := snapshot.Plan
	if snapshot.Outdated {
		plan = nil
	}
	meta := map[string]any{
		"last_replan_ms":     snapshot.ReplanAt.UnixMilli(),
		"last_replan_reason": snapshot.Reason,
		"replanning":         snapshot.Pending,
		"outdated":           snapshot.Outdated,
		"error":              snapshot.Error,
		"warnings":           snapshot.Warnings,
	}
	if s.deps.Cfg != nil && s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		warnings := append([]string(nil), s.deps.Cfg.LoadpointWarnings...)
		s.deps.CfgMu.RUnlock()
		for _, warning := range snapshot.Warnings {
			if !slices.Contains(warnings, warning) {
				warnings = append(warnings, warning)
			}
		}
		meta["warnings"] = warnings
	}
	if plan == nil {
		writeJSON(w, 200, map[string]any{"enabled": true, "plan": nil, "meta": meta})
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": true, "plan": plan, "meta": meta})
}

func (s *Server) handleMPCReplan(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 400, map[string]string{"error": "mpc disabled"})
		return
	}
	plan := s.deps.MPC.Replan(r.Context())
	writeJSON(w, 200, map[string]any{"enabled": true, "plan": plan})
}

// handleMPCDiagnose exposes the full per-slot context of the most
// recent Optimize call: inputs (price, PV, load, confidence) joined
// with outputs (battery, grid, SoC, cost, reason) plus the Params the
// DP was parameterized with. Lets operators answer "why did the
// planner decide X at 21:00?" without shelling into the host.
func (s *Server) handleMPCDiagnose(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 200, s.mpcDisabledPayload())
		return
	}
	diag := s.deps.MPC.Diagnose()
	if diag == nil {
		writeJSON(w, 200, map[string]any{"enabled": true, "diagnostic": nil})
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": true, "diagnostic": diag})
}

// handleMPCDiagnoseHistory lists persisted replan snapshots as
// lightweight summaries for the timeline UI. The full per-slot JSON
// blob isn't included — call /api/mpc/diagnose/at?ts=<ms> for that.
//
// Query params:
//
//	since  unix-ms; default "now − 7d"
//	until  unix-ms; default now
//	limit  max rows returned; default 500, cap 5000
//
// Falls back to the cold-storage parquet files when the requested
// window extends beyond DiagnosticsRecentRetention — keeps the UI
// working for year-old incidents without a separate code path.
func (s *Server) handleMPCDiagnoseHistory(w http.ResponseWriter, r *http.Request) {
	if s.deps.State == nil {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	now := time.Now().UnixMilli()
	since := now - 7*24*3600*1000
	until := now
	if v := r.URL.Query().Get("since"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			since = n
		}
	}
	if v := r.URL.Query().Get("until"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			until = n
		}
	}
	limit := 500
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
			if limit > 5000 {
				limit = 5000
			}
		}
	}
	summaries, err := s.deps.State.LoadDiagnosticsInRange(since, until, limit)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	// If the query window extends before the SQLite retention and we
	// have a cold-storage root configured, top up with Parquet. After
	// merging we re-sort newest-first and re-apply the caller's limit
	// so the combined response honours the same contract as the
	// pure-hot path (otherwise cold rows would append at the tail and
	// break the "newest first" promise + could overshoot `limit`).
	coldDir := s.deps.ColdDir
	if coldDir != "" {
		hotCutoff := now - int64(state.DiagnosticsRecentRetention/time.Millisecond)
		if since < hotCutoff {
			coldUntil := hotCutoff
			if until < coldUntil {
				coldUntil = until
			}
			cold, cerr := s.deps.State.LoadDiagnosticsFromParquet(coldDir, since, coldUntil)
			if cerr == nil && len(cold) > 0 {
				summaries = append(summaries, cold...)
				sort.Slice(summaries, func(i, j int) bool {
					return summaries[i].TsMs > summaries[j].TsMs
				})
				if limit > 0 && len(summaries) > limit {
					summaries = summaries[:limit]
				}
			}
		}
	}
	writeJSON(w, 200, map[string]any{
		"enabled":   true,
		"snapshots": summaries,
	})
}

// handleMPCDiagnoseAt returns the snapshot active at ?ts=<ms> — the
// replan whose ts_ms is the largest one ≤ ts. That's the "plan that
// was driving the EMS at that moment" semantics, so a query at 02:07
// returns the 02:00 replan (not the 02:15 one that ran afterward).
// Falls through to Parquet when the hit isn't in the hot table.
func (s *Server) handleMPCDiagnoseAt(w http.ResponseWriter, r *http.Request) {
	if s.deps.State == nil {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	ts, err := strconv.ParseInt(r.URL.Query().Get("ts"), 10, 64)
	if err != nil || ts <= 0 {
		writeJSON(w, 400, map[string]string{"error": "ts (unix ms) required"})
		return
	}
	row, err := s.deps.State.LoadDiagnosticAt(ts)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if row == nil && s.deps.ColdDir != "" {
		row, err = s.deps.State.LoadDiagnosticFullFromParquet(s.deps.ColdDir, ts)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	if row == nil {
		writeJSON(w, 200, map[string]any{"enabled": true, "snapshot": nil})
		return
	}
	// Pass the stored JSON through raw so the client sees the exact
	// mpc.Diagnostic shape it would have gotten from /api/mpc/diagnose.
	// Wrapping in a typed struct would force an unmarshal + remarshal
	// that adds ~1 ms on a 2880-slot snapshot for no benefit.
	payload := map[string]any{
		"ts_ms":          row.TsMs,
		"reason":         row.Reason,
		"zone":           row.Zone,
		"total_cost_ore": row.TotalCostOre,
		"horizon_slots":  row.HorizonSlots,
		"diagnostic":     json.RawMessage(row.JSON),
	}
	writeJSON(w, 200, map[string]any{"enabled": true, "snapshot": payload})
}

// ---- Long-format time-series ----

// handleSeries: GET /api/series?driver=ferroamp&metric=battery_w&range=1h&points=600
// Returns time series for one driver. Useful for the metric browser UI and
// for ML training data exports.
//
// Parameters:
//   - metric: one name, or several comma-separated (battery_w,heatsink_c)
//   - range: relative window ending now (1h, 24h, 30d, ...), OR
//   - since/until: absolute unix-ms bounds (until defaults to now)
//   - points: downsampling budget, at most historyMaxPoints; 0 = stored
//     resolution. Aggregate points carry the bucket envelope: v = avg,
//     min/max = extremes, n = sample count
//   - format=csv: long-format CSV with the same observation metadata instead
//     of JSON — for spreadsheet / ML export
//
// Reads include SQLite and Parquet. resolution_ms, first_ms and last describe
// the stored evidence; bounds do not imply continuous coverage.
func (s *Server) handleSeries(w http.ResponseWriter, r *http.Request) {
	driver := r.URL.Query().Get("driver")
	metricsParam := r.URL.Query().Get("metric")
	if driver == "" || metricsParam == "" {
		writeJSON(w, 400, map[string]string{"error": "driver and metric are required"})
		return
	}
	metrics := strings.Split(metricsParam, ",")

	points, err := parseHistoryPoints(r, 0)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}

	// Window: absolute since/until when given, else relative range.
	now := time.Now().UnixMilli()
	var since, until int64
	rng := r.URL.Query().Get("range")
	if sinceStr := r.URL.Query().Get("since"); sinceStr != "" {
		v, err := strconv.ParseInt(sinceStr, 10, 64)
		if err != nil || v <= 0 {
			writeJSON(w, 400, map[string]string{"error": "since must be unix ms"})
			return
		}
		since, until = v, now
		if untilStr := r.URL.Query().Get("until"); untilStr != "" {
			u, err := strconv.ParseInt(untilStr, 10, 64)
			if err != nil || u < since {
				writeJSON(w, 400, map[string]string{"error": "until must be unix ms >= since"})
				return
			}
			until = u
		}
	} else {
		if rng == "" {
			rng = "1h"
		}
		since, until = now-parseRange(rng), now
	}

	type seriesOut struct {
		Metric string              `json:"metric"`
		Unit   string              `json:"unit,omitempty"`
		Points []state.SeriesPoint `json:"points"`
	}
	units := s.metricUnits()
	all := make([]seriesOut, 0, len(metrics))
	for _, m := range metrics {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		pts, err := s.deps.State.LoadSeriesBucketsOrRawContext(r.Context(), driver, m, since, until, points)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		all = append(all, seriesOut{Metric: m, Unit: units[m], Points: pts})
	}

	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition",
			fmt.Sprintf("attachment; filename=%q", driver+"-series.csv"))
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"ts_ms", "driver", "metric", "v", "min", "max", "n", "resolution_ms", "first_ms", "last"})
		for _, ser := range all {
			for _, p := range ser.Points {
				last := ""
				if p.Last != nil {
					last = strconv.FormatFloat(*p.Last, 'g', -1, 64)
				}
				_ = cw.Write([]string{
					strconv.FormatInt(p.TsMs, 10), driver, ser.Metric,
					strconv.FormatFloat(p.V, 'g', -1, 64),
					strconv.FormatFloat(p.Min, 'g', -1, 64),
					strconv.FormatFloat(p.Max, 'g', -1, 64),
					strconv.FormatInt(p.N, 10),
					strconv.FormatInt(p.ResolutionMS, 10),
					strconv.FormatInt(p.FirstMS, 10), last,
				})
			}
		}
		cw.Flush()
		return
	}

	// Single-metric responses keep the pre-multi-metric shape (existing UI
	// consumers read .points off the top level); each point additionally
	// carries min/max/n now.
	if len(all) == 1 {
		writeJSON(w, 200, map[string]any{
			"driver": driver, "metric": all[0].Metric, "unit": all[0].Unit,
			"range": rng, "since": since, "until": until, "points": all[0].Points,
		})
		return
	}
	writeJSON(w, 200, map[string]any{
		"driver": driver, "range": rng, "since": since, "until": until, "series": all,
	})
}

func (s *Server) metricUnits() map[string]string {
	catalog, err := s.deps.State.MetricsCatalog()
	if err != nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(catalog))
	for _, m := range catalog {
		if m.Unit != "" {
			out[m.Name] = m.Unit
		}
	}
	return out
}

// handleSeriesCatalog: GET /api/series/catalog
// Lists the (driver, metric) tuples that have any samples recorded, plus
// each metric's display unit. UIs use this to enumerate available signals
// for charting / debugging.
func (s *Server) handleSeriesCatalog(w http.ResponseWriter, r *http.Request) {
	drivers, err := s.deps.State.DriverNames()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	metrics, err := s.deps.State.MetricNames()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"drivers": drivers,
		"metrics": metrics,
		"units":   s.metricUnits(),
	})
}

// handleDevices: GET /api/devices
// Returns every registered device with its hardware-stable identity. UIs
// surface this in driver cards (small "SN: ABC" line) and in Settings →
// Devices so the operator can see how each driver is identified.
func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := s.deps.State.AllDevices()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	out := make([]map[string]any, len(devs))
	for i, d := range devs {
		out[i] = map[string]any{
			"device_id":     d.DeviceID,
			"driver_name":   d.DriverName,
			"make":          d.Make,
			"serial":        d.Serial,
			"mac":           d.MAC,
			"endpoint":      d.Endpoint,
			"first_seen_ms": d.FirstSeenMs,
			"last_seen_ms":  d.LastSeenMs,
		}
	}
	writeJSON(w, 200, map[string]any{"devices": out})
}

// ---- network scan ----

// handleScan: GET /api/scan[?fingerprint=1]
// Probes the local network for devices on common energy-protocol ports
// (Modbus 502, MQTT 1883, HTTP 80). Used by Settings → Scan and the
// bootstrap wizard.
//
// With ?fingerprint=1 each discovered Modbus host is additionally probed
// against every Modbus-speaking driver's driver_fingerprint hook, and the
// confirmed matches are attached under each device's `matches` field —
// turning "port 502 is open" into "that's a SolarEdge". Without the flag
// the response is unchanged (matches omitted), so existing callers are
// unaffected. The flag is opt-in because fingerprinting opens a Modbus
// connection per candidate and is materially slower than a bare port scan.
func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	devices, err := scanner.Scan(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if r.URL.Query().Get("fingerprint") != "" {
		writeJSON(w, 200, s.enrichScanWithFingerprints(devices))
		return
	}
	writeJSON(w, 200, devices)
}

// ---- PV digital twin ----

func (s *Server) handlePVModel(w http.ResponseWriter, r *http.Request) {
	if s.deps.PVModel == nil {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	m := s.deps.PVModel.Model()
	rd := s.deps.PVModel.ResidualDiagSnapshot()
	// Single-number "what is the planner doing right now" view: the
	// correction the MPC would apply to a slot 15 min out, after the
	// ramp-off + gates. Saves operators from interpreting mean × ramp
	// themselves.
	now := time.Now()
	currentCorrW := s.deps.PVModel.ResidualCorrect(now, now.Add(15*time.Minute), 0)
	writeJSON(w, 200, map[string]any{
		"enabled":                    true,
		"samples":                    m.Samples,
		"mae_w":                      m.MAE,
		"rel_mae":                    m.RelMAE,
		"rated_w":                    m.RatedW,
		"quality":                    m.Quality(),
		"last_ms":                    m.LastMs,
		"forgetting":                 m.Forgetting,
		"beta":                       m.Beta,
		"pv_residual_correction_w":   currentCorrW,
		"pv_residual_sample_count":   rd.SampleCount,
		"pv_residual_mean_w":         rd.MeanW,
		"pv_residual_std_w":          rd.StdW,
		"pv_residual_window_minutes": rd.WindowMinutes,
		"learning":                   s.forecastLearningStatus("pv"),
	})
}

func (s *Server) handlePVModelReset(w http.ResponseWriter, r *http.Request) {
	s.handleForecastLearningReset(w, r, "pv")
}

// ---- /api/data-sources ----
//
// Where each external data source works, and whether it covers this site.
// Response: {latitude, longitude, sources:[{id, kind, label, area, countries,
// worldwide, requires_key, license, note, covers}]}. `covers` is advisory: for
// a bounded source it is a lat/lon box test, so true means "worth trying".
// False is reliable — that location is definitely not served.
//
// This exists because some sources are regional (every price provider is
// European) and nothing previously said so: a site outside those areas got an
// empty result and no explanation. See #726.
func (s *Server) handleDataSources(w http.ResponseWriter, r *http.Request) {
	var lat, lon float64
	var haveSite bool
	// Weather is an optional config section, so it is nil on a site that has
	// never configured one — which is exactly the site most likely to be
	// looking at this endpoint.
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		if s.deps.Cfg != nil && s.deps.Cfg.Weather != nil {
			lat, lon = s.deps.Cfg.Weather.Latitude, s.deps.Cfg.Weather.Longitude
			haveSite = lat != 0 || lon != 0
		}
		s.deps.CfgMu.RUnlock()
	}

	// An explicit ?lat=&lon= overrides the configured site so the Weather tab
	// can preview coverage for a pin the operator is still dragging around,
	// before they save it.
	if v := r.URL.Query().Get("lat"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			lat, haveSite = f, true
		}
	}
	if v := r.URL.Query().Get("lon"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			lon, haveSite = f, true
		}
	}

	items := make([]map[string]any, 0, len(coverage.All()))
	for _, src := range coverage.All() {
		item := map[string]any{
			"id":           src.ID,
			"kind":         string(src.Kind),
			"label":        src.Label,
			"area":         src.Area,
			"worldwide":    src.Worldwide(),
			"requires_key": src.RequiresKey,
		}
		if len(src.Countries) > 0 {
			item["countries"] = src.Countries
		}
		if src.License != "" {
			item["license"] = src.License
		}
		if src.Note != "" {
			item["note"] = src.Note
		}
		// Without a site location there is nothing to test against, so omit
		// `covers` entirely rather than defaulting it to a misleading true.
		if haveSite {
			item["covers"] = src.Covers(lat, lon)
		}
		items = append(items, item)
	}
	resp := map[string]any{"sources": items}
	if haveSite {
		resp["latitude"], resp["longitude"] = lat, lon
	}
	writeJSON(w, 200, resp)
}

// ---- static ----

// staticContentTypes pins the Content-Type of every asset kind the web tree
// ships. Without it, http.ServeFile asks the operating system's MIME table —
// the registry on Windows — and a host that maps .mjs (or .js) to text/plain
// does not merely mislabel the file: the app sends X-Content-Type-Options:
// nosniff, so the browser is required to refuse it, and the vendored MapLibre
// dies with "failed to fetch dynamically imported module". ES modules are the
// strictest case; the rest are pinned so no asset depends on host state.
var staticContentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
	".svg":  "image/svg+xml",
	".png":  "image/png",
	".jpg":  "image/jpeg",
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/" {
		path = "/index.html"
	}
	if path == "/setup" {
		path = "/setup.html"
	}
	// Prevent path traversal
	clean := filepath.Clean(filepath.Join(s.deps.WebDir, path))
	absWeb, _ := filepath.Abs(s.deps.WebDir)
	absPath, _ := filepath.Abs(clean)
	if !strings.HasPrefix(absPath, absWeb+string(filepath.Separator)) {
		writeJSON(w, 403, map[string]string{"error": "forbidden"})
		return
	}
	// Always-revalidate so version bumps land immediately
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	if ct, ok := staticContentTypes[strings.ToLower(filepath.Ext(clean))]; ok {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeFile(w, r, clean)
}

// GET /api/ev/status — detailed EV charger state for the dashboard modal.
//
// Accepts an optional ?driver= to target a specific charger on multi-EV
// sites. When unset, falls back to the first DerEV reading. A named driver
// that isn't currently reporting telemetry returns 404 so the UI can
// distinguish "charger temporarily offline" from "no EV charger configured".
func (s *Server) handleEVStatus(w http.ResponseWriter, r *http.Request) {
	readings := s.deps.Tel.ReadingsByType(telemetry.DerEV)
	if len(readings) == 0 {
		writeJSON(w, 200, map[string]any{"connected": false})
		return
	}
	rd := readings[0]
	if want := r.URL.Query().Get("driver"); want != "" {
		found := false
		for _, candidate := range readings {
			if candidate.Driver == want {
				rd = candidate
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, 404, map[string]string{"error": "unknown ev driver"})
			return
		}
	}
	resp := map[string]any{
		"driver":  rd.Driver,
		"w":       rd.RawW,
		"updated": rd.UpdatedAt,
	}
	if len(rd.Data) > 0 {
		var data map[string]any
		if err := json.Unmarshal(rd.Data, &data); err == nil {
			for k, v := range data {
				resp[k] = v
			}
		}
	}
	writeJSON(w, 200, resp)
}

// POST /api/ev/command — send a command to the EV charger driver.
//
// Action is validated against an allowlist of known Lua-driver verbs so the
// API doesn't silently 200-OK a typo'd action: the Lua command hook returns
// no value for unknown actions, which looks like success to the registry.
var validEVActions = map[string]bool{
	"ev_start":       true,
	"ev_pause":       true,
	"ev_resume":      true,
	"ev_set_current": true,
}

func (s *Server) handleEVCommand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		Driver string `json:"driver"`
		// ForceOffGrid starts or resumes this one charger while the site
		// is off the grid (offGridForce). Ignored on grid.
		ForceOffGrid bool `json:"force_off_grid"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	if !validEVActions[req.Action] {
		writeJSON(w, 400, map[string]string{"error": "unsupported action"})
		return
	}
	// Validate the request against telemetry (is the driver known?) before
	// checking Registry availability. Request-validation errors (400/404)
	// should win over service-readiness errors (503) so the client can tell
	// "you sent a bad name" apart from "the backend isn't wired up yet".
	if s.deps.Tel == nil {
		writeJSON(w, 503, map[string]string{"error": "telemetry not available"})
		return
	}
	readings := s.deps.Tel.ReadingsByType(telemetry.DerEV)
	if len(readings) == 0 {
		writeJSON(w, 404, map[string]string{"error": "no EV driver active"})
		return
	}
	driverName := readings[0].Driver
	if req.Driver != "" {
		found := false
		for _, rd := range readings {
			if rd.Driver == req.Driver {
				driverName = req.Driver
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, 404, map[string]string{"error": "unknown ev driver"})
			return
		}
	}
	// An OCPP-only site has chargers and no Lua driver behind them, so the
	// registry being absent is not by itself a reason to refuse: EVSend can
	// still deliver. Both missing is.
	if s.deps.Registry == nil && s.deps.EVSend == nil {
		writeJSON(w, 503, map[string]string{"error": "driver registry not available"})
		return
	}
	// Manual Start / Resume / Pause must "stick" against the next
	// dispatch tick — otherwise the controller's MPC-budget check (or
	// surplus-only clamp with no live PV) commands `power_w=0` on the
	// very next 5 s tick and the operator's click looks like a no-op.
	// Solution: set a no-expiry ManualHold on the matched loadpoint
	// before forwarding the action to the driver. Pause clears the
	// hold so the LP reverts to plan / PV-surplus / schedule. Pure
	// driver-targeted actions (ev_set_current) skip the hold path —
	// dispatch uses ev_set_current internally and a sticky hold there
	// would defeat the whole control loop.
	forced := false
	if s.offGridHeld() {
		var ok bool
		if forced, ok = s.offGridEVForce(w, driverName, req.Action, req.ForceOffGrid); !ok {
			return
		}
	}
	if req.Action == "ev_start" || req.Action == "ev_resume" || req.Action == "ev_pause" {
		applyManualEVHold(s.deps, driverName, req.Action)
	}
	if forced {
		if err := s.deps.OffGridForce.ForceOffGrid(driverName); err != nil {
			writeOffGridConflict(w, err.Error())
			return
		}
		slog.Warn("off-grid: operator forced a charge", "driver", driverName, "action", req.Action,
			"warning", offGridForceWarning)
	}
	payload, _ := json.Marshal(map[string]any{"action": req.Action})
	err := s.sendEV(r.Context(), driverName, payload)
	if req.Action == "ev_pause" && s.deps.OffGridForce != nil || forced && err != nil {
		// Pause ends a forced charge: back to the 0 W hold.
		s.deps.OffGridForce.EndOffGridForce(driverName)
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if (req.Action == "ev_start" || req.Action == "ev_resume" || req.Action == "ev_pause") && s.deps.Loadpoints != nil {
		if !s.waitForLoadpointSave(w, r) {
			return
		}
	}
	if forced {
		writeJSON(w, 200, map[string]string{"status": "ok", "reason": "off_grid_forced", "warning": offGridForceWarning})
		return
	}
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// sendEV delivers an EV command, routing an OCPP charge point past the driver
// registry it is not in. Without this an OCPP charger answers telemetry and
// automatic dispatch but refuses every manual control on the dashboard, which
// reads as the charger being broken rather than unrouted.
func (s *Server) sendEV(ctx context.Context, driverName string, payload []byte) error {
	if s.deps.EVSend != nil {
		return s.deps.EVSend(ctx, driverName, payload)
	}
	return s.deps.Registry.Send(ctx, driverName, payload)
}

var validV2XActions = map[string]bool{
	"v2x_set_power": true,
	"v2x_stop":      true,
	"init":          true,
	"deinit":        true,
}

const maxManualV2XPowerW = 50000

func catalogHasCapability(entries []drivers.CatalogEntry, luaPath, capability string) bool {
	base := filepath.Base(luaPath)
	for _, entry := range entries {
		if entry.Path != luaPath && entry.Filename != base && filepath.Base(entry.Path) != base {
			continue
		}
		for _, cap := range entry.Capabilities {
			if cap == capability {
				return true
			}
		}
	}
	return false
}

func (s *Server) configuredV2XDrivers() map[string]bool {
	out := make(map[string]bool)
	if s.deps.Cfg == nil || s.deps.CfgMu == nil {
		return out
	}
	var cfgDrivers []config.Driver
	s.deps.CfgMu.RLock()
	cfgDrivers = append(cfgDrivers, s.deps.Cfg.Drivers...)
	s.deps.CfgMu.RUnlock()
	catalog, _ := drivers.LoadCatalogMulti(s.deps.UserDriverDir, s.managedDriverDir(), s.deps.DriverDir)
	for _, d := range cfgDrivers {
		if d.Disabled || d.Name == "" {
			continue
		}
		if catalogHasCapability(catalog, d.Lua, telemetry.DerV2X.String()) ||
			strings.Contains(strings.ToLower(filepath.Base(d.Lua)), "v2x") {
			out[d.Name] = true
		}
	}
	return out
}

func (s *Server) liveV2XDrivers() map[string]bool {
	out := make(map[string]bool)
	if s.deps.Tel == nil {
		return out
	}
	for _, r := range s.deps.Tel.ReadingsByType(telemetry.DerV2X) {
		h := s.deps.Tel.DriverHealth(r.Driver)
		if h != nil && h.IsOnline() {
			out[r.Driver] = true
		}
	}
	return out
}

func pickV2XDriver(requested string, configured, live map[string]bool) (string, error) {
	if requested != "" {
		if configured[requested] || live[requested] {
			return requested, nil
		}
		return "", fmt.Errorf("unknown v2x driver")
	}
	candidates := make(map[string]bool)
	for name := range configured {
		candidates[name] = true
	}
	for name := range live {
		candidates[name] = true
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no V2X driver configured")
	}
	if len(candidates) > 1 {
		return "", fmt.Errorf("driver is required when multiple V2X drivers exist")
	}
	for name := range candidates {
		return name, nil
	}
	return "", fmt.Errorf("no V2X driver configured")
}

type v2xPolicyTelemetry struct {
	Connected          *bool    `json:"connected"`
	PlugConnected      *bool    `json:"plug_connected"`
	VehicleSoC         *float64 `json:"vehicle_soc"`
	VehicleSoCFract    *float64 `json:"vehicle_soc_fract"`
	CapacityWh         *float64 `json:"capacity_wh"`
	RatedPowerW        *float64 `json:"rated_power_w"`
	ChargePowerMaxW    *float64 `json:"charge_power_max_w"`
	DischargePowerMaxW *float64 `json:"discharge_power_max_w"`
}

func (s *Server) v2xPolicyConfig() *config.V2XPolicy {
	if s.deps == nil || s.deps.Cfg == nil || s.deps.CfgMu == nil {
		return nil
	}
	s.deps.CfgMu.RLock()
	defer s.deps.CfgMu.RUnlock()
	if s.deps.Cfg.V2X == nil {
		return nil
	}
	cp := *s.deps.Cfg.V2X
	return &cp
}

func (s *Server) v2xPolicyStatus(gridW *float64) map[string]any {
	policy := s.v2xPolicyConfig()
	policyOut := config.V2XPolicy{}
	if policy != nil {
		policyOut = *policy
	}

	driversOut := map[string]v2xpolicy.Envelope{}
	if s.deps == nil || s.deps.Tel == nil {
		return map[string]any{
			"policy":  policyOut,
			"drivers": driversOut,
		}
	}

	candidates := s.configuredV2XDrivers()
	for _, r := range s.deps.Tel.ReadingsByType(telemetry.DerV2X) {
		candidates[r.Driver] = true
	}
	if policy != nil && policy.DriverName != "" {
		candidates[policy.DriverName] = true
	}
	for name := range candidates {
		r := s.deps.Tel.Get(name, telemetry.DerV2X)
		driversOut[name] = v2xpolicy.Evaluate(policy, s.v2xSnapshot(name, r, gridW))
	}

	return map[string]any{
		"policy":  policyOut,
		"drivers": driversOut,
	}
}

func (s *Server) v2xSnapshot(name string, r *telemetry.DerReading, gridW *float64) v2xpolicy.Snapshot {
	snap := v2xpolicy.Snapshot{
		Driver: name,
		GridW:  gridW,
		Now:    time.Now(),
	}
	if s.deps != nil && s.deps.Tel != nil {
		if h := s.deps.Tel.DriverHealth(name); h != nil {
			snap.Online = h.IsOnline()
		}
	}
	if r == nil {
		return snap
	}
	if r.SoC != nil {
		soc := *r.SoC
		snap.SoC = &soc
	}
	var data v2xPolicyTelemetry
	if r.Data != nil && json.Unmarshal(r.Data, &data) == nil {
		if data.Connected != nil {
			connected := *data.Connected
			snap.Connected = &connected
		} else if data.PlugConnected != nil {
			connected := *data.PlugConnected
			snap.Connected = &connected
		}
		if snap.SoC == nil {
			if data.VehicleSoC != nil {
				soc := *data.VehicleSoC
				snap.SoC = &soc
			} else if data.VehicleSoCFract != nil {
				soc := *data.VehicleSoCFract
				snap.SoC = &soc
			}
		}
		if data.CapacityWh != nil {
			snap.CapacityWh = *data.CapacityWh
		}
		if data.RatedPowerW != nil {
			snap.RatedPowerW = *data.RatedPowerW
		}
		if data.ChargePowerMaxW != nil {
			snap.ChargePowerMaxW = *data.ChargePowerMaxW
		}
		if data.DischargePowerMaxW != nil {
			snap.DischargePowerMaxW = *data.DischargePowerMaxW
		}
	}
	return snap
}

func (s *Server) currentV2XGridW() *float64 {
	if s.deps == nil || s.deps.Tel == nil || s.deps.Ctrl == nil || s.deps.CtrlMu == nil {
		return nil
	}
	s.deps.CtrlMu.Lock()
	siteMeter := s.deps.Ctrl.SiteMeterDriver
	s.deps.CtrlMu.Unlock()
	if siteMeter == "" || !statusDriverTelemetryUsable(s.deps.Tel, siteMeter) {
		return nil
	}
	if r := s.deps.Tel.Get(siteMeter, telemetry.DerMeter); r != nil {
		gridW := r.SmoothedW
		return &gridW
	}
	return nil
}

// GET /api/v2x/policy — read back the configured V2X policy plus the live
// allowed power envelope per V2X driver. This is observability only; automatic
// dispatch remains disabled until a later planner integration consumes it.
func (s *Server) handleV2XPolicy(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.v2xPolicyStatus(s.currentV2XGridW()))
}

// POST /api/v2x/command — send a signed W setpoint to a V2X charger driver.
// This is intentionally a thin manual/test surface; automatic optimizer
// dispatch is kept out until the V2X policy layer has reserve/departure
// constraints wired in.
func (s *Server) handleV2XCommand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string  `json:"action"`
		Driver string  `json:"driver"`
		PowerW float64 `json:"power_w"`
		// ForceOffGrid lets this one V2X driver charge the car while the
		// site is off the grid (offGridForce). Ignored on grid.
		ForceOffGrid bool `json:"force_off_grid"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	if req.Action == "" {
		req.Action = "v2x_set_power"
	}
	if !validV2XActions[req.Action] {
		writeJSON(w, 400, map[string]string{"error": "unsupported action"})
		return
	}
	if math.IsNaN(req.PowerW) || math.IsInf(req.PowerW, 0) {
		writeJSON(w, 400, map[string]string{"error": "power_w must be finite"})
		return
	}
	if math.Abs(req.PowerW) > maxManualV2XPowerW {
		writeJSON(w, 400, map[string]string{"error": "power_w outside allowed manual V2X range"})
		return
	}
	live := s.liveV2XDrivers()
	driverName, err := pickV2XDriver(req.Driver, s.configuredV2XDrivers(), live)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	if s.deps.Registry == nil {
		writeJSON(w, 503, map[string]string{"error": "driver registry not available"})
		return
	}
	action := req.Action
	powerW := req.PowerW
	if action == "v2x_stop" {
		action = "v2x_set_power"
		powerW = 0
	}
	// Only the v2x_set_power action carries a setpoint. init / deinit (and
	// the v2x_stop→set_power+0 remap above) are non-setpoint actions, so a
	// caller-supplied power_w must never leak through to the driver on
	// them — force it to 0. This also keeps the live-telemetry guard below
	// from being bypassed by a non-setpoint action smuggling a setpoint.
	if action != "v2x_set_power" {
		powerW = 0
	}
	if action == "v2x_set_power" && powerW != 0 && !live[driverName] {
		writeJSON(w, 409, map[string]string{"error": "v2x driver is not reporting live telemetry"})
		return
	}
	// Off-grid refuses every V2X write, including a 0 W stop, unless the
	// operator forces a charge (or its stop) on this driver. A stale meter
	// still allows that stop. This setpoint bypasses the tick, which
	// defaults every driver once on entering the stale state, so a setpoint
	// accepted afterwards would hold while Core cannot see the site.
	forced := false
	if s.offGridHeld() {
		if !s.offGridV2XForce(w, driverName, action, powerW, req.ForceOffGrid) {
			return
		}
		forced = true
		if err := s.deps.OffGridForce.ForceOffGrid(driverName); err != nil {
			writeOffGridConflict(w, err.Error())
			return
		}
		if powerW > 0 {
			slog.Warn("off-grid: operator forced a V2X charge", "driver", driverName, "power_w", powerW,
				"warning", offGridForceWarning)
		}
	}
	if action == "v2x_set_power" && powerW != 0 && !forced {
		reason := "site dispatch gate unavailable"
		if s.deps.SiteDispatchBlocked != nil {
			reason = s.deps.SiteDispatchBlocked()
		}
		if reason != "" {
			writeJSON(w, 409, map[string]string{"error": "site dispatch is inhibited: " + reason, "reason": reason})
			return
		}
	}
	payload, _ := json.Marshal(map[string]any{"action": action, "power_w": powerW})
	err = s.deps.Registry.Send(r.Context(), driverName, payload)
	if forced && (err != nil || powerW == 0) {
		// A stop, or a charge that did not start, leaves the 0 W rule.
		s.deps.OffGridForce.EndOffGridForce(driverName)
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if forced && powerW > 0 {
		writeJSON(w, 200, map[string]any{"status": "ok", "driver": driverName, "power_w": powerW, "reason": "off_grid_forced", "warning": offGridForceWarning})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "driver": driverName, "power_w": powerW})
}

// applyManualEVHold pins / releases the loadpoint matching the given
// EV driver according to the operator action. Start / Resume install
// a no-expiry hold at the loadpoint's MaxChargeW so the next dispatch
// tick can't pull the wallbox back to 0. Pause clears the hold and
// the loadpoint immediately reverts to plan / surplus rules. No-op
// when no controller is wired or no loadpoint matches the driver —
// the action still forwards to the driver in those cases.
func applyManualEVHold(deps *Deps, driverName string, action string) {
	if deps == nil || deps.LoadpointCtrl == nil || deps.Loadpoints == nil {
		return
	}
	var lpID string
	var maxW float64
	for _, st := range deps.Loadpoints.States() {
		if st.DriverName == driverName {
			lpID = st.ID
			maxW = st.MaxChargeW
			break
		}
	}
	if lpID == "" {
		return
	}
	if action == "ev_pause" {
		deps.LoadpointCtrl.SetManualHold(lpID, loadpoint.ManualHold{PowerW: 0, Persistent: true})
		slog.Info("ev manual pause — held at zero power", "lp", lpID)
		return
	}
	if maxW <= 0 {
		maxW = 11000 // 16 A × 3φ × 230 V fallback when the LP config didn't set it
	}
	// Keep an explicit start active until the operator changes it or unplugs.
	deps.LoadpointCtrl.SetManualHold(lpID, loadpoint.ManualHold{
		PowerW:     maxW,
		Persistent: true,
	})
	slog.Info("ev manual start/resume — installed sticky hold",
		"lp", lpID, "action", action, "hold_w", maxW)
}

// GET /api/ev/providers — return the descriptor for every registered EV
// charger provider. The wizard reads this to decide which transport +
// auth fields to render for the user's pick.
func (s *Server) handleEVProviders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, evcloud.Describe())
}

// POST /api/ev/chargers — probe a provider for the chargers reachable
// from the supplied config. Body is the EVCharger shape (provider +
// transport block + optional auth). For providers that need auth and
// the body omits Password, we fall back to the persisted
// ev_charger_password so the operator doesn't have to re-type it when
// they're just refreshing the picker — but only toward the provider's
// default endpoint or the base_url already saved (storedEVPasswordAllowed).
func (s *Server) handleEVChargers(w http.ResponseWriter, r *http.Request) {
	var cfg config.EVCharger
	if err := readJSON(r, &cfg); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	cfg.Normalize()
	// Provider must come from the caller. The api stays vendor-agnostic
	// — the wizard's GET /api/ev/providers enumerates the registry, the
	// operator picks one, and that choice is what arrives here. Defaulting
	// to a specific brand would silently couple the api to one vendor.
	if cfg.Provider == "" {
		writeJSON(w, 400, map[string]string{"error": "provider required"})
		return
	}
	p, err := evcloud.Get(cfg.Provider)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	desc := p.Describe()
	if desc.NeedsAuth && cfg.Password == "" && s.storedEVPasswordAllowed(&cfg) {
		if pw, ok := s.deps.State.LoadConfig(evPasswordKey); ok {
			cfg.Password = pw
		}
	}
	if err := cfg.Validate(); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if desc.NeedsAuth && cfg.Password == "" {
		writeJSON(w, 400, map[string]string{"error": "password required"})
		return
	}
	chargers, err := p.ListChargers(&cfg)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, chargers)
}

// storedEVPasswordAllowed reports whether the saved EV cloud password may
// travel with this probe. The provider logs in at http.base_url, which the
// caller chooses, so the saved secret goes only to the provider's default
// endpoint or to the base_url the operator already saved. Any other host
// must be sent the password in the request body.
func (s *Server) storedEVPasswordAllowed(cfg *config.EVCharger) bool {
	if cfg.HTTP == nil || cfg.HTTP.BaseURL == "" {
		return true
	}
	if s.deps.Cfg == nil || s.deps.CfgMu == nil {
		return false
	}
	s.deps.CfgMu.RLock()
	defer s.deps.CfgMu.RUnlock()
	saved := s.deps.Cfg.EVCharger
	return saved != nil && saved.HTTP != nil && saved.HTTP.BaseURL == cfg.HTTP.BaseURL
}

// GET /api/loadpoints returns the configured EV loadpoints with their
// current observable state. When a DerVehicle driver is online (e.g.
// tesla_vehicle.lua against TeslaBLEProxy), its real BMS SoC is
// overlaid onto the response and SoCSource flips from "inferred" to
// "vehicle" so the UI can render measured-vs-estimated honestly.
// Multi-vehicle households (one wallbox, multiple Teslas) are picked
// among by charging_state ranking — see decorateWithVehicle.
func (s *Server) handleLoadpoints(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.loadpointsPayload(time.Now()))
}

func (s *Server) loadpointsPayload(now time.Time) map[string]any {
	if s.deps.Loadpoints == nil {
		return map[string]any{"enabled": false, "loadpoints": []any{}, "vehicle_limit_goal_supported": true}
	}
	states := s.deps.Loadpoints.States()
	decorateLoadpointsWithCar(states, s.deps.Cars, now)
	s.applyPlanningSoC(states, now)
	s.decorateLoadpointsWithManual(states)
	s.decorateLoadpointsWithBatteryBoost(states)
	s.decorateLoadpointsWithPlan(states)
	return map[string]any{
		"enabled":                      true,
		"vehicle_limit_goal_supported": true,
		"loadpoints":                   s.loadpointsWithFeedback(states),
	}
}

// applyPlanningSoC records the level a new plan starts from: the session
// car's level, which the planner reads from the same loadpoint state. A
// visitor's session has none.
func (s *Server) applyPlanningSoC(states []loadpoint.State, now time.Time) {
	for i := range states {
		if !states[i].PluggedIn || states[i].SoCUnknown {
			continue
		}
		// decorateLoadpointsWithCar has already put the level the car
		// shows into CurrentSoC: the planner starts from the same number.
		soc := states[i].CurrentSoC
		states[i].PlanningSoC = &soc
		if s.deps != nil && s.deps.Cars != nil {
			if v, ok := s.deps.Cars.Session(states[i].ID); ok {
				states[i].PlanningFromVehicle = v.Source == protocol.CarSoCVehicle
			}
		}
	}
}

// CarViews is the cars runtime as the routes need it.
type CarViews interface {
	Cars() []protocol.Car
	Removed() []cars.Tombstone
	Session(lpID string) (cars.SessionView, bool)
	SetViewCarCapacity(lpID string, capacityWh float64) error
}

// handleCars is GET /api/cars: every car the box keeps, in the registry's
// names spelled in snake_case, and the ids an owner removed. A caller
// without ftw.cars.read (a viewer, a watch, an agent) sees each car's id,
// name, level, goal and surplus choice, and nothing that says which car it
// is, and the answer says so with redacted. So does a request off the LAN
// listener that has not proved itself as a protected one must: the LAN
// listener names every caller there an owner while the house password is
// off, and a box published under a public name would otherwise hand any
// visitor its owners' VINs and charge tags.
func (s *Server) handleCars(w http.ResponseWriter, r *http.Request) {
	list, removed := []protocol.Car{}, []cars.Tombstone{}
	if s.deps.Cars != nil {
		list, removed = s.deps.Cars.Cars(), s.deps.Cars.Removed()
	}
	caller, ok := apiauth.FromRequest(r)
	full := ok && caller.Scopes.Has(protocol.ScopeCarsRead) &&
		(caller.Kind != apiauth.KindLAN || remoteProved(r, s.deps.MutationPolicy))
	if full {
		writeJSON(w, http.StatusOK, map[string]any{"cars": list, "removed": removed})
		return
	}
	for i, c := range list {
		list[i] = protocol.Car{ID: c.ID, Name: c.Name, SocPermille: c.SocPermille, SocSource: c.SocSource,
			SocAgeS: c.SocAgeS, EnergySinceWh: c.EnergySinceWh, SocEstimate: c.SocEstimate,
			ChargeLimitPermille: c.ChargeLimitPermille, Goal: c.Goal, Goals: c.Goals, SurplusOnly: c.SurplusOnly}
	}
	writeJSON(w, http.StatusOK, map[string]any{"cars": list, "removed": removed, "redacted": true})
}

// decorateLoadpointsWithCar shows each plugged-in charger's level as its
// session's car has it. The car's own reading counts as the car's
// ("vehicle") until more than 1 kWh has flowed since it, however old it is;
// past that, or from a level someone set, the level is "inferred". A
// visitor's session stays "unknown", and a level the manager pinned at
// completion stays "completed". CurrentSoC becomes the level the car shows,
// which the planner starts from too; the loadpoint keeps its own estimate
// for the controller.
func decorateLoadpointsWithCar(states []loadpoint.State, views CarViews, now time.Time) {
	for i := range states {
		st := &states[i]
		if !st.PluggedIn || st.SoCUnknown || st.SoCSource == "completed" {
			continue
		}
		var v cars.SessionView
		ok := false
		if views != nil {
			v, ok = views.Session(st.ID)
		}
		if !ok || v.Source == "" {
			if st.SoCSource == "" {
				st.SoCSource = "inferred"
			}
			continue
		}
		// The mapping in docs/cars.md: a shipped app reads "vehicle" as the
		// car's own number, so an estimate is "inferred", and the level is
		// the one the car shows and the planner starts from.
		st.CurrentSoC = v.Shown
		switch {
		case v.Source == protocol.CarSoCVehicle && !v.Estimate:
			st.SoCSource = "vehicle"
		case v.Source == protocol.CarSoCAssumed:
			st.SoCSource = "assumed"
		default:
			st.SoCSource = "inferred"
		}
		if v.Source != protocol.CarSoCVehicle {
			continue
		}
		st.VehicleDriver = v.Driver
		st.VehicleSoC = v.SoC
		st.VehicleChargeLimit = v.ChargeLimit
		st.VehicleChargingState = v.ChargingState
		st.VehicleStale = v.Estimate
		if !v.At.IsZero() {
			st.VehicleSoCAgeS = int64(max(0, now.Sub(v.At)) / time.Second)
		}
	}
}

// POST /api/loadpoints/{id}/target sets user intent for an EV
// loadpoint: the SoC % the vehicle should reach by the target time.
// Triggers an MPC replan so the new target takes effect within one
// control cycle.
//
// Body: {"soc_pct": 80, "target_time_ms": 1745000000000}
//
// target_time_ms == 0 → no deadline (charge opportunistically).
func (s *Server) handleLoadpointTarget(w http.ResponseWriter, r *http.Request) {
	if s.deps.Loadpoints == nil {
		writeJSON(w, 404, map[string]string{"error": "loadpoints not configured"})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, 400, map[string]string{"error": "id required"})
		return
	}
	// All three fields are pointers so a caller can omit any of them
	// and the corresponding piece of loadpoint state is preserved.
	// This matters most for surplus_only-only flips (e.g. the "PV
	// surplus" checkbox in the UI), which used to silently zero the
	// SoC target + deadline because SoCPct/TargetTimeMs defaulted to
	// 0 and the handler unconditionally called SetTarget. To clear
	// the target the way the legacy client does, pass an explicit
	// `{"soc_pct": 0, "target_time_ms": 0}` — pointers to zero are
	// distinct from nil here.
	// Schedule uses json.RawMessage so the handler can distinguish three
	// states the regular struct-pointer trick can't: absent (leave alone),
	// null (clear), or object (set). encoding/json collapses absent/null
	// to nil for *struct pointers, which would lose the explicit-clear
	// signal the UI needs.
	var req struct {
		SoC          *float64        `json:"soc,omitempty"`
		SoCPct       *float64        `json:"soc_pct,omitempty"`
		TargetTimeMs *int64          `json:"target_time_ms,omitempty"`
		SurplusOnly  *bool           `json:"surplus_only,omitempty"`
		Schedule     json.RawMessage `json:"schedule,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if req.SoC == nil && req.SoCPct == nil && req.TargetTimeMs == nil && req.SurplusOnly == nil && len(req.Schedule) == 0 {
		writeJSON(w, 400, map[string]string{"error": "no fields to update"})
		return
	}

	// Schedule first: when set, it implies target_soc_pct + target_time
	// values that SetTarget below will read back, so apply order matters.
	scheduleChanged := false
	if len(req.Schedule) > 0 {
		if status, msg := s.applyLoadpointSchedule(id, req.Schedule); status != 0 {
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		scheduleChanged = true
	}
	if req.SoC != nil || req.SoCPct != nil || req.TargetTimeMs != nil {
		// SetTarget always takes both fields, so when the caller
		// omitted one we have to look up the existing value to
		// preserve it. Read-modify-write under the manager's lock
		// is two RLocks (states + setter) which is fine off the
		// hot path; the alternative would be a richer API surface.
		st, ok := s.deps.Loadpoints.State(id)
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "loadpoint not found"})
			return
		}
		soc := st.TargetSoC
		if req.SoC != nil || req.SoCPct != nil {
			var canonical, legacy float64
			if req.SoC != nil {
				canonical = *req.SoC
			}
			if req.SoCPct != nil {
				legacy = *req.SoCPct
			}
			soc = units.DecodeJSONFraction(canonical, legacy)
		}
		deadline := st.TargetTime
		if req.TargetTimeMs != nil {
			if *req.TargetTimeMs > 0 {
				deadline = time.UnixMilli(*req.TargetTimeMs).UTC()
			} else {
				deadline = time.Time{}
			}
		}
		if !s.deps.Loadpoints.SetTarget(id, soc, deadline) {
			writeJSON(w, 404, map[string]string{"error": "loadpoint not found"})
			return
		}
	}
	surplusDisabled := false
	if req.SurplusOnly != nil {
		prev, ok, err := s.deps.Loadpoints.SetSurplusOnlyChecked(id, *req.SurplusOnly)
		if err != nil {
			slog.Warn("failed to save loadpoint solar preference", "lp", id, "err", err)
			writeJSON(w, 500, map[string]string{"error": "Could not save solar charging preference. Your previous choice is unchanged. Try again."})
			return
		}
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "loadpoint not found"})
			return
		}
		// The saved rule takes effect in dispatch immediately. Rebuild the
		// plan separately so a slow solve cannot hide the storage acknowledgement.
		if prev && !*req.SurplusOnly {
			surplusDisabled = true
		}
	}
	if scheduleChanged {
		s.refreshVehicleForSchedule(id)
	}
	if s.deps.MPC != nil {
		if surplusDisabled {
			slog.Info("loadpoint surplus_only disabled — forcing replan",
				"lp", id)
			s.deps.MPC.RequestReplan("surplus_only_disabled")
		} else if scheduleChanged {
			s.replanForScheduleChange(id)
		} else {
			s.deps.MPC.RequestReplan("loadpoint_target_changed")
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// applyLoadpointSchedule stores or clears the schedule carried in raw:
// JSON null clears, an object validates and stores, and a stored
// schedule is rolled immediately so the derived one-shot target is
// consistent before the caller answers. Returns 0 on success, else an
// HTTP status and a message for the caller to write. Shared by the
// target route (schedule embedded in a wider edit) and the
// schedule-only route.
func (s *Server) applyLoadpointSchedule(id string, raw json.RawMessage) (int, string) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		ok, err := s.deps.Loadpoints.ClearScheduleChecked(id)
		if err != nil {
			slog.Warn("failed to clear loadpoint schedule", "lp", id, "err", err)
			return 500, "Could not remove charging goal. Your previous goal is unchanged. Try again."
		}
		if !ok {
			return 404, "loadpoint not found"
		}
		return 0, ""
	}
	var sched loadpoint.Schedule
	if err := json.Unmarshal(raw, &sched); err != nil {
		return 400, "invalid schedule: " + err.Error()
	}
	if sched.TimeOfDayMinUTC < 0 || sched.TimeOfDayMinUTC >= 1440 {
		return 400, "time_of_day_min_utc must be 0..1439"
	}
	if min, ok := sched.TimeOfDayMin(); ok && (min < 0 || min >= 1440) {
		return 400, "time_of_day_min must be 0..1439"
	}
	if sched.Days > 0x7F {
		return 400, "days must be a 7-bit weekday mask (0..127, bit 0 = Monday)"
	}
	ok, err := s.deps.Loadpoints.SetScheduleChecked(id, sched)
	if err != nil {
		slog.Warn("failed to save loadpoint schedule", "lp", id, "err", err)
		return 500, "Could not save charging goal. Your previous goal is unchanged. Try again."
	}
	if !ok {
		return 404, "loadpoint not found"
	}
	// Roll immediately so a read-modify-write on the heels of this set
	// sees the schedule-implied deadline, not stale state.
	s.deps.Loadpoints.RollSchedules(time.Now().UTC())
	return 0, ""
}

// refreshVehicleForSchedule force-wakes the bound vehicle after a
// schedule edit. Without this the next plan + dispatch tick reads
// stale vehicle state — the new schedule could be planning against an
// old SoC, old vehicle charge_limit, or a "Complete" status that no
// longer reflects reality. Fire-and-forget on a background goroutine
// so the API stays snappy even when the BLE proxy is slow / asleep.
// Bounded timeout so a hung wake never leaks. Bypasses the auto-wake
// cooldown — the operator just told us they want a fresh read.
func (s *Server) refreshVehicleForSchedule(id string) {
	if s.deps.LoadpointCtrl == nil {
		return
	}
	go func(lpID string) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.deps.LoadpointCtrl.RefreshVehicle(ctx, lpID); err != nil {
			slog.Warn("loadpoint refresh-vehicle failed", "lp", lpID, "err", err)
		}
	}(id)
}

// replanForScheduleChange requests a new plan after the goal has been stored.
// Saving and calculating are separate outcomes; GET /api/loadpoints reports
// plan_pending until the new plan is ready.
func (s *Server) replanForScheduleChange(id string) {
	if s.deps.MPC == nil {
		return
	}
	slog.Info("loadpoint schedule changed — forcing replan", "lp", id)
	s.deps.MPC.RequestReplan("loadpoint_schedule_changed")
}

// PUT /api/loadpoints/{id}/schedule replaces the loadpoint's schedule.
// The body is the schedule object itself:
//
//	{"soc": 0.8, "time_of_day_min": 420, "time_of_day_min_utc": 300, "recurring": true, "days": 31}
//
// time_of_day_min is the ready time on the household clock and wins
// when present. Older clients send only time_of_day_min_utc, the UTC
// minute of that time on today's date.
//
// Priced Configure where its sibling POST …/target is Actuate, because
// a schedule is a standing instruction about future days: saved late,
// it is the same instruction, only later. Marked NoStepUp: an owner
// session is enough, and a second Face ID is the wrong cost for a
// ready time. The target route also carries one-shot fields that move
// energy now, which is why it stays on Actuate and why the app's
// passthrough needed this route to save a schedule at all.
func (s *Server) handleLoadpointSchedulePut(w http.ResponseWriter, r *http.Request) {
	if s.deps.Loadpoints == nil {
		writeJSON(w, 404, map[string]string{"error": "loadpoints not configured"})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, 400, map[string]string{"error": "id required"})
		return
	}
	var raw json.RawMessage
	if err := readJSON(r, &raw); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if status, msg := s.applyLoadpointSchedule(id, raw); status != 0 {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	s.refreshVehicleForSchedule(id)
	s.replanForScheduleChange(id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// DELETE /api/loadpoints/{id}/schedule clears the schedule. Same price
// as PUT: removing the standing instruction is configuration too, and
// owner is enough — NoStepUp, same as the PUT. Its derived target
// clears after storage succeeds. Manual charging remains active.
func (s *Server) handleLoadpointScheduleClear(w http.ResponseWriter, r *http.Request) {
	if s.deps.Loadpoints == nil {
		writeJSON(w, 404, map[string]string{"error": "loadpoints not configured"})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, 400, map[string]string{"error": "id required"})
		return
	}
	if status, msg := s.applyLoadpointSchedule(id, json.RawMessage("null")); status != 0 {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	s.refreshVehicleForSchedule(id)
	s.replanForScheduleChange(id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/loadpoints/{id}/soc lets the operator correct the
// inferred vehicle SoC. Most EV chargers are blind to the
// vehicle's BMS — without a vehicle-side API integration
// we have no way to know actual SoC. We infer from
// `plugin_soc_pct + delivered_wh / capacity`, but if the plug-in
// anchor was wrong the estimate drifts. This endpoint re-anchors so
// `current_soc_pct` equals the value the operator reads off their
// car, and future observations accumulate from there.
//
// Body: {"soc_pct": 60}
//
// Returns 409 if the loadpoint is unplugged (can't set SoC on a
// vehicle that isn't in the session).
func (s *Server) handleLoadpointSoC(w http.ResponseWriter, r *http.Request) {
	if s.deps.Loadpoints == nil {
		writeJSON(w, 404, map[string]string{"error": "loadpoints not configured"})
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, 400, map[string]string{"error": "id required"})
		return
	}
	var req struct {
		SoC    float64 `json:"soc"`
		SoCPct float64 `json:"soc_pct"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	soc := units.DecodeJSONFraction(req.SoC, req.SoCPct)
	// Confirm loadpoint exists before inspecting plug state.
	if _, ok := s.deps.Loadpoints.State(id); !ok {
		writeJSON(w, 404, map[string]string{"error": "loadpoint not found"})
		return
	}
	if !s.deps.Loadpoints.SetCurrentSoC(id, soc) {
		writeJSON(w, 409, map[string]string{
			"error": "loadpoint not plugged in — SoC can only be set during an active session",
		})
		return
	}
	if s.deps.MPC != nil {
		s.deps.MPC.RequestReplan("loadpoint_soc_corrected")
	}
	if !s.waitForLoadpointSave(w, r) {
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// GET /api/notifications/status — reports enabled + counters.
func (s *Server) handleNotificationsStatus(w http.ResponseWriter, r *http.Request) {
	if s.deps.Notifications == nil {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	writeJSON(w, 200, s.deps.Notifications.Status())
}

// POST /api/notifications/test — dispatches a test message via the event
// bus so the core never reaches into the notifications service directly.
// Returns the dispatch error (if any) from the Reply channel.
func (s *Server) handleNotificationsTest(w http.ResponseWriter, r *http.Request) {
	if s.deps.Notifications == nil {
		writeJSON(w, 503, map[string]string{"error": "notifications not configured"})
		return
	}
	if s.deps.Events == nil {
		// No bus wired — fall back to direct call so the endpoint is
		// still usable in tests that don't spin up a bus.
		if err := s.deps.Notifications.SendTest(); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "sent"})
		return
	}
	reply := make(chan error, 1)
	s.deps.Events.Publish(events.NotificationTest{Reply: reply})
	select {
	case err := <-reply:
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "sent"})
	case <-time.After(11 * time.Second):
		writeJSON(w, 504, map[string]string{"error": "notification timeout"})
	}
}

// GET /api/notifications/defaults — exposes the built-in template
// strings so the settings UI can pre-fill inputs with exactly what the
// backend renders when the operator leaves a custom template blank.
func (s *Server) handleNotificationsDefaults(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, notifications.EventDefaults())
}

// GET /api/notifications/history?limit=N — recent notification dispatches
// persisted to state.notification_log. limit is clamped to [1, 500];
// defaults to 100.
func (s *Server) handleNotificationsHistory(w http.ResponseWriter, r *http.Request) {
	if s.deps.State == nil {
		writeJSON(w, 200, []any{})
		return
	}
	limit := 100
	if q := r.URL.Query().Get("limit"); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.deps.State.RecentNotifications(limit)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, rows)
}
