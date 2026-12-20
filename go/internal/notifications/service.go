// Package notifications delivers operator-facing push notifications via
// a pluggable provider (ntfy today; future providers register via
// RegisterProvider).
//
// The rule engine is driven by telemetry.DriverHealth snapshots passed in
// via Service.Observe. It supports two built-in event types today:
//
//   - driver_offline   — fires once per outage after a per-rule threshold
//   - driver_recovered — fires when a driver that previously tripped
//     driver_offline reports successful telemetry again
//
// The user-visible threshold is independent of site.watchdog_timeout_s:
// the watchdog is a safety shortcut that drops stale drivers to autonomous
// mode immediately, while notifications are here to tell the human after
// a longer-than-noise outage.
package notifications

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/events"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Event types.
const (
	EventDriverOffline   = "driver_offline"
	EventDriverRecovered = "driver_recovered"
	EventUpdateAvailable = "update_available"
	EventFuseOverLimit   = "fuse_over_limit"

	// EventConcurrentDriversOffline fires when ≥ ThresholdN drivers
	// are simultaneously stale beyond ThresholdS — the typical
	// signature of a fuse blow / breaker trip / power outage that
	// took out multiple inverters at once. A single flaky driver
	// uses driver_offline; this catches the multi-driver
	// "something bigger just happened" pattern that motivated
	// the 2026-05-02 incident: house fuse blew, both ferroamp +
	// sungrow went silent, the dashboard kept rendering stale
	// numbers and nobody noticed for 2+ hours.
	//
	// Default ThresholdN = 2. Configure via the rule's
	// `threshold_n` field. ThresholdS reuses the same per-driver
	// staleness threshold semantics — a driver is "stale" when its
	// LastSuccess is older than ThresholdS (default DefaultThresholdS).
	EventConcurrentDriversOffline = "concurrent_drivers_offline"

	// EventDiskDamaged fires when the nightly check finds damage on the
	// disk FTW runs from (internal/diskcheck).
	EventDiskDamaged = "disk_damaged"

	// EventBackupOverdue fires when the backups Core makes by itself have
	// not worked for days.
	EventBackupOverdue = "backup_overdue"

	// EventBatteryCalibrating fires when a battery starts a calibration of
	// its own, once per calibration. Until it is done the battery takes no
	// command, so FTW's limits on it, its charge power among them, do not
	// hold.
	EventBatteryCalibrating = "battery_calibrating"
)

// DefaultConcurrentThresholdN is the count of drivers that must be
// concurrently offline before EventConcurrentDriversOffline fires,
// when the rule doesn't override.
const DefaultConcurrentThresholdN = 2

// Defaults for a freshly-seeded rule.
const (
	DefaultThresholdS = 600
	DefaultCooldownS  = 3600
)

// DefaultRules returns the built-in event types, disabled by default so
// the operator opts in per event via the UI.
func DefaultRules() []config.NotificationRule {
	return []config.NotificationRule{
		{Type: EventDriverOffline, Enabled: false, ThresholdS: DefaultThresholdS, Priority: 4, CooldownS: DefaultCooldownS},
		{Type: EventDriverRecovered, Enabled: false, Priority: 3, CooldownS: 0},
		{Type: EventUpdateAvailable, Enabled: false, Priority: 3, CooldownS: 3600},
		// Default threshold 30 s — brief inrush / dryer starts shouldn't
		// page the operator. Cooldown 15 min per phase.
		{Type: EventFuseOverLimit, Enabled: false, ThresholdS: 30, Priority: 5, CooldownS: 900},
		// Concurrent-drivers-offline: the fuse-blow signature. Default
		// thresholds: 2 drivers offline for 5 minutes, 30 min cooldown
		// (it's an "infrastructure" alert, you don't want it pinging
		// every minute while the operator is on the way home to fix
		// the breaker).
		{Type: EventConcurrentDriversOffline, Enabled: false,
			ThresholdS: 300, ThresholdN: DefaultConcurrentThresholdN,
			Priority: 5, CooldownS: 1800},
		// On by default, unlike the rules above: a worn SD card gives no
		// other sign until a command or a restart fails, and a backup that
		// stopped gives none until it is needed, so a rule that waits to be
		// found would tell nobody. Each is sent once, so neither needs a
		// cooldown.
		{Type: EventDiskDamaged, Enabled: true, Priority: 5},
		{Type: EventBackupOverdue, Enabled: true, Priority: 4},
		// On by default as well: while a battery calibrates itself it may
		// charge harder than the owner allowed, at a time of its choosing,
		// and only this tells the owner before a fuse does. Once per
		// calibration; the cooldown stops a status that flickers.
		{Type: EventBatteryCalibrating, Enabled: true, Priority: 4, CooldownS: 3600},
		// The catalogue-worded events. Their sentences come from
		// contract/push-catalogue.yaml alone — the app's prose, which the
		// box renders only because a push arrives when the app is not
		// running — so a rule here carries no templates, only the gate.
		// session_complete needs no cooldown: the loadpoint latch already
		// fires once per plug-in. interrupted keeps an hour on top of the
		// emitter's hysteresis, because a charger failing repeatedly is
		// one fact, not a feed.
		{Type: PushChargingConnected, Enabled: false, Priority: 3, CooldownS: 60},
		{Type: PushChargingSessionComplete, Enabled: false, Priority: 3},
		{Type: PushChargingInterrupted, Enabled: false, Priority: 4, CooldownS: 3600},
		// Once per plug-in, only when the box knows the car's level and the
		// plan cannot make the goal: rare, and the moment to act.
		{Type: PushChargingGoalAtRisk, Enabled: false, Priority: 4},
		{Type: PushUpdateInstalled, Enabled: false, Priority: 2},
		// A newer FTW an owner can install from the app. On by default
		// (Fredrik, 17 Nov 2026: no automatic updates, but a notice): once
		// per version, so it cannot nag.
		{Type: PushUpdateAvailable, Enabled: true, Priority: 3},
		// Phone lock-screen counterparts of the operator rules above.
		// Same thresholds so a blip or a kettle is not a notification;
		// the sentences come from the catalogue, never from templates.
		{Type: PushDriverOffline, Enabled: false, ThresholdS: DefaultThresholdS, Priority: 4, CooldownS: DefaultCooldownS},
		{Type: PushFuseOverLimit, Enabled: false, ThresholdS: 30, Priority: 5, CooldownS: 900},
		// A device that does not do what FTW asked, for ten minutes. On by
		// default (Fredrik, 5 Nov 2026): a battery that charged while FTW
		// asked it to discharge said so on the box's page alone, and the
		// owner looking at the phone never heard.
		{Type: PushControlNotFollowing, Enabled: true, ThresholdS: DefaultThresholdS, Priority: 4, CooldownS: DefaultCooldownS},
		// FTW Cloud on or off. The only rules on by default: each says the
		// house has started or stopped sending a readable copy of itself to
		// a Sourceful service, and every owner should hear that without
		// having opted in first. An owner may still turn them off.
		{Type: PushCloudGranted, Enabled: true, Priority: 3},
		{Type: PushCloudRevoked, Enabled: true, Priority: 3},
		// Agents, on by default for the same reason: access from outside
		// the house, and a change that waits for an owner's answer.
		{Type: PushAgentAdded, Enabled: true, Priority: 3},
		{Type: PushAgentRequest, Enabled: true, Priority: 4},
		{Type: PushAgentExpiring, Enabled: true, Priority: 3},
		{Type: PushApprovalKeySet, Enabled: true, Priority: 3},
		{Type: PushOwnerAdded, Enabled: true, Priority: 3},
		// Which car is plugged in. On by default: with several cars and no
		// answer from the charger or the car, the box plans for a visitor
		// until someone taps, and only this asks. Once per plug-in.
		{Type: PushCarWhich, Enabled: true, Priority: 3},
	}
}

// KnownRuleTypes is every event type a notification rule may name: the
// template-driven built-ins plus the catalogue-worded kinds the engine
// dispatches. box.unreachable is deliberately absent — that sentence is the
// dead man's switch's, delivered by FTW Cloud when this box cannot speak,
// and no rule here could gate it.
func KnownRuleTypes() []string {
	return []string{
		EventDriverOffline, EventDriverRecovered, EventUpdateAvailable,
		EventFuseOverLimit, EventConcurrentDriversOffline, EventDiskDamaged, EventBackupOverdue, EventBatteryCalibrating,
		PushChargingConnected, PushChargingSessionComplete, PushChargingInterrupted,
		PushChargingGoalAtRisk, PushUpdateAvailable, PushUpdateInstalled, PushDriverOffline, PushFuseOverLimit,
		PushControlNotFollowing, PushCloudGranted, PushCloudRevoked, PushAgentAdded, PushAgentRequest,
		PushAgentExpiring, PushApprovalKeySet, PushOwnerAdded, PushCarWhich,
	}
}

// DeviceLookup resolves a driver name to its hardware-stable identity.
// Returns ok=false when no device has been registered yet (cold start).
type DeviceLookup = func(name string) (deviceID, makeStr, serial string, ok bool)

// FuseReader is a live snapshot of per-phase currents and the site fuse
// rating, used by the fuse_over_limit rule. Returns ok=false when the
// site meter hasn't emitted phase currents yet or no fuse is configured.
// main.go wires this against telemetry.Store.LatestMetric + cfg.Fuse.
type FuseReader = func() (amps map[string]float64, limitA float64, ok bool)

// Message is a rendered notification payload.
type Message struct {
	Kind        string
	LoadpointID string
	Title       string
	Body        string
	Priority    int
	Tags        []string
	// Args are the catalogue's placeholders, for a transport whose phones
	// write their own words, as FTW Cloud's do. Nil for template rules.
	Args map[string]string
	// Device is the driver the event concerns, for a transport that names
	// it some other way than by its name.
	Device string
	// At is when the event happened.
	At time.Time
}

// Publisher dispatches a rendered Message to its transport.
type Publisher interface {
	Publish(ctx context.Context, m Message) error
}

// Provider is a hot-reloadable Publisher. Implementations must be safe to
// call Publish from multiple goroutines and must honor SetConfig without
// dropping in-flight requests.
type Provider interface {
	Publisher
	Name() string
	SetConfig(cfg *config.Notifications)
}

// ProviderFactory builds a Provider from the top-level Notifications cfg.
type ProviderFactory func(cfg *config.Notifications) Provider

var (
	providersMu sync.RWMutex
	providers   = map[string]ProviderFactory{}
)

// RegisterProvider wires a new transport into the registry. Called from
// provider init() functions. Builtin "ntfy" is registered below.
func RegisterProvider(name string, factory ProviderFactory) {
	providersMu.Lock()
	defer providersMu.Unlock()
	providers[name] = factory
}

// NewProvider constructs the provider named by cfg.Provider (defaulting to
// "ntfy" when ntfy settings exist) using the registry. Returns nil if the
// provider is unknown or nothing is configured — the Service then runs on
// its engine-owned publishers alone, which is the web-push-only household.
func NewProvider(cfg *config.Notifications) Provider {
	if cfg == nil {
		return nil
	}
	name := cfg.Provider
	if name == "" {
		if cfg.Ntfy == nil {
			return nil
		}
		name = "ntfy"
	}
	// Ntfy cannot publish without a topic — it has no default, and the URL
	// is server + "/" + topic. A box carrying only the legacy default
	// (provider "ntfy", server "https://ntfy.sh", blank topic) has ntfy
	// inactive; installing a transport that fails every dispatch would just
	// climb the failure counter while web push, engine-owned and keyed by
	// stored subscriptions, delivers regardless. Treat it as no config-
	// selected transport, and say so once so the drop isn't silent. Validate
	// makes the same call, so a box in this state can still enable
	// notifications.
	if name == "ntfy" && (cfg.Ntfy == nil || strings.TrimSpace(cfg.Ntfy.Topic) == "") {
		if cfg.Enabled {
			slog.Warn("notifications: ntfy has no topic; treating ntfy as inactive, delivering via web push only")
		}
		return nil
	}
	providersMu.RLock()
	f := providers[name]
	providersMu.RUnlock()
	if f == nil {
		return nil
	}
	return f(cfg)
}

// Status is a snapshot of the service state for the UI.
type Status struct {
	Enabled bool `json:"enabled"`
	// Provider is the config-selected transport; Providers is every
	// installed one, engine-owned included. The app reads the latter to
	// say "web push is on" without guessing from the config.
	Provider    string   `json:"provider,omitempty"`
	Providers   []string `json:"providers,omitempty"`
	Server      string   `json:"server,omitempty"`
	Topic       string   `json:"topic,omitempty"`
	Sent        uint64   `json:"sent"`
	Failed      uint64   `json:"failed"`
	RuleCount   int      `json:"rule_count"`
	ActiveAlert int      `json:"active_alerts"`
}

// Service is the rule engine + dispatcher.
//
// All public pointer methods are safe on a nil receiver — main.go always
// constructs a Service, but tests sometimes pass nil Deps so handlers
// must remain nil-safe.
type Service struct {
	mu  sync.Mutex
	cfg *config.Notifications
	pub Publisher
	// always is the engine-owned transports: installed once, running
	// beside whatever provider the config names, surviving Reload and
	// SetPublisher both. Web push lives here — a phone opts in by storing
	// a subscription, not by editing the provider the household already
	// depends on.
	always       []Publisher
	lookup       DeviceLookup
	fuseReader   FuseReader
	bus          *events.Bus
	lastFired    map[string]time.Time
	alreadyFired map[string]bool
	activeAlert  map[string]bool
	// fuseFirstOverAt[phase] is the tick we first saw a phase over its
	// limit. Cleared on tick that observes the phase back under limit.
	// Used by the fuse_over_limit rule to enforce the threshold_s
	// sustained-over check, analogous to driver_offline's threshold.
	fuseFirstOverAt map[string]time.Time
	// controlFirstAt[driver|kind] is when the control rule first saw a
	// device function not following; controlCheckedAt when it last asked.
	controlReader    ControlReader
	controlFirstAt   map[string]time.Time
	controlCheckedAt time.Time
	sent             uint64
	failed           uint64
	now              func() time.Time
	// charging answers what the plug-in rule needs to know about a
	// loadpoint; connectedSettle is how long it waits before asking.
	charging        func(loadpointID string) (ChargingFacts, bool)
	connectedSettle time.Duration
}

// New constructs a Service. cfg may be nil (no-op until Reload is called).
func New(cfg *config.Notifications, pub Publisher, lookup DeviceLookup) *Service {
	return &Service{
		cfg:             cfg,
		pub:             pub,
		lookup:          lookup,
		lastFired:       map[string]time.Time{},
		alreadyFired:    map[string]bool{},
		activeAlert:     map[string]bool{},
		fuseFirstOverAt: map[string]time.Time{},
		controlFirstAt:  map[string]time.Time{},
		now:             time.Now,
		connectedSettle: ConnectedSettle,
	}
}

// SetFuseReader wires the per-tick phase-current snapshot fn used by
// the fuse_over_limit rule. Safe to call at any point; nil disables
// the rule (the evaluator short-circuits).
func (s *Service) SetFuseReader(fr FuseReader) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.fuseReader = fr
	s.mu.Unlock()
}

// SetPublisher swaps the config-selected transport. Used by main.go's
// reload applier to install a provider built from fresh config when the
// notifications section was absent at startup (or when the provider type
// changed). Engine-owned publishers are untouched.
func (s *Service) SetPublisher(pub Publisher) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.pub = pub
	s.mu.Unlock()
}

// AddPublisher installs an engine-owned transport that runs beside whatever
// provider the config names. A household using ntfy loses nothing when the
// app enables web push; both hear every dispatch.
func (s *Service) AddPublisher(pub Publisher) {
	if s == nil || pub == nil {
		return
	}
	s.mu.Lock()
	s.always = append(s.always, pub)
	s.mu.Unlock()
}

// publishers is every transport currently installed, config-selected first.
func (s *Service) publishers() []Publisher {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Publisher, 0, 1+len(s.always))
	if s.pub != nil {
		out = append(out, s.pub)
	}
	return append(out, s.always...)
}

// Reload swaps the config. Preserves lastFired (cooldown must survive a
// settings toggle) but clears per-outage state so freshly-enabled rules
// don't fire retroactively. If the current publisher implements Provider
// it also gets the fresh config (hot-reload without reconstruction).
func (s *Service) Reload(cfg *config.Notifications) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cfg = cfg
	pub := s.pub
	s.alreadyFired = map[string]bool{}
	s.activeAlert = map[string]bool{}
	s.mu.Unlock()
	if p, ok := pub.(Provider); ok {
		p.SetConfig(cfg)
	}
}

// Subscribe wires this service onto a shared event bus. The core control
// loop publishes HealthTick each tick; the API's /test endpoint publishes
// NotificationTest. Neither producer knows about notifications internals.
// The bus is also retained on the Service so dispatch() can emit
// NotificationDispatched events for downstream subscribers (history log).
func (s *Service) Subscribe(bus *events.Bus) {
	if s == nil || bus == nil {
		return
	}
	s.mu.Lock()
	s.bus = bus
	s.mu.Unlock()
	bus.Subscribe(events.KindHealthTick, func(e events.Event) {
		ev, ok := e.(events.HealthTick)
		if !ok {
			return
		}
		// Offload to a goroutine: the bus runs handlers inline on the
		// publisher (the control loop), and observeAt can trigger a
		// 10 s HTTP Publish inside dispatch(). Without this, a slow
		// ntfy server would stall the next control tick.
		go s.observeAt(ev.Health, ev.Now)
		// Fuse rule runs off the same HealthTick cadence so brief
		// inrush currents don't fire without the threshold sustaining.
		go s.evaluateFuse(ev.Now)
		// The control rule asks the box's own answer to "Are we in
		// control?" on the same cadence, at most every 30 s.
		go s.evaluateControl(ev.Now)
	})
	bus.Subscribe(events.KindNotificationTest, func(e events.Event) {
		ev, ok := e.(events.NotificationTest)
		if !ok {
			return
		}
		err := s.SendTest()
		if ev.Reply != nil {
			select {
			case ev.Reply <- err:
			default:
			}
		}
	})
	bus.Subscribe(events.KindUpdateAvailable, func(e events.Event) {
		ev, ok := e.(events.UpdateAvailable)
		if !ok {
			return
		}
		// Dispatch in a goroutine for the same reason as HealthTick —
		// the bus is synchronous and Publish can block up to 10 s.
		go s.handleUpdateAvailable(ev)
		// The owners' phones hear only of a version they can install from
		// the app. The checker sends each version once, so no cooldown.
		if ev.Installable {
			go s.handleCatalogued(PushUpdateAvailable, ev.Version,
				map[string]string{"version": ev.Version})
		}
	})
	bus.Subscribe(events.KindDiskDamaged, func(e events.Event) {
		if ev, ok := e.(events.DiskDamaged); ok {
			go s.handleBoxNotice(EventDiskDamaged, ev.Summary, ev.At)
		}
	})
	bus.Subscribe(events.KindBackupOverdue, func(e events.Event) {
		if ev, ok := e.(events.BackupOverdue); ok {
			go s.handleBoxNotice(EventBackupOverdue, ev.Summary, ev.At)
		}
	})
	// The catalogue-worded events. Each producer already fires once per
	// real-world moment — the loadpoint latches, the boot version check —
	// so the rule adds only the operator's gate: enabled, priority,
	// cooldown. Words come from the catalogue and nowhere else.
	bus.Subscribe(events.KindChargingConnected, func(e events.Event) {
		if ev, ok := e.(events.ChargingConnected); ok {
			go s.handleConnected(ev.LoadpointID)
		}
	})
	bus.Subscribe(events.KindChargingGoalAtRisk, func(e events.Event) {
		if ev, ok := e.(events.ChargingGoalAtRisk); ok {
			go s.handleCatalogued(PushChargingGoalAtRisk, ev.LoadpointID, map[string]string{
				"target": strconv.Itoa(int(math.Round(ev.TargetSoC * 100))),
				"by":     ev.ByClock,
			})
		}
	})
	bus.Subscribe(events.KindChargingSessionComplete, func(e events.Event) {
		ev, ok := e.(events.ChargingSessionComplete)
		if !ok {
			return
		}
		go s.handleCatalogued(PushChargingSessionComplete, ev.LoadpointID,
			map[string]string{"kwh": strconv.FormatFloat(ev.KWh, 'f', 1, 64)})
	})
	bus.Subscribe(events.KindCarWhich, func(e events.Event) {
		if ev, ok := e.(events.CarWhich); ok {
			// The session names the plug-in the tap answers. The cars go
			// with the event to FTW Cloud once the uplink cuts their
			// opaque ids (docs/cars.md).
			go s.handleCatalogued(PushCarWhich, ev.LoadpointID, map[string]string{"session": ev.Session})
		}
	})
	bus.Subscribe(events.KindChargingInterrupted, func(e events.Event) {
		ev, ok := e.(events.ChargingInterrupted)
		if !ok {
			return
		}
		go s.handleCatalogued(PushChargingInterrupted, ev.LoadpointID, nil)
	})
	bus.Subscribe(events.KindUpdateInstalled, func(e events.Event) {
		ev, ok := e.(events.UpdateInstalled)
		if !ok {
			return
		}
		go s.handleCatalogued(PushUpdateInstalled, ev.Version,
			map[string]string{"version": ev.Version})
	})
}

// handleCatalogued gates and delivers one catalogue-worded event. device is
// the cooldown key's second half — the loadpoint for charging events, the
// version for updates — so one loadpoint's cooldown never silences another.
func (s *Service) handleCatalogued(kind, device string, args map[string]string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.cfg == nil || !s.cfg.Enabled {
		s.mu.Unlock()
		return
	}
	rule, ok := findRule(s.cfg.Events, kind)
	if !ok {
		// Rules saved before a release added this kind: the kind runs at
		// its default, as the API's rules document already shows it.
		rule, ok = findRule(DefaultRules(), kind)
	}
	if !ok || !rule.Enabled {
		s.mu.Unlock()
		return
	}
	key := kind + "|" + device
	now := s.now()
	if rule.CooldownS > 0 {
		if last, ok := s.lastFired[key]; ok && now.Sub(last) < time.Duration(rule.CooldownS)*time.Second {
			s.mu.Unlock()
			return
		}
	}
	s.lastFired[key] = now
	prio := rule.Priority
	if prio == 0 {
		prio = s.cfg.DefaultPriority
	}
	s.mu.Unlock()

	title, body, err := RenderPush(kind, args)
	if err != nil {
		// The catalogue promised a sentence the event could not finish.
		// Fail into the history, never onto a lock screen.
		slog.Warn("notifications: catalogue render failed", "event", kind, "err", err)
		s.bumpFailed()
		s.emitDispatched(kind, device, Message{Priority: prio}, "failed", err.Error())
		return
	}
	loadpointID := ""
	if strings.HasPrefix(kind, "charging.") || kind == PushCarWhich {
		// car.which names the charger whose car it asks about.
		loadpointID = device
	}
	s.deliver(kind, device, Message{
		Kind: kind, LoadpointID: loadpointID,
		Title:    title,
		Body:     body,
		Priority: prio,
		Tags:     splitTags(rule.Tags),
		Args:     args,
		At:       now,
	})
}

// handleUpdateAvailable dispatches a notification for a newly-discovered
// release, honoring the update_available rule's enabled/priority/
// cooldown settings. Keyed per Version so a new release isn't blocked
// by the previous one's cooldown.
func (s *Service) handleUpdateAvailable(ev events.UpdateAvailable) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.cfg == nil || !s.cfg.Enabled {
		s.mu.Unlock()
		return
	}
	rule, ok := findRule(s.cfg.Events, EventUpdateAvailable)
	if !ok || !rule.Enabled {
		s.mu.Unlock()
		return
	}
	cfg := s.cfg
	key := EventUpdateAvailable + "|" + ev.Version
	now := s.now()
	if rule.CooldownS > 0 {
		if last, ok := s.lastFired[key]; ok && now.Sub(last) < time.Duration(rule.CooldownS)*time.Second {
			s.mu.Unlock()
			return
		}
	}
	s.lastFired[key] = now
	s.mu.Unlock()

	data := templateData{
		EventType:       EventUpdateAvailable,
		Timestamp:       ev.At.UTC().Format(time.RFC3339),
		Version:         ev.Version,
		PreviousVersion: ev.PreviousVersion,
		ReleaseURL:      ev.ReleaseNotesURL,
	}
	s.dispatch(cfg, rule, data)
}

// handleBoxNotice sends what Core found wrong with the box itself. Rules saved
// before the kind existed have no entry for it and get the default, which is on.
func (s *Service) handleBoxNotice(eventType, detail string, at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg == nil || !cfg.Enabled {
		return
	}
	rule, ok := findRule(cfg.Events, eventType)
	if !ok {
		rule, _ = findRule(DefaultRules(), eventType)
	}
	if !rule.Enabled {
		return
	}
	s.dispatch(cfg, rule, templateData{
		EventType: eventType,
		Timestamp: at.UTC().Format(time.RFC3339),
		Detail:    detail,
	})
}

// evaluateFuse reads the live per-phase current snapshot and fires the
// fuse over-limit rules when a phase has been over its rating for at
// least that rule's threshold_s. State is per-phase: firstOverAt records
// when the over-window started, alreadyFired latches to fire once per
// outage per rule, and cooldownS rate-limits re-fires across quick
// recover/over cycles.
//
// Two rule names share this check: the operator template (fuse_over_limit)
// and the phone catalogue (fuse.over_limit). Each is gated on its own
// enabled bit so ntfy and the lock screen can be opted into separately.
func (s *Service) evaluateFuse(now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.cfg == nil || !s.cfg.Enabled {
		s.mu.Unlock()
		return
	}
	reader := s.fuseReader
	if reader == nil {
		s.mu.Unlock()
		return
	}
	amps, limitA, ok := reader()
	if !ok || limitA <= 0 {
		s.mu.Unlock()
		return
	}
	cfg := s.cfg
	type toFire struct {
		rule config.NotificationRule
		data templateData
	}
	var pending []toFire

	// Shared over-window: a phase is over or it isn't, independent of
	// which rule is watching. Reset once, then each enabled rule decides
	// against its own threshold and latch.
	for phase, a := range amps {
		if a <= limitA {
			delete(s.fuseFirstOverAt, phase)
			continue
		}
		if _, seen := s.fuseFirstOverAt[phase]; !seen {
			s.fuseFirstOverAt[phase] = now
		}
	}

	for _, typ := range []string{EventFuseOverLimit, PushFuseOverLimit} {
		rule, found := findRule(cfg.Events, typ)
		if !found || !rule.Enabled {
			continue
		}
		threshold := time.Duration(rule.ThresholdS) * time.Second
		if threshold == 0 {
			threshold = 30 * time.Second
		}
		for phase, a := range amps {
			key := typ + "|" + phase
			if a <= limitA {
				delete(s.alreadyFired, key)
				continue
			}
			first, seen := s.fuseFirstOverAt[phase]
			if !seen || now.Sub(first) < threshold {
				continue
			}
			if s.alreadyFired[key] {
				continue
			}
			if rule.CooldownS > 0 {
				if last, ok := s.lastFired[key]; ok && now.Sub(last) < time.Duration(rule.CooldownS)*time.Second {
					continue
				}
			}
			s.alreadyFired[key] = true
			s.lastFired[key] = now
			pending = append(pending, toFire{
				rule: rule,
				data: templateData{
					EventType: typ,
					Timestamp: now.UTC().Format(time.RFC3339),
					Duration:  humanDuration(now.Sub(first)),
					DurationS: int(now.Sub(first) / time.Second),
					Phase:     phase,
					Amps:      a,
					LimitA:    limitA,
				},
			})
		}
	}
	s.mu.Unlock()

	for _, f := range pending {
		s.dispatch(cfg, f.rule, f.data)
	}
}

func findRule(rules []config.NotificationRule, eventType string) (config.NotificationRule, bool) {
	for _, r := range rules {
		if r.Type == eventType {
			return r, true
		}
	}
	return config.NotificationRule{}, false
}

// Enabled reports whether the top-level toggle is on.
func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg != nil && s.cfg.Enabled
}

// Status returns a read-only snapshot for the UI.
func (s *Service) Status() Status {
	if s == nil {
		return Status{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Status{Sent: s.sent, Failed: s.failed}
	if s.cfg != nil {
		out.Enabled = s.cfg.Enabled
		out.Provider = s.cfg.Provider
		if s.cfg.Ntfy != nil {
			out.Server = s.cfg.Ntfy.Server
			out.Topic = s.cfg.Ntfy.Topic
		}
		out.RuleCount = len(s.cfg.Events)
	}
	if p, ok := s.pub.(Provider); ok {
		out.Providers = append(out.Providers, p.Name())
	}
	for _, pub := range s.always {
		if p, ok := pub.(Provider); ok {
			out.Providers = append(out.Providers, p.Name())
		}
	}
	for _, v := range s.activeAlert {
		if v {
			out.ActiveAlert++
		}
	}
	return out
}

// Observe is a compatibility wrapper; prefer the event-bus route.
func (s *Service) Observe(health map[string]telemetry.DriverHealth) {
	if s == nil {
		return
	}
	s.observeAt(health, s.now())
}

func (s *Service) observeAt(health map[string]telemetry.DriverHealth, now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.cfg == nil || !s.cfg.Enabled {
		s.mu.Unlock()
		return
	}
	rules := s.cfg.Events
	cfg := s.cfg
	type dispatch struct {
		rule config.NotificationRule
		data templateData
	}
	var pending []dispatch

	for _, rule := range rules {
		if !rule.Enabled || rule.Type == "" {
			continue
		}
		for driver, h := range health {
			var since time.Duration
			if h.LastSuccess != nil {
				since = now.Sub(*h.LastSuccess)
			} else if h.TickCount > 0 && !h.StartedAt.IsZero() {
				// Polled but never succeeded: measure from start, as the
				// watchdog does.
				since = now.Sub(h.StartedAt)
			}
			key := rule.Type + "|" + driver

			switch rule.Type {
			case EventDriverOffline, PushDriverOffline:
				threshold := time.Duration(rule.ThresholdS) * time.Second
				if threshold == 0 {
					threshold = time.Duration(DefaultThresholdS) * time.Second
				}
				// Cold start: never-started driver shouldn't alarm.
				if h.LastSuccess == nil && h.TickCount == 0 {
					continue
				}
				// Fresh — clear the per-outage latch so the NEXT outage
				// can fire. Don't touch activeAlert here: the recovered
				// rule consumes + clears it, and this branch may run
				// before the recovered branch in the same Observe pass.
				// If driver_recovered is DISABLED it would leak — a
				// post-pass cleanup below handles that case.
				if since < threshold {
					delete(s.alreadyFired, key)
					continue
				}
				if s.alreadyFired[key] {
					continue
				}
				if rule.CooldownS > 0 {
					if last, ok := s.lastFired[key]; ok && now.Sub(last) < time.Duration(rule.CooldownS)*time.Second {
						continue
					}
				}
				s.alreadyFired[key] = true
				s.activeAlert[driver] = true
				s.lastFired[key] = now
				pending = append(pending, dispatch{rule, s.buildData(driver, rule.Type, since, now)})
			case EventDriverRecovered:
				if !s.activeAlert[driver] {
					continue
				}
				stillStale := h.LastSuccess == nil || since > 30*time.Second
				if stillStale {
					continue
				}
				if rule.CooldownS > 0 {
					if last, ok := s.lastFired[key]; ok && now.Sub(last) < time.Duration(rule.CooldownS)*time.Second {
						delete(s.activeAlert, driver)
						continue
					}
				}
				delete(s.activeAlert, driver)
				s.lastFired[key] = now
				pending = append(pending, dispatch{rule, s.buildData(driver, rule.Type, since, now)})
			}
		}
	}
	// A battery that starts calibrating itself, once per calibration. Rules
	// saved before the type existed take its default, which is on.
	calibration, ok := findRule(rules, EventBatteryCalibrating)
	if !ok {
		calibration, _ = findRule(DefaultRules(), EventBatteryCalibrating)
	}
	for driver, h := range health {
		key := EventBatteryCalibrating + "|" + driver
		if !h.Calibrating {
			delete(s.alreadyFired, key)
			continue
		}
		if s.alreadyFired[key] {
			continue
		}
		s.alreadyFired[key] = true
		if !calibration.Enabled {
			continue
		}
		if last, ok := s.lastFired[key]; ok && calibration.CooldownS > 0 && now.Sub(last) < time.Duration(calibration.CooldownS)*time.Second {
			continue
		}
		s.lastFired[key] = now
		pending = append(pending, dispatch{calibration, s.buildData(driver, EventBatteryCalibrating, 0, now)})
	}
	// Per-rule (post per-driver loop): concurrent drivers offline.
	// This rule is ABOUT the fleet, not a single driver, so it can't
	// be evaluated inside the per-driver inner loop. We collect the
	// stale set once and decide whether the count crosses threshold.
	for _, rule := range rules {
		if !rule.Enabled || rule.Type != EventConcurrentDriversOffline {
			continue
		}
		threshS := time.Duration(rule.ThresholdS) * time.Second
		if threshS == 0 {
			threshS = time.Duration(DefaultThresholdS) * time.Second
		}
		threshN := rule.ThresholdN
		if threshN <= 0 {
			threshN = DefaultConcurrentThresholdN
		}
		var stale []string
		for d, h := range health {
			// Cold-start drivers don't count — same exception as
			// driver_offline. A driver that's never emitted yet
			// shouldn't pull the fleet into a fuse-blow alert.
			if h.LastSuccess == nil && h.TickCount == 0 {
				continue
			}
			var since time.Duration
			if h.LastSuccess != nil {
				since = now.Sub(*h.LastSuccess)
			}
			if h.LastSuccess == nil || since >= threshS {
				stale = append(stale, d)
			}
		}
		sort.Strings(stale)
		key := rule.Type + "|fleet"
		if len(stale) < threshN {
			// Healthy / partial outage — clear the latch so the
			// next concurrent failure can fire.
			delete(s.alreadyFired, key)
			continue
		}
		if s.alreadyFired[key] {
			continue
		}
		if rule.CooldownS > 0 {
			if last, ok := s.lastFired[key]; ok && now.Sub(last) < time.Duration(rule.CooldownS)*time.Second {
				continue
			}
		}
		s.alreadyFired[key] = true
		s.lastFired[key] = now
		td := templateData{
			Device:    strings.Join(stale, ", "),
			Devices:   stale,
			EventType: rule.Type,
			Timestamp: now.UTC().Format(time.RFC3339),
		}
		pending = append(pending, dispatch{rule, td})
	}
	// Post-pass: if no enabled driver_recovered rule exists, nothing
	// above ever clears activeAlert when a driver goes healthy again,
	// and Status().ActiveAlert would leak upward forever. Clean up
	// here for every driver whose telemetry is fresh. The 30 s window
	// mirrors the recovered rule's stillStale check.
	recoveredEnabled := false
	for _, r := range rules {
		if r.Enabled && r.Type == EventDriverRecovered {
			recoveredEnabled = true
			break
		}
	}
	if !recoveredEnabled {
		for driver := range s.activeAlert {
			h, ok := health[driver]
			if !ok || h.LastSuccess == nil {
				continue
			}
			if now.Sub(*h.LastSuccess) < 30*time.Second {
				delete(s.activeAlert, driver)
			}
		}
	}
	s.mu.Unlock()

	for _, d := range pending {
		s.dispatch(cfg, d.rule, d.data)
	}
}

// SendTest renders and publishes a synthetic notification through every
// installed transport. Errors when disabled, and when nothing was delivered
// anywhere — the operator pressed a button to learn whether a push arrives,
// and "no" must come back as words, not as a counter ticking somewhere.
func (s *Service) SendTest() error {
	if s == nil {
		return fmt.Errorf("notifications not configured")
	}
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg == nil || !cfg.Enabled {
		return fmt.Errorf("notifications disabled")
	}
	pubs := s.publishers()
	if len(pubs) == 0 {
		return fmt.Errorf("notifications: no publisher")
	}
	prio := cfg.DefaultPriority
	if prio <= 0 {
		prio = 3
	}
	msg := Message{
		Title:    "FTW: test notification",
		Body:     fmt.Sprintf("Test notification sent at %s.", time.Now().UTC().Format(time.RFC3339)),
		Priority: prio,
	}
	sent, errs := publishAll(pubs, msg)
	var err error
	if sent == 0 {
		if len(errs) > 0 {
			err = errors.Join(errs...)
		} else {
			err = fmt.Errorf("nothing to send: no provider configured and no push subscription stored")
		}
	}
	s.mu.Lock()
	if err != nil {
		s.failed++
	} else {
		s.sent++
	}
	s.mu.Unlock()
	if err != nil {
		s.emitDispatched("test", "", msg, "failed", err.Error())
	} else {
		s.emitDispatched("test", "", msg, "sent", "")
	}
	return err
}

// templateData is the {{.}} for rule templates.
type templateData struct {
	Device    string
	DeviceID  string
	Make      string
	Serial    string
	EventType string
	DurationS int
	Duration  string
	Timestamp string
	// Populated for update_available events only.
	Version         string
	PreviousVersion string
	ReleaseURL      string
	// Populated for fuse_over_limit events only.
	Phase  string  // "L1" | "L2" | "L3"
	Amps   float64 // current reading on that phase
	LimitA float64 // fuse rating (site.fuse.max_amps)
	// Populated for concurrent_drivers_offline only. Devices is the
	// sorted list of stale drivers; Device contains the same names
	// joined by ", " for the default body template.
	Devices []string
	// Populated for disk_damaged and backup_overdue: what is wrong and what
	// to do.
	Detail string
}

func (s *Service) buildData(driver, eventType string, since time.Duration, now time.Time) templateData {
	td := templateData{
		Device:    driver,
		EventType: eventType,
		DurationS: int(since / time.Second),
		Duration:  humanDuration(since),
		Timestamp: now.UTC().Format(time.RFC3339),
	}
	if s.lookup != nil {
		if id, mk, sn, ok := s.lookup(driver); ok {
			td.DeviceID = id
			td.Make = mk
			td.Serial = sn
		}
	}
	return td
}

func (s *Service) dispatchCatalogue(cfg *config.Notifications, rule config.NotificationRule, data templateData) {
	args := catalogueArgs(rule.Type, data)
	title, body, err := RenderPush(rule.Type, args)
	if err != nil {
		slog.Warn("notifications: catalogue render failed", "event", rule.Type, "err", err)
		s.bumpFailed()
		s.emitDispatched(rule.Type, data.Device, Message{Priority: rule.Priority}, "failed", err.Error())
		return
	}
	prio := rule.Priority
	if prio == 0 {
		prio = cfg.DefaultPriority
	}
	s.deliver(rule.Type, data.Device, Message{
		Kind:     rule.Type,
		Title:    title,
		Body:     body,
		Priority: prio,
		Tags:     splitTags(rule.Tags),
		Args:     args,
		Device:   data.Device,
		At:       s.now(),
	})
}

func catalogueArgs(kind string, data templateData) map[string]string {
	switch kind {
	case PushDriverOffline:
		return map[string]string{"name": data.Device}
	case PushFuseOverLimit:
		return map[string]string{"phase": data.Phase}
	default:
		return nil
	}
}

func (s *Service) dispatch(cfg *config.Notifications, rule config.NotificationRule, data templateData) {
	if _, ok := PushSentences[rule.Type]; ok {
		s.dispatchCatalogue(cfg, rule, data)
		return
	}
	titleTpl := rule.TitleTemplate
	if strings.TrimSpace(titleTpl) == "" {
		titleTpl = defaultTitleFor(rule.Type)
	}
	bodyTpl := rule.BodyTemplate
	if strings.TrimSpace(bodyTpl) == "" {
		bodyTpl = defaultBodyFor(rule.Type)
	}
	title, err := renderTemplate("title", titleTpl, data)
	if err != nil {
		slog.Warn("notifications: title render failed", "event", rule.Type, "err", err)
		s.bumpFailed()
		// Still emit a failed event so the history UI shows render
		// errors — otherwise operators see only the bumped Failed
		// counter with no trail of what broke.
		s.emitDispatched(rule.Type, data.Device,
			Message{Title: titleTpl, Body: bodyTpl, Priority: rule.Priority},
			"failed", "title render: "+err.Error())
		return
	}
	body, err := renderTemplate("body", bodyTpl, data)
	if err != nil {
		slog.Warn("notifications: body render failed", "event", rule.Type, "err", err)
		s.bumpFailed()
		s.emitDispatched(rule.Type, data.Device,
			Message{Title: strings.TrimSpace(title), Body: bodyTpl, Priority: rule.Priority},
			"failed", "body render: "+err.Error())
		return
	}
	prio := rule.Priority
	if prio == 0 {
		prio = cfg.DefaultPriority
	}
	msg := Message{
		Title:    strings.TrimSpace(title),
		Body:     strings.TrimSpace(body),
		Priority: prio,
		Tags:     splitTags(rule.Tags),
	}
	s.deliver(rule.Type, data.Device, msg)
}

// deliver fans one rendered message out to every installed transport and
// settles the counters and the history trail once for the lot.
func (s *Service) deliver(eventType, device string, msg Message) {
	s.deliverTo(eventType, device, msg, false)
}

// deliverTo is deliver for a message FTW Cloud may also hold: queued says
// its uplink waits to send it.
//
// One delivery anywhere counts as sent — the operator was told. A transport
// answering ErrNothingToSend was absent, not failing: web push with no
// stored subscription has not had a push fail. A message only FTW Cloud
// holds is queued, neither sent nor failed: the uplink sends it when it
// can, and may drop it. When every transport was absent, or none is
// installed — cold-start / reload can leave notifications enabled with no
// provider — nobody was told, and that stays a truthful failure in the
// history rather than a panic or a silence.
func (s *Service) deliverTo(eventType, device string, msg Message, queued bool) {
	pubs := s.publishers()
	sent, errs := publishAll(pubs, msg)
	switch {
	case sent > 0:
		if len(errs) > 0 {
			slog.Warn("notifications: some transports failed", "event", eventType, "err", errors.Join(errs...))
		}
		slog.Info("notifications: sent", "event", eventType, "driver", device)
		s.bumpSent()
		s.emitDispatched(eventType, device, msg, "sent", "")
	case queued:
		if len(errs) > 0 {
			slog.Warn("notifications: some transports failed", "event", eventType, "err", errors.Join(errs...))
		}
		slog.Info("notifications: queued for FTW Cloud", "event", eventType, "driver", device)
		s.emitDispatched(eventType, device, msg, "queued", "")
	case len(errs) > 0:
		err := errors.Join(errs...)
		slog.Warn("notifications: publish failed", "event", eventType, "driver", device, "err", err)
		s.bumpFailed()
		s.emitDispatched(eventType, device, msg, "failed", err.Error())
	case len(pubs) > 0:
		slog.Warn("notifications: no phone or service to send to", "event", eventType, "driver", device)
		s.bumpFailed()
		s.emitDispatched(eventType, device, msg, "failed", "no phone or service to send to")
	default:
		slog.Warn("notifications: no publisher installed — skipping", "event", eventType, "driver", device)
		s.bumpFailed()
		s.emitDispatched(eventType, device, msg, "failed", "no publisher installed")
	}
}

// PublishTimeout bounds one transport's Publish. Each transport has its own,
// and they run side by side, so a gateway that hangs costs only itself.
const PublishTimeout = 10 * time.Second

// publishAll hands msg to every transport at once, each under its own
// timeout, and counts the outcome. ErrNothingToSend is absence, not failure.
func publishAll(pubs []Publisher, msg Message) (sent int, errs []error) {
	results := make([]error, len(pubs))
	var wg sync.WaitGroup
	for i, pub := range pubs {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), PublishTimeout)
			defer cancel()
			results[i] = pub.Publish(ctx, msg)
		})
	}
	wg.Wait()
	for _, err := range results {
		switch {
		case err == nil:
			sent++
		case errors.Is(err, ErrNothingToSend):
		default:
			errs = append(errs, err)
		}
	}
	return sent, errs
}

// emitDispatched publishes a NotificationDispatched event for history
// loggers + future audit subscribers. Safe when the bus is nil.
func (s *Service) emitDispatched(eventType, driver string, m Message, status, errStr string) {
	s.mu.Lock()
	bus := s.bus
	s.mu.Unlock()
	if bus == nil {
		return
	}
	bus.Publish(events.NotificationDispatched{
		Time:      time.Now(),
		EventType: eventType,
		Driver:    driver,
		Title:     m.Title,
		Body:      m.Body,
		Priority:  m.Priority,
		Status:    status,
		Error:     errStr,
	})
}

func (s *Service) bumpSent() {
	s.mu.Lock()
	s.sent++
	s.mu.Unlock()
}

func (s *Service) bumpFailed() {
	s.mu.Lock()
	s.failed++
	s.mu.Unlock()
}

// EventDefaults returns the built-in title/body template for every known
// event type. Exposed via the API so the UI can pre-fill form inputs
// with exactly what the backend will render when the operator leaves the
// custom template blank.
func EventDefaults() map[string]struct {
	Title string `json:"title"`
	Body  string `json:"body"`
} {
	types := []string{EventDriverOffline, EventDriverRecovered, EventUpdateAvailable, EventFuseOverLimit}
	out := make(map[string]struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}, len(types))
	for _, t := range types {
		out[t] = struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}{Title: defaultTitleFor(t), Body: defaultBodyFor(t)}
	}
	return out
}

func defaultTitleFor(eventType string) string {
	switch eventType {
	case EventDriverOffline:
		return "FTW: {{.Device}} offline"
	case EventDriverRecovered:
		return "FTW: {{.Device}} recovered"
	case EventUpdateAvailable:
		return "FTW: update {{.Version}} available"
	case EventFuseOverLimit:
		return "FTW: {{.Phase}} over fuse limit"
	case EventConcurrentDriversOffline:
		return "FTW: {{len .Devices}} drivers offline (likely fuse / outage)"
	case EventDiskDamaged:
		return "FTW: problem with the box's disk"
	case EventBackupOverdue:
		return "FTW: no new backup"
	case EventBatteryCalibrating:
		return "FTW: {{.Device}} is calibrating"
	}
	return "FTW: {{.EventType}}"
}

func defaultBodyFor(eventType string) string {
	switch eventType {
	case EventDriverOffline:
		return "{{.Device}} has not reported telemetry for {{.Duration}}."
	case EventDriverRecovered:
		return "{{.Device}} is reporting telemetry again."
	case EventUpdateAvailable:
		return "Version {{.Version}} is available (running {{.PreviousVersion}}). {{.ReleaseURL}}"
	case EventFuseOverLimit:
		return "{{.Phase}} draw {{printf \"%.1f\" .Amps}} A exceeded the {{printf \"%.0f\" .LimitA}} A fuse for {{.Duration}}."
	case EventConcurrentDriversOffline:
		return "{{len .Devices}} drivers went silent at once: {{.Device}}. Check the fuse / breaker / wifi."
	case EventDiskDamaged, EventBackupOverdue:
		return "{{.Detail}}"
	case EventBatteryCalibrating:
		return "{{.Device}} is calibrating its battery and controls itself until it is done. It does not follow FTW's limits meanwhile, its maximum charge power included, so it may charge harder than you set. FTW takes it back when the calibration ends."
	}
	return "{{.EventType}} for {{.Device}}"
}

func renderTemplate(name, tpl string, data any) (string, error) {
	t, err := template.New(name).Parse(tpl)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func splitTags(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// humanDuration formats a duration in the short style used in defaults.
func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}
