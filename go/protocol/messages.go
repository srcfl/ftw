package protocol

// Message type strings. Stable for the life of the protocol.
const (
	MsgHello            = "hello"
	MsgHelloOK          = "hello_ok"
	MsgSub              = "sub"
	MsgSnap             = "snap"
	MsgDelta            = "delta"
	MsgTick             = "tick"
	MsgPlanGet          = "plan.get"
	MsgPlan             = "plan"
	MsgCmd              = "cmd"
	MsgCmdAck           = "cmd.ack"
	MsgCmdResult        = "cmd.result"
	MsgEvent            = "event"
	MsgError            = "error"
	MsgSessionTerminate = "session.terminate"
	MsgPriceGet         = "price.get"
	MsgPrice            = "price"
	MsgHistQuery        = "hist.query"
	MsgHistChunk        = "hist.chunk"
	MsgHistEnd          = "hist.end"
	MsgAPIReq           = "api.req"
	MsgAPIHead          = "api.head"
	MsgAPIChunk         = "api.chunk"
	MsgAPIEnd           = "api.end"
	// MsgNow is a watch's read of the home over the exchange, and the box's
	// answer to it (ADR 0009). The same type both ways, as tick is.
	MsgNow = "now"
	// MsgPriceSummary is the answer to price.summary.get, whose name lives
	// in contract/registry.yaml as MsgPriceSummaryGet.
	MsgPriceSummary = "price.summary"
)

// Operations a client may ask for, from contract/registry.yaml `ops` — the
// scope each demands lives there too, and TestRegistryOpsMatchCommandTable
// reads the pair back against defaultOps().
const (
	// OpSetMode changes the site operating mode. It goes through the same
	// mode validation the API and Home Assistant use — a second validator
	// here would be a second place for the two to disagree.
	OpSetMode                 = "site.mode.set"
	OpBatteryGoalSet          = "battery.goal.set"
	OpBatteryReserveSet       = "battery.reserve.set"
	OpBatterySocBandSet = "battery.soc_band.set"
	// OpBatteryHold charges, discharges or pauses the batteries for at most
	// 30 minutes, or ends that with `clear`. The hold the HTTP route
	// installs.
	OpBatteryHold = "battery.hold"
	// OpPVHold keeps the solar at or under a limit for at most 30 minutes,
	// or ends that with `clear`. It only lowers: the plan's limit and the
	// protective ones go on under it.
	OpPVHold = "pv.hold"
	// OpBatterySelfTestStart steps one battery for about three minutes and
	// learns its response, as POST /api/self_tune/start does.
	OpBatterySelfTestStart = "battery.selftest.start"
	// OpSiteLimitsSet sets the hourly import limit, the import limit in peak
	// shaving and the grid power to aim for, any of the three.
	OpSiteLimitsSet = "site.limits.set"
	// OpDriverControl sets one control a driver declares, for a time, or
	// hands the device back to itself with `release`.
	OpDriverControl = "driver.control"
	// OpPlannerPrefsSet stores the household safety factor and battery-export
	// permission. The box maps that permission onto a planner mode; the
	// caller does not name the mode.
	OpPlannerPrefsSet = "planner.prefs.set"
	// OpSiteTimeZonePropose offers the client's time zone as the household
	// clock. The box stores it only while it keeps no zone of its own, and
	// restarts to run on it; a box that keeps one answers E_PRECONDITION
	// with the zone it keeps in args.tz.
	OpSiteTimeZonePropose = "site.time_zone.propose"
	// OpLoadpointHold pins one EV loadpoint to a fixed charging power, or
	// releases it with `clear`. The same manual hold the HTTP route
	// installs, reached through this door's gates instead of a verb.
	OpLoadpointHold = "loadpoint.hold"
	// OpLoadpointBoost lets the house battery boost the car under a bounded
	// lease, or withdraws it with `cancel`. Same lease and same preflight
	// as the HTTP route.
	OpLoadpointBoost = "loadpoint.boost"
	// OpLoadpointSoCSet corrects the car's current state of charge, a
	// fraction in [0,1], the way POST /api/loadpoints/{id}/soc does: the
	// session's estimate is re-anchored and the plan remade from it.
	OpLoadpointSoCSet = "loadpoint.soc.set"
	// OpLoadpointSurplusOnlySet turns PV-only charging on or off for one
	// loadpoint — the `surplus_only` field of the HTTP target route, and
	// only that field: the target level and its deadline have no command.
	OpLoadpointSurplusOnlySet = "loadpoint.surplus_only.set"
)

// BoxMode is what the box is able to offer this session.
type BoxMode string

const (
	// BoxModeFull — everything the box supports.
	BoxModeFull BoxMode = "full"
	// BoxModeFloor — the frozen subset, because the app is too old.
	BoxModeFloor BoxMode = "floor"
	// BoxModeBooting — still starting; no subscription yet.
	BoxModeBooting BoxMode = "booting"
	// BoxModeReadonly — the grant carries no write scope.
	BoxModeReadonly BoxMode = "readonly"
)

// --------------------------------------------------------------------------
// Handshake
// --------------------------------------------------------------------------

// Hello is the client's opening message.
type Hello struct {
	// Proto is a range, never an equality demand. That is what avoids a
	// version wall.
	Proto   ProtoRange `cbor:"proto"`
	App     AppInfo    `cbor:"app"`
	Locales []string   `cbor:"locales"`
	// Sub folds the first telemetry subscription into the hello. Older boxes
	// ignore this additive field; subscribed in hello_ok tells a newer app whether
	// it still needs to send the ordinary sub message.
	Sub *Sub `cbor:"sub,omitempty"`
	// Code is a watch's pairing code, sent once, in the hello that rides in
	// the exchange's handshake message 1. A phone's code travels as the
	// whole of its message 1 payload instead, and a paired watch sends none.
	Code []byte `cbor:"code,omitempty"`
}

type ProtoRange struct {
	Min int `cbor:"min"`
	Max int `cbor:"max"`
}

type AppInfo struct {
	Build string `cbor:"build"`
	UA    string `cbor:"ua"`
}

// HelloOK answers it.
//
// Sent on the bulk lane, not lane 0. It carries the capability list and the
// mode catalogue, both of which vary in size with what the box supports, and
// lane 0 exists precisely so that its frames do not vary in size with
// anything. A handshake already announces itself by happening, so a variable
// length here leaks nothing that was not already visible.
type HelloOK struct {
	// Proto is the negotiated version. ProtoFloor means the app is too old
	// for full mode and should degrade to the frozen subset.
	Proto int     `cbor:"proto"`
	Mode  BoxMode `cbor:"mode"`
	Box   BoxInfo `cbor:"box"`
	Clock Clock   `cbor:"clock"`
	// Caps is presence, not levels. Absent means hide the feature.
	Caps     []string `cbor:"caps"`
	CapsHash string   `cbor:"capsHash"`
	// Modes is every mode this box accepts, in its own presentation order,
	// straight from the box's mode catalogue. Field 1 in the telemetry stream
	// carries an index into this list, which is what keeps lane 0 numeric
	// and its frames a fixed size.
	Modes []ModeInfo `cbor:"modes"`
	// Boot is present only while the box is still starting. A VACUUM can
	// take minutes; saying so beats a spinner that looks hung.
	Boot *BootProgress `cbor:"boot,omitempty"`
	Hint string        `cbor:"hint,omitempty"`
	// Role and Scopes are what this enrolment holds. The app uses them for
	// one thing: deciding what to draw. The app hiding a button is
	// presentation — if the app is wrong and shows it, the box refuses it.
	//
	// Both are sent, and the redundancy is deliberate. Role alone would make
	// the app read a role table it has no reason to hold; the expanded list
	// alone would leave the app unable to say "viewer" in a sentence.
	Role   string   `cbor:"role"`
	Scopes []string `cbor:"scopes"`
	// Subscribed says the optional subscription carried by Hello was accepted.
	// False also covers an older box, where this additive field is absent.
	Subscribed bool `cbor:"subscribed,omitempty"`
	// Cloud is what the phone needs to read this home from FTW Cloud. Every
	// role gets it, and only while an owner has FTW Cloud on. Absent means
	// off, or an older box.
	Cloud *CloudSession `cbor:"cloud,omitempty"`
}

// ExchangeHelloOK answers a watch's hello on the exchange, in handshake
// message 2 (ADR 0009, decision 2).
//
// It carries what a watch needs and nothing more. The capability list and the
// mode catalogue stay on the stream: a watch sends cmd and now, and nothing it
// shows needs them. The smallest bulk bucket it fits, normally 1 KiB; its size
// follows the house's equipment, never what happens in the house.
type ExchangeHelloOK struct {
	Proto  int      `cbor:"proto"`
	Mode   BoxMode  `cbor:"mode"`
	Clock  Clock    `cbor:"clock"`
	Role   string   `cbor:"role"`
	Scopes []string `cbor:"scopes"`
	// Rev is the site's controlRev. A command carries the rev it expects, and
	// the exchange has no snapshot to learn it from.
	Rev uint64 `cbor:"rev"`
	// Cloud is what the watch needs to read FTW Cloud on its own, while an
	// owner has FTW Cloud on. Absent means off.
	Cloud *CloudSession `cbor:"cloud,omitempty"`
}

// CloudSession lets a phone check and read what FTW Cloud serves it. It comes
// from the box over Noise and never from the service, so the service cannot
// sign for the box, swap its key or rename a source.
type CloudSession struct {
	// PK is the box's FTW Cloud public key, the 65-byte uncompressed P-256
	// point. Every box envelope from the service verifies with it.
	PK []byte `cbor:"pk"`
	// Home is the home id at the service, cut from PK.
	Home string `cbor:"home"`
	// Boot is the uplink's current 16-byte boot id. With hello_ok's
	// clock.uptimeMs it anchors the times in box envelopes: both count from
	// the same process start.
	Boot []byte `cbor:"boot"`
	// Sources maps each opaque source id to its source id in this protocol,
	// the driver name.
	Sources map[string]string `cbor:"sources"`
	// Loadpoints maps each opaque loadpoint id to the loadpoint id.
	Loadpoints map[string]string `cbor:"loadpoints"`
	// Cars maps each opaque car id to the car's id. Absent from a box
	// without cars.
	Cars map[string]string `cbor:"cars,omitempty"`
}

// HintAppUpdate tells the app it is behind. It is a hint, not an error: the
// session still works, on the frozen subset.
const HintAppUpdate = "app_update"

type BoxInfo struct {
	ID    string `cbor:"id"`
	Build string `cbor:"build"`
	TZ    string `cbor:"tz"`
}

// Clock is how the app anchors every age it renders.
//
// SyncedAtMs is wall clock and may be nonsense before NTP answers; UptimeMs
// never is, which is why it and not the wall clock is what ages are measured
// against.
type Clock struct {
	Source     string `cbor:"source"`
	SyncedAtMs int64  `cbor:"syncedAtMs"`
	UptimeMs   int64  `cbor:"uptimeMs"`
}

// ModeInfo is one mode as the box presents it. The wire shape of the box's
// control.ModeInfo.
type ModeInfo struct {
	Key     string `cbor:"key"`
	Label   string `cbor:"label"`
	Tooltip string `cbor:"tooltip"`
	Tier    string `cbor:"tier"`
}

// BootProgress is what the box is busy with before it can serve telemetry.
type BootProgress struct {
	Phase string `cbor:"phase"`
	Pct   int    `cbor:"pct"`
	// EtaMs is nil when the box genuinely cannot estimate. A made-up number
	// here is worse than none.
	EtaMs *int64 `cbor:"etaMs"`
}

// Boot phases.
const (
	BootPhaseVacuum  = "vacuum"
	BootPhaseMigrate = "migrate"
	BootPhaseDrivers = "drivers"
)

// --------------------------------------------------------------------------
// Telemetry
// --------------------------------------------------------------------------

// Sub starts the telemetry stream.
type Sub struct {
	// Bucket is the lane 0 frame size, fixed by the first subscription: 256 or
	// 512. A later sub may change only Hz.
	Bucket int `cbor:"bucket"`
	// Hz is the cadence: 1 in the foreground, 0.2 when the document is hidden.
	// The app sends another sub when its visibility changes.
	Hz float64 `cbor:"hz"`
}

// SourceWire is one device's freshness.
//
// Readings point at a source rather than carrying their own timestamp. That
// keeps a delta at tens of bytes while still answering the question people
// actually have: the box is fine, but the inverter went quiet 40 seconds ago.
type SourceWire struct {
	Kind string `cbor:"kind"`
	Name string `cbor:"name"`
	// LastOkMs is box uptime at the last good reading, not wall clock.
	LastOkMs     int64       `cbor:"lastOkMs"`
	StaleAfterMs int64       `cbor:"staleAfterMs"`
	State        SourceState `cbor:"state"`
}

// FieldDef is one entry of the field dictionary. The client caches it across
// sessions, which is why deltas can be bare id-to-value pairs.
// Unit and SrcID are pointers so that "this field has none" reaches the app as
// CBOR null rather than an empty string. The app's type says `string | null`,
// and a field whose source is the empty string would look like a source id
// nobody can resolve.
type FieldDef struct {
	Name string  `cbor:"name"`
	Unit *string `cbor:"unit"`
	// SrcID is the source this field's freshness comes from. Null for
	// fields the box computes itself, such as the mode.
	SrcID *string `cbor:"srcId"`
}

// Snap is a full site snapshot. Bulk lane: it carries the dictionary and every
// source, so its size depends on how many devices the site has.
type Snap struct {
	UptimeMs int64 `cbor:"uptimeMs"`
	// ControlRev is monotonic per site, bumped by every mutation of
	// controllable state. A command carries the rev it expected.
	ControlRev uint64                `cbor:"controlRev"`
	Dict       map[string]FieldDef   `cbor:"dict"`
	Fields     map[string]int64      `cbor:"fields"`
	Sources    map[string]SourceWire `cbor:"sources"`
	// DispatchBlockedBy names the sources currently stopping dispatch. It
	// connects to the box's own invariant that stale meter data stops
	// dispatch, so the app can say why nothing is happening rather than
	// looking broken.
	DispatchBlockedBy []string `cbor:"dispatchBlockedBy"`
}

// Delta carries only what moved.
type Delta struct {
	Seq      uint64           `cbor:"seq"`
	UptimeMs int64            `cbor:"uptimeMs"`
	Fields   map[string]int64 `cbor:"fields"`
	// Sources is usually absent, because source state changes rarely. But
	// when a device goes quiet mid-session this is the only way the client
	// hears about it, so "rarely" must never become "only in the snapshot".
	Sources map[string]SourceWire `cbor:"sources,omitempty"`
	// DispatchBlockedBy travels with Sources; the two always move together.
	// Empty is news, that dispatch runs again, and is sent; only nil, for a
	// delta that says nothing of the sources, is left out.
	DispatchBlockedBy []string `cbor:"dispatchBlockedBy,omitzero"`
}

// Tick says nothing changed.
//
// Sent anyway, in the same bucket. Over the relay it goes on every pulse:
// silence would tell the relay operator that nothing happened in the house
// that second. Through FTW Cloud it is the beat that goes when nothing has
// moved for the subscribed period, so the phone can tell a quiet house from
// a lost session.
type Tick struct {
	Seq      uint64 `cbor:"seq"`
	UptimeMs int64  `cbor:"uptimeMs"`
}

// Now is the home as the Now screen shows it, answered on the exchange in one
// lane 0 frame (ADR 0009, decision 2). A watch reads it when FTW Cloud is off.
//
// The request is a now with an empty body. What does not fit the frame is
// left out and the frame flagged TRUNC, as a delta is.
type Now struct {
	UptimeMs int64 `cbor:"uptimeMs"`
	// ControlRev is the site's controlRev, which a command expects.
	ControlRev uint64 `cbor:"controlRev"`
	// Fields are the frozen fields, as a snapshot carries them.
	Fields map[string]int64 `cbor:"fields"`
	// Sources are keyed by the frozen source fields, 7 for the grid, 8 for
	// PV and 9 for the battery, so a watch with no field dictionary can still
	// age each reading.
	Sources map[string]NowSource `cbor:"sources"`
	// DispatchBlockedBy names the sources stopping dispatch, as a snapshot
	// does. A watch that sees it knows a charge will be refused.
	DispatchBlockedBy []string `cbor:"dispatchBlockedBy"`
	// Loadpoints are the box's chargers, in its configured order.
	Loadpoints []NowLoadpoint `cbor:"loadpoints"`
}

// NowSource is one source's freshness, without its name.
type NowSource struct {
	State SourceState `cbor:"state"`
	// AgeMs is box uptime since the last good reading, or -1 for none.
	AgeMs int64 `cbor:"ageMs"`
}

// NowLoadpoint is one charger as a watch draws it.
type NowLoadpoint struct {
	ID      string `cbor:"id"`
	Plugged bool   `cbor:"plugged"`
	// SocPermille is the car's level, absent when the box does not know it.
	SocPermille *int64 `cbor:"socPermille,omitempty"`
	// PowerW is the charger's draw, positive while charging.
	PowerW int64 `cbor:"powerW"`
	// The car on the charger (docs/cars.md): SocPermille is its level, and
	// these say where the level came from and how the box knows the car.
	// While the box asks, Session names the plug-in a tap answers and Choose
	// lists the cars a tap may pick. To fit lane 0, car ids travel here as
	// their 16 bytes, the 32 hex digits decoded: an asking charger with four
	// cars takes about 180 B of the 512 B frame.
	SocSource       string   `cbor:"socSource,omitempty"`
	SocAgeS         *int64   `cbor:"socAgeS,omitempty"`
	SocEstimate     bool     `cbor:"socEstimate,omitempty"`
	Session         string   `cbor:"session,omitempty"`
	CarID           []byte   `cbor:"carId,omitempty"`
	CarIdentifiedBy string   `cbor:"carIdentifiedBy,omitempty"`
	CarCorrected    bool     `cbor:"carCorrected,omitempty"`
	Choose          [][]byte `cbor:"choose,omitempty"`
}

// --------------------------------------------------------------------------
// Commands
// --------------------------------------------------------------------------

// Guard is a precondition re-evaluated against fresh state at the dispatch
// boundary, not against the state the user was looking at.
type Guard struct {
	Fid   Fid     `cbor:"fid"`
	Op    string  `cbor:"op"`
	Value float64 `cbor:"value"`
}

// Guard comparison operators.
const (
	GuardLT  = "lt"
	GuardLTE = "lte"
	GuardGT  = "gt"
	GuardGTE = "gte"
)

// Cmd is an intent, not an instruction to hardware.
type Cmd struct {
	// CmdID is a UUIDv7 idempotency key. The box keeps it 24 h so a retry
	// cannot act twice.
	CmdID string         `cbor:"cmdId"`
	Op    string         `cbor:"op"`
	Args  map[string]any `cbor:"args"`
	// NotValidAfterMs is mandatory, in box uptime. A command queued offline
	// must never execute blindly later: "charge at 10 kW" arriving three
	// hours late is a different instruction than the one the user gave.
	NotValidAfterMs int64  `cbor:"notValidAfterMs"`
	Expect          Expect `cbor:"expect"`
}

type Expect struct {
	Rev    uint64  `cbor:"rev"`
	Guards []Guard `cbor:"guards"`
}

// CmdAck says the dispatcher accepted the intent. It is not proof the hardware
// moved.
type CmdAck struct {
	CmdID   string `cbor:"cmdId"`
	LeaseID string `cbor:"leaseId"`
	// ExpiresAtMs is absolute box uptime.
	ExpiresAtMs int64 `cbor:"expiresAtMs"`
}

// Command outcomes.
const (
	CmdApplied     = "applied"
	CmdRejected    = "rejected"
	CmdExpired     = "expired"
	CmdSuperseded  = "superseded"
	CmdUnconfirmed = "unconfirmed"
)

// CmdResult is what actually happened.
//
// Observed is present only when the driver read the value back. The echo of a
// requested value is never sent as confirmation — that is the whole difference
// between knowing a command was heard and knowing it happened.
type CmdResult struct {
	CmdID    string     `cbor:"cmdId"`
	State    string     `cbor:"state"`
	Observed *Observed  `cbor:"observed,omitempty"`
	Error    *ErrorBody `cbor:"error,omitempty"`
	// Car is the car as the box holds it after a car op, and Charger the
	// charger's car after session.car.set (docs/cars.md): read back, never
	// the request's echo.
	Car     *Car        `cbor:"car,omitempty"`
	Charger *ChargerCar `cbor:"charger,omitempty"`
}

type Observed struct {
	Value float64 `cbor:"value"`
	Src   string  `cbor:"src"`
	// UptimeMs is when the value was read back.
	UptimeMs int64 `cbor:"uptimeMs"`
}

// ObservedSrcCore names the box itself as the source of a read-back value, for
// state the box holds rather than a device reports.
const ObservedSrcCore = "core"

// --------------------------------------------------------------------------
// Plan
// --------------------------------------------------------------------------

// PlanReason is why a slot looks the way it does.
//
// A stable code, never prose: the box has no idea what language anyone reads,
// and the app owns every word the user sees.
type PlanReason string

const (
	ReasonCheapImport     PlanReason = "cheap_import"
	ReasonExpensiveImport PlanReason = "expensive_import"
	ReasonSolarSurplus    PlanReason = "solar_surplus"
	ReasonPeakShaving     PlanReason = "peak_shaving"
	ReasonReserveHeld     PlanReason = "reserve_held"
	ReasonExportPaid      PlanReason = "export_paid"
	ReasonIdle            PlanReason = "idle"
)

// PlanSlot is one settlement slot of intent.
type PlanSlot struct {
	// StartMs is wall clock, because these are future times a person reads.
	StartMs int64 `cbor:"startMs"`
	// DurationMs is 15 minutes on the box today. Do not assume it.
	DurationMs int64 `cbor:"durationMs"`
	// BatteryW and GridW follow the site convention: positive is power into
	// the site, so a positive BatteryW charges and a negative GridW exports.
	BatteryW int64 `cbor:"batteryW"`
	GridW    int64 `cbor:"gridW"`
	// PriceMinor is the import price in minor units per kWh, nil when the
	// slot's price is not known.
	PriceMinor *int64     `cbor:"priceMinor"`
	Reason     PlanReason `cbor:"reason"`
	// SocPermille is the battery's planned level at the end of the slot, in
	// thousandths, absent when the planner gave none. The same name and unit
	// as the FTW Cloud plan class. An older app ignores it.
	SocPermille *int64 `cbor:"socPermille,omitempty"`
}

// Plan is what the box intends to do.
//
// Intent, not prophecy. The box revalidates against fresh state every tick, so
// a plan is what it currently means to do.
type Plan struct {
	Rev uint64 `cbor:"rev"`
	// UptimeMs is box uptime when the plan was made.
	UptimeMs int64      `cbor:"uptimeMs"`
	Slots    []PlanSlot `cbor:"slots"`
	// Stale is set when the planner could not run and the box fell back.
	// "Nothing is scheduled" and "we do not know what is scheduled" are
	// different sentences and only one of them would be honest here.
	Stale bool `cbor:"stale"`
	// CeilingW is the import ceiling being defended, nil when there is none.
	CeilingW *int64 `cbor:"ceilingW"`
	// Chargers is each charger's share of this plan, as GET /api/loadpoints
	// reports it, so a plan the box pushes redraws the charger without a
	// read. Absent on a box with no chargers or no planner. An older app
	// ignores it.
	Chargers []PlanCharger `cbor:"chargers,omitempty"`
	// CautionOff is set when the household's planning style asks for
	// forecast caution and this plan uses the point forecast instead,
	// because the caution inputs were invalid or a cautious plan could not
	// keep the plan's limits and departure goals. The box sets it again on
	// every replan and clears it once caution works. An older app ignores it.
	CautionOff bool `cbor:"cautionOff,omitempty"`
	// Heat is each heat zone's plan (docs/adr/0012), from the box's last
	// heat plan. Absent on a box with no heat zones. An older app ignores
	// it.
	Heat []PlanHeatZone `cbor:"heat,omitempty"`
}

// PlanHeatZone is one heat zone's share of the plan: the value the plan
// holds on the zone's control and the electricity it expects the zone to
// draw, slot by slot.
type PlanHeatZone struct {
	// ID keys the zone. A phone gets the zone's name, which is unique on
	// the box; an agent gets an opaque id and no name.
	ID   string `cbor:"id"`
	Name string `cbor:"name,omitempty"`
	// Write is set while the box holds the zone's control and writes the
	// plan to it. Unset, the plan is shadow: what the box would do. Nothing
	// is sent and the device runs itself, so a client must not show it as
	// control.
	Write bool `cbor:"write"`
	// Strategy says what a value is: "setpoint" is the temperature in °C
	// the device regulates the zone to, "curve_offset" the steps added to
	// the device's heat curve. Empty when the zone has no plan.
	Strategy string `cbor:"strategy,omitempty"`
	// StartMs is when the first slot starts, wall clock, and SlotMs how
	// long each slot is. Both are 0 when the zone has no plan.
	StartMs int64 `cbor:"startMs"`
	SlotMs  int64 `cbor:"slotMs"`
	// Values and ElecWh run slot by slot from StartMs and are equally
	// long. ElecWh is the electricity the plan expects the zone to draw in
	// the slot. Both are empty when the box could not plan the zone.
	Values []float64 `cbor:"values"`
	ElecWh []int64   `cbor:"elecWh"`
}

// PlanCharger is one charger's share of the plan. Keyed by the charger,
// never by a car: a car visits chargers (docs/cars.md, srcfl/ftw#1647).
type PlanCharger struct {
	// ID is the charger's loadpoint id.
	ID string `cbor:"id"`
	// CarID is the session's car, empty while the box does not know which
	// one is plugged in. Always empty until Core keeps cars. A change of
	// it is a plan input: whatever applies session.car.set requests a
	// replan, and the plan reaches the phone as every replan does.
	CarID     string `cbor:"carId,omitempty"`
	PluggedIn bool   `cbor:"pluggedIn"`
	// Pending is set while a newer plan is being made; the windows are then
	// the plan the box goes on acting on until the new one lands. Outdated
	// is set with it, and alone when the plan is not one the box acts on;
	// without Pending the windows are then empty.
	Pending  bool `cbor:"pending"`
	Outdated bool `cbor:"outdated"`
	// GridDeferred says grid-funded charging waits for prices that reach
	// the deadline, as grid_deferred on the HTTP route.
	GridDeferred bool `cbor:"gridDeferred"`
	// GoalRev changes when the charger's goal, ready time, schedule or
	// solar-only choice changes, wherever that was done.
	GoalRev uint32 `cbor:"goalRev"`
	// Windows are the charging windows still ahead, the next one first.
	Windows []PlanChargerWindow `cbor:"windows"`
	// TotalWh is what the plan still means to deliver across its horizon.
	TotalWh int64 `cbor:"totalWh"`
	// ShortfallWh is how far short of the goal the plan leaves the car, in
	// battery watt-hours. Absent when the plan has no goal for it.
	ShortfallWh *int64 `cbor:"shortfallWh,omitempty"`
	// Slots are the slots of Windows, the slot running now first: what the
	// plan charges in each. Slots back to back with the same W, GridW and
	// level are one run. A plan too large for its bucket ends them with its
	// last plan slot, then cuts their far end, to none if it must, and never
	// cuts a plan slot for them. Absent when the plan charges nothing, and
	// from a box that predates them. An older app ignores them.
	Slots []PlanChargerSlot `cbor:"slots,omitempty"`
	// CostMinor is what the plan expects the charge in TotalWh to cost, in
	// the minor units of the plan's prices: import at each slot's price,
	// and power from the site's own at the export price the site gives up.
	// Power it would spill or curtail is free. Energy only, never a power
	// fee. Absent when the plan charges nothing or a price is unknown.
	CostMinor *int64 `cbor:"costMinor,omitempty"`
	// SocEstimate is set when the slots carry the car's level: the box's
	// estimate, counted from the level it has now. Absent without levels.
	SocEstimate bool `cbor:"socEstimate,omitempty"`
}

// PlanChargerWindow is one stretch the plan charges on a charger. Wall
// clock.
type PlanChargerWindow struct {
	StartMs int64 `cbor:"startMs"`
	EndMs   int64 `cbor:"endMs"`
	Wh      int64 `cbor:"wh"`
}

// PlanChargerSlot is one slot, or a run of alike slots back to back, in
// which the plan charges a charger, from the plan the box acts on. Wall
// clock.
type PlanChargerSlot struct {
	// StartMs and DurationMs are the slot's, as in PlanSlot, or the run's:
	// the slot running now keeps its whole length.
	StartMs    int64 `cbor:"startMs"`
	DurationMs int64 `cbor:"durationMs"`
	// W is the planned power, averaged over the slot. GridW is the part of
	// it the site buys from the grid: the import the charge adds while the
	// rest of the plan stays as planned. The rest is the site's own power,
	// sun or a battery the owner lets cover the car.
	W     int64 `cbor:"w"`
	GridW int64 `cbor:"gridW"`
	// SocPermille is the car's expected level at the end of the slot, in
	// thousandths. Absent while the box does not know the car's level or
	// capacity.
	SocPermille *int64 `cbor:"socPermille,omitempty"`
}

// --------------------------------------------------------------------------
// Prices
// --------------------------------------------------------------------------

// PriceGet asks for the price slots covering a window.
type PriceGet struct {
	// FromMs and ToMs are wall clock: prices are about hours a person plans
	// around, not about box uptime.
	FromMs int64 `cbor:"fromMs"`
	ToMs   int64 `cbor:"toMs"`
}

// PriceSlot is one settlement slot's price.
//
// Minor units per kWh (öre, cents) as integers, because a price is money and
// money in a float is a rounding argument waiting to happen. Spot is the raw
// market price; Total is what the household actually pays, tariff and tax
// included — the box computes it because the box holds the configuration.
type PriceSlot struct {
	StartMs    int64 `cbor:"startMs"`
	DurationMs int64 `cbor:"durationMs"`
	SpotMinor  int64 `cbor:"spotMinor"`
	TotalMinor int64 `cbor:"totalMinor"`
}

// Price is the answer to PriceGet.
type Price struct {
	// Zone and Currency label the numbers. Without them the app would have to
	// guess whether 45 is öre or cents.
	Zone     string      `cbor:"zone"`
	Currency string      `cbor:"currency"`
	Slots    []PriceSlot `cbor:"slots"`
	// Stale means these slots do not cover the window that was asked for:
	// they begin after its start, stop short of its end, or there is a hole
	// in the middle. Nothing in this path knows whether a refresh failed,
	// only whether the window came back whole. Tomorrow's rates arrive in the
	// afternoon, so a window asked for at breakfast genuinely ends early, and
	// saying so beats drawing a cliff the market did not have.
	Stale bool `cbor:"stale"`
	// VATPermille is the VAT rate the box applies to TotalMinor, in permille:
	// 250 is 25 %, 255 is 25.5 %. It is the rate after the box's default, so
	// 0 means no VAT. A box that predates the field leaves it out, and a
	// client reads absent as unknown. It lets an app show spot with VAT at
	// the box's own rate instead of a guess. The box applies a rate when it
	// stores a slot and rewrites today and tomorrow every hour, so after a
	// change older slots keep the rate they were stored with.
	VATPermille int64 `cbor:"vatPermille"`
}

// PriceSummaryGet asks for stored prices as one row per day or per month.
type PriceSummaryGet struct {
	// FromMs and ToMs are wall clock. The box widens them to whole rows in
	// its own time zone: the first row holds FromMs and the last holds
	// ToMs-1.
	FromMs int64 `cbor:"fromMs"`
	ToMs   int64 `cbor:"toMs"`
	// Per is "day" or "month", from the registry's price_summary_per.
	Per PricePer `cbor:"per"`
}

// PriceSummary is the answer to PriceSummaryGet.
type PriceSummary struct {
	Zone     string `cbor:"zone"`
	Currency string `cbor:"currency"`
	// TZ is the IANA zone the rows were cut in: the box's own, as hello_ok
	// names it.
	TZ   string            `cbor:"tz"`
	Per  PricePer          `cbor:"per"`
	Rows []PriceSummaryRow `cbor:"rows"`
}

// PriceSummaryRow is one day or one month, every one in the window, oldest
// first, including those with no prices stored.
type PriceSummaryRow struct {
	// StartMs and EndMs bound the day or month: local midnight to local
	// midnight, so a day is 23, 24 or 25 hours long.
	StartMs int64 `cbor:"startMs"`
	EndMs   int64 `cbor:"endMs"`
	// CoveredMs is how much of the row the stored slots cover. Less than
	// EndMs-StartMs means part of the row has no prices; 0 means none.
	// Time, not a slot count, because the market moved from hours to
	// quarters in 2025 and a box keeps both.
	CoveredMs int64 `cbor:"coveredMs"`
	// Spot and Total are absent when CoveredMs is 0.
	Spot  *PriceStats `cbor:"spot,omitempty"`
	Total *PriceStats `cbor:"total,omitempty"`
}

// PriceStats sums up one price series over a row, in the minor units per kWh
// price.get uses, each rounded once from what the box stores.
type PriceStats struct {
	// MeanMinor is the mean over the covered time: each slot counts by its
	// length.
	MeanMinor int64 `cbor:"meanMinor"`
	// MinMinor and MaxMinor are single slots, a quarter or an hour, and
	// MinStartMs and MaxStartMs are where those slots start. On a tie the
	// earliest slot wins.
	MinMinor   int64 `cbor:"minMinor"`
	MaxMinor   int64 `cbor:"maxMinor"`
	MinStartMs int64 `cbor:"minStartMs"`
	MaxStartMs int64 `cbor:"maxStartMs"`
}

// --------------------------------------------------------------------------
// History
// --------------------------------------------------------------------------

// HistQuery asks for stored series over a window.
type HistQuery struct {
	// Series are frozen field names — grid_w, pv_w, battery_w, load_w.
	Series []string `cbor:"series"`
	// Res is the resolution asked for. The box may serve coarser and says so
	// in HistEnd.ResActual.
	Res Resolution `cbor:"res"`
	// FromMs and ToMs are wall clock: history is a question about days people
	// remember, not about box uptime.
	FromMs int64 `cbor:"fromMs"`
	ToMs   int64 `cbor:"toMs"`
	// Have names tiles the app already caches, so an unchanged tile is never
	// resent. That is the entire transfer model on a metered connection.
	Have []HistTileRef `cbor:"have,omitempty"`
	// MaxPoints caps the answer; the box widens the step to stay under it.
	MaxPoints *int64 `cbor:"maxPoints,omitempty"`
}

// HistTileRef names a cached tile.
type HistTileRef struct {
	TileID string `cbor:"tileId"`
	Etag   string `cbor:"etag"`
}

// HistChunk is one tile of column-packed samples.
type HistChunk struct {
	TileID  string     `cbor:"tileId"`
	Etag    string     `cbor:"etag"`
	Res     Resolution `cbor:"res"`
	StartMs int64      `cbor:"startMs"`
	// StepMs is the point spacing after aggregation. Res says which store the
	// data came from; the two answer different questions.
	StepMs int64 `cbor:"stepMs"`
	// Series names the columns, in Data order.
	Series []string `cbor:"series"`
	// Data is int32 LE, one contiguous block per series. MISSING is
	// math.MinInt32 — distinct from zero, which is a real reading.
	Data []byte `cbor:"data"`
	// Partial marks the trailing tile that is still filling. Never cached.
	Partial bool `cbor:"partial"`
}

// HistEnd closes a query.
type HistEnd struct {
	ResActual Resolution `cbor:"resActual"`
	// Gaps are ranges the box knows it cannot serve, and why. The app says
	// "evicted" or "no data" instead of drawing a hole and guessing.
	Gaps []HistGap `cbor:"gaps"`
}

// HistGap is one such range.
type HistGap struct {
	FromMs int64  `cbor:"fromMs"`
	ToMs   int64  `cbor:"toMs"`
	Reason string `cbor:"reason"`
}

// Gap reasons, as the app spells them.
const (
	GapNoData  = "no_data"
	GapEvicted = "evicted"
	GapBoxDown = "box_down"
)

// --------------------------------------------------------------------------
// The box's own HTTP API, over the session
// --------------------------------------------------------------------------

// APIReq asks the box to run one request against its own HTTP API.
//
// All four api.* messages ride the bulk lane and carry the request id. Never
// lane 0: every field here varies in length with what was asked and answered,
// and lane 0's constant size is a privacy control rather than a budget.
type APIReq struct {
	// Method is one of the six the passthrough accepts. Anything else is
	// refused before a handler runs.
	Method string `cbor:"method"`
	// Path must start "/api/". The box's static handler is unreachable on
	// purpose: serving HTML through the session would be a second origin
	// under another name, which docs/architecture.md rejected.
	Path string `cbor:"path"`
	// Query is parsed, not a raw string. Two reasons: the tier gate keys on
	// the path, and a tier decided over a string that can carry "?" is a
	// parser bug that becomes a privilege bug — and this way the app never
	// handles encoding, because the box rebuilds the URL itself.
	Query map[string]string `cbor:"query,omitempty"`
	// Body is opaque. The box sets Content-Type: application/json when one
	// is present, and sets nothing else.
	Body []byte `cbor:"body,omitempty"`
	// MaxBytes is the app's own ceiling, clamped by the box's APIMaxBytes.
	// The app learns the real figure from APIEnd.
	MaxBytes int64 `cbor:"maxBytes,omitempty"`
	// StepUp says the app ran a passkey ceremony for this request. Read the
	// note above the check in passthrough.go before believing it means more
	// than it does.
	StepUp bool `cbor:"stepUp,omitempty"`

	// There is deliberately no headers field. There is no path by which a
	// client byte becomes a caller claim: identity rides on the request
	// context inside the box process, and nothing about the caller is on the
	// wire. Adding headers later would open exactly that hole.
}

// Methods the passthrough carries.
const (
	APIGet    = "GET"
	APIHead   = "HEAD"
	APIPost   = "POST"
	APIPut    = "PUT"
	APIPatch  = "PATCH"
	APIDelete = "DELETE"
)

// APIHeadMsg is the answer's status line.
//
// Its arrival is what tells the two error kinds apart, and it needs no body
// inspection: if api.head arrived, the box's HTTP layer answered and Status
// is the answer — a 403 or a 500 from a box handler is a status, never an
// E_ code. If an error arrived on that id instead, the passthrough refused
// and no handler ran.
type APIHeadMsg struct {
	Status int `cbor:"status"`
	// Headers is a short allowlist, not the handler's full set. Everything
	// the app needs to read an answer and nothing that describes the box's
	// LAN.
	Headers map[string]string `cbor:"headers"`
	// Len is the declared length, absent when the handler did not declare
	// one — which is the usual case in process. A guessed number here would
	// be a progress bar that lies.
	Len *int64 `cbor:"len"`
}

// APIChunk is one piece of the answer, in order.
type APIChunk struct {
	Seq  uint32 `cbor:"seq"`
	Data []byte `cbor:"data"`
}

// APIEnd closes an answer.
type APIEnd struct {
	Bytes int64 `cbor:"bytes"`
	// Truncated means the answer ran past the ceiling and stops here. The
	// app treats it as a failure rather than showing a partial answer as a
	// whole one.
	Truncated bool `cbor:"truncated"`
}

// --------------------------------------------------------------------------
// Errors, events, teardown
// --------------------------------------------------------------------------

// ErrorBody is a stable code with machine-readable args. No prose: the app
// owns all of it, in every language it ships.
type ErrorBody struct {
	Code         string         `cbor:"code"`
	Retryable    bool           `cbor:"retryable"`
	RetryAfterMs *int64         `cbor:"retryAfterMs,omitempty"`
	Args         map[string]any `cbor:"args,omitempty"`
}

// Event is something worth surfacing.
type Event struct {
	EventID  string         `cbor:"eventId"`
	Kind     string         `cbor:"kind"`
	Severity string         `cbor:"severity"`
	UptimeMs int64          `cbor:"uptimeMs"`
	Args     map[string]any `cbor:"args,omitempty"`
}

// SessionTerminate ends the session from the box's side.
type SessionTerminate struct {
	Reason string `cbor:"reason"`
}

// Termination reasons.
const (
	TerminateRevoked      = "revoked"
	TerminateEpochChanged = "epoch_changed"
	TerminateBoxShutdown  = "box_shutdown"
	TerminateSuperseded   = "superseded"
)
