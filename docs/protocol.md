# Wire protocol

The contract between an FTW box and its clients: the web client and the
native apps. It runs inside a Noise IK session, which runs inside whichever
carrier is active.

Names shared with the clients — scopes, capabilities, error codes, field ids —
come from [`contract/registry.yaml`](../contract/registry.yaml). Core owns that
file and generates Go constants from it. The official clients keep
byte-identical snapshots and compare them with Core; see
[`contract/README.md`](../contract/README.md). Never hand-write one of those
names anywhere else.

Core keeps this document. It came from the web client on 10 November 2026,
when that repository became private. "The app" means any client.

## Product direction for agent clients

[The shared vision](../VISION.md) calls for structured
analysis, durable schedule and goal changes, and proposed-plan submission by
authorized agents, locally and through cloud MCP. These are targets. They do
not imply that the operations below already implement them. Extend the registry
and Core/client implementations together with authorization, expiry, replay,
revocation and result tests. Core still owns admission and physical dispatch.
Temporary external control must expire; a saved household goal must survive
client disconnect. FTW Cloud cannot read session contents.

## Pairing by short code

A phone pairs before it has a session. [Pair a phone](pairing.md)
has the owner's steps.

The short-code exchange runs directly against the box's local, protected
`POST /api/app-link/pairing` with `{"kind":"claim","code":"…"}`. It keeps
the code's role and expiry and replaces it with a full enrollment token.
The response carries the same v3 link as the QR. No short-code hash or box
secret goes through a cloud lookup. Remote clients, proxies and app sessions
cannot use this exchange. The existing house-password and browser-origin
checks still apply.

## Frames

Each Noise transport message carries exactly one frame.

```
offset  field    type     note
0       ver      u8       frame layout version
1       lane     u8       0 = telemetry/control, 1 = bulk
2       flags    u8       0x02 TRUNC
3       rsvd     u8       0
4       len      u16 BE   payload bytes
6       payload  u8[len]  CBOR
6+len   pad      u8[]     zeros to the bucket size
```

The receiver ignores everything past `len`. Padding is never validated — AEAD
already covers it.

**Lane 0** carries `tick`, `delta`, `cmd`, `cmd.ack`, `cmd.result` and
`event`. It is exactly one 512 B bucket for the life of the session and never
fragments. Cadence changes only after an explicit visibility `sub`: 1 Hz while
the document is visible and 0.2 Hz while it is hidden. It never changes with
the telemetry it carries. If the box has nothing to say it sends `tick` anyway.

Through FTW Cloud's tunnel the box sends a padded frame when a reading lands,
plus a beat while quiet.
The tunnel's envelope, limits and session ids follow Core's
[Cloud protocol](protocol-cloud.md#tunnel).
The browser uses the same Noise and CBOR as iPhone over the service's existing
WebSocket endpoint; its custom QUIC transport is not a WebTransport endpoint.

This constancy is a privacy control, not a performance choice. A delta that
does not fit sends the highest-priority fields and sets `TRUNC`; the rest
follows on the next tick or as a fresh snapshot on the bulk lane. It never
grows the bucket and never fragments, because both would make frame size a
function of what happened in the house.

**Lane 1** carries snapshots and history chunks. Buckets step 1024 / 4096 /
16384. Bulk leaks that a transfer is happening, which is unavoidable and
harmless — what must not leak is the 1 Hz stream, and that lives on lane 0.

## Envelope

```ts
type Envelope = {
  t: string       // message type, stable string
  id?: number     // request id, u32; replies echo it
  b?: unknown     // body
}
```

CBOR, deterministic encoding, text keys.

**Unknown map keys and unknown message types are ignored silently, in both
directions.** This is the rule that lets a newer app talk to an older box and
the reverse. A service worker can pin a bundle for a long time; a hard version
wall would turn that into a white screen. Both sides have a test that feeds in
junk keys.

## Messages

Twenty-five types in v1.

| Type | Direction | Purpose |
|---|---|---|
| `hello` / `hello_ok` | C→B / B→C | Version range, capabilities, clock, boot state, optional first subscription |
| `sub` | C→B | Start the telemetry stream |
| `snap` | B→C | Full site snapshot with the field dictionary |
| `delta` | B→C | Changed fields by id |
| `tick` | B→C | Nothing changed; keeps the cadence constant |
| `hist.query` / `hist.chunk` / `hist.end` | | Time window and resolution |
| `plan.get` / `plan` | | What the box intends to do, slot by slot |
| `price.get` / `price` | | What electricity costs across a window |
| `price.summary.get` / `price.summary` | | Stored prices as one row per day or month |
| `cmd` / `cmd.ack` / `cmd.result` | | Intent, receipt, and observed outcome |
| `event` | B→C | Something worth surfacing happened |
| `error` | B→C | Stable code with machine-readable args |
| `session.terminate` | B→C | Access revoked or session ended |
| `api.req` / `api.head` / `api.chunk` / `api.end` | | The box's own HTTP API, over this session |

### Starting the stream

A current client includes its first `sub` body in `hello`. A current box
accepts it, sets `hello_ok.subscribed: true`, and follows with the snapshot
without a second client exchange.

This stays compatible in both directions. An older box ignores the unknown
`hello.sub` key and omits `subscribed`, so the client sends the separate `sub`
it always sent. An older client omits `hello.sub`, so a current box waits for
the separate `sub`. A later `sub` changes the same session's cadence, including
the move between 1 Hz while visible and 0.2 Hz while hidden.

## Versioning

The client sends `proto: {min, max}`; the box picks `min(box.max, client.max)`.
If the client is too old the box does **not** error — it replies
`hello_ok{proto: 0, mode: "floor", hint: "app_update"}` and the app degrades
to the frozen subset instead of dying.

Capabilities are a set of names, not version comparisons. The UI gates on
presence; absent means hide, never crash.

A capability can also name an argument an op takes. A box ignores an argument
it does not know and still answers `applied`, so an app sends a new argument
only to a box that lists its capability. `car.goals` is one: a box with it
takes `goals` in `car.goal.set` and `car.add`, and a box without it keeps one
goal per car. [Cars](cars.md#goals) is the contract for cars and their goals.

Field ids 1–9 are frozen permanently as of v1: mode, grid power, PV power,
battery power, battery state of charge, load power, and their source ids. Any
app, however old, can draw the core view. Freezing them now is free; doing it
later is not.

Ids after the frozen set live in the registry's `extra_fields`: depth for a
node's own view, such as the grid's phase currents and the main fuse. They
travel in the same `delta` and follow the same rules, but an app draws the
core view without them and a box may stop sending one. A delta that does not
fit drops the highest id first, so they give way before the core view.

## Freshness

Every reading points at a **source**, not at its own timestamp:

```ts
sources: {
  [srcId]: {
    kind: string
    name: string
    lastOkMs: number
    staleAfterMs: number
    state: 'live' | 'lagging' | 'stale' | 'down' | 'never'
  }
}
```

The app materialises per-field freshness by looking up `fid → src → sources`.
That keeps deltas at tens of bytes while still answering the question users
actually have: the box is fine, but the inverter went quiet 40 seconds ago.

Ages are computed against the box's **uptime**, not its wall clock. A Pi has
no RTC: after a power cut its clock reads 1970 until NTP answers, which would
make every age wrong by decades. `hello_ok` carries
`{source, syncedAtMs, uptimeMs}` and all ages are uptime deltas.

`dispatchBlockedBy: [srcId]` connects directly to the box's safety invariant
that stale meter data stops dispatch — so the app can say why nothing is
happening instead of looking broken.

## History

Two resolutions in v1: `5m` from the energy ledger (30 days) and `1h` from the
hourly rollup (2 years, the box's only versioned storage contract).

**Downsampling always happens on the box.** One reading per second for a year
is 31 million points; that number never crosses the wire. If a window exceeds
`maxPoints` the box clamps to a coarser resolution and reports `resActual`. It
never fails with "too much data".

Transfer is tile-based — a 5m tile covers 12 hours, a 1h tile covers 7 days —
with an etag per tile. The client sends `have: [{tileId, etag}]` and receives
only the difference. Closed tiles are immutable; the trailing tile is marked
partial and never cached.

Chunks are column-packed int32 little-endian inside CBOR byte strings, so the
client gets an `Int32Array` without parsing. `INT32_MIN` marks a missing
sample — distinct from zero, which is a real reading.

## A car's plan

`plan.chargers[]` gives each charger its `windows`, `totalWh` and
`shortfallWh`. Three more fields let an app draw the charge slot by slot.
All three come from the plan the box acts on, from Core or Energyplan; the
box makes no second plan for them.

```ts
chargers: [{
  // id, carId, pluggedIn, pending, outdated, gridDeferred, goalRev,
  // windows, totalWh, shortfallWh as before
  slots?: [{
    startMs: number       // wall clock, as the plan's own slots
    durationMs: number    // one slot, or a run of alike slots
    w: number             // planned power, the slot's average
    gridW: number         // the part of w the site buys
    socPermille?: number  // the car's level at the slot's end
  }]
  costMinor?: number      // what the charge in totalWh should cost
  socEstimate?: true      // set when the slots carry levels
}]
```

- **`slots` are the windows' slots**, the running slot first and counted
  whole, as `totalWh` counts it. Slots back to back with the same `w`,
  `gridW` and level, or no level, are one run whose `durationMs` is their
  sum, so read each as a bar from `startMs` for `durationMs`. A plan that
  charges nothing sends none. While `pending`, they are the plan the box
  still acts on, as the windows are. A box older than these fields sends
  none: draw the windows.
- **`w` is an average.** A Core reserve or Energyplan plan may run the car at
  full power for part of a slot and leave it off for the rest.
- **`gridW` is the import the charge adds** while the rest of the plan stays
  as planned. The rest of `w` is the site's own power. By default the house
  battery never feeds the car, so that is sun. If the owner lets the battery
  cover the car, or boosts it, it may be battery as well, and the box does
  not say which. Call it the site's own, not sun, unless the app knows the
  battery stays out.
- **`costMinor` is the plan's own cost**, in the minor units of `priceMinor`
  and `price`, rounded once. Grid power costs the slot's import price. Power
  from the site's own costs the export price the site gives up: spot plus any
  bonus less the export fee, or the flat price the owner set. Power the site
  would spill at its export limit, or that the plan curtails, costs nothing.
  It counts energy only, never a power fee or a fixed fee. It can be below
  zero when the export price is. Absent when a price is unknown.
- **`socPermille` is the box's estimate.** It counts from the car's level now,
  adds the planned energy at the box's 90 % charge efficiency and divides by
  the car's capacity. The box sends levels only when it knows both: never
  from a level it assumed at plug-in, for a visitor's car, or with a capacity
  nobody gave. Then `socEstimate` and every level are absent; draw power and
  cost and no level line.
- **Trimming.** The plan's own slots come first. A plan too large for its
  bulk bucket cuts its own slots only while it would not fit without the
  chargers' slots and cost, so it keeps exactly the slots it kept before
  chargers carried them. Each charger's slots then end with the plan's last
  slot and lose their far end until the plan fits, to none if they must.
  `costMinor` goes next, then far windows and heat slots, as before. `totalWh` and
  `costMinor` cover the whole plan, so the slots can sum to less. With no
  slots left, draw the windows.

## Prices

Gated on the `price.spot` capability: absent means the app draws no price view
rather than an empty one.

`price.get {fromMs, toMs}` is answered with slots carrying `spotMinor` and
`totalMinor` — integer minor units per kWh, öre or cents. **Money never
crosses as a float.** The box rounds once and nothing rounds again, because a
second rounding is how two screens start disagreeing about what 18.7 öre is.

`totalMinor` is what the household actually pays, tariff and tax included, and
the box computes it because the box holds that configuration. An app that
multiplied spot by its own guess would put a different number under the same
hour than the box's own dashboard does.

Times are wall clock, unlike every age in this protocol: prices are about
hours a person plans around rather than about the box.

`stale` means the answer does not cover the window asked for. That is three
shapes, not one: it begins after the start, it has a hole in the middle, or it
stops short of the end. The box judges all three against the window it was
asked for and sets the one flag for any of them; a slot that starts at or
before `fromMs` covers the head, because that is the slot running at `fromMs`
and it is the price right now.

Tomorrow's rates publish in the afternoon, so a window asked for at breakfast
genuinely ends early, and the box also drops the far end rather than failing an
encode that will not fit a bulk bucket. One failed midday fetch is the second
shape — a store holding 00:00–06:00 and 12:00–24:00. A box that first heard
from the market at breakfast is the third: 06:00–24:00 of a day the app asked
for from midnight, every slot joining the last. A tail-only reading calls the
last two a covered day.

The flag cannot say which shape it is, and the app does not need it to: the app
holds the slots, so it reads the missing hours off them. They are different
sentences to the reader — a day missing its own morning is not a day waiting
for tomorrow — and drawing either as a market that simply went quiet is "never
fake live" with prices in it.

### Price summary

Gated on `price.summary`, which the box sends with `price.spot`.

`price.get` stops at eight days, and a year of quarters is some 35 000 slots.
For anything longer the box does the work:
`price.summary.get {fromMs, toMs, per}`, where `per` is `day` or `month`
from the registry's `price_summary_per`.

A row is a day or a month in the box's own time zone, the one `hello_ok`
names, from local midnight to local midnight. A day is 23, 24 or 25 hours.
The box widens the window to whole rows: the first row holds `fromMs` and the
last holds `toMs - 1`. A slot belongs to the row it starts in.

The answer is `price.summary {zone, currency, tz, per, rows}`. Every row in
the window is there, oldest first, with or without prices:

```ts
{
  startMs, endMs,   // the row's bounds
  coveredMs,        // how much of the row the stored slots cover
  spot?:  { meanMinor, minMinor, maxMinor, minStartMs, maxStartMs },
  total?: { meanMinor, minMinor, maxMinor, minStartMs, maxStartMs },
}
```

The money is what `price.get` serves: the same minor units per kWh, from the
same stored rows, each figure rounded once. `meanMinor` is the mean over the
covered time, so each slot counts by its length. An hour from the market
before October 2025 weighs four quarters. `minMinor` and `maxMinor` are single
slots, and `minStartMs` and `maxStartMs` say where those slots start. On a tie
the earliest slot wins.

`coveredMs` tells a whole row from a partial one. Below `endMs - startMs`, part of the row has
no prices: the box was off, a fetch failed, or tomorrow is not out yet. At 0,
`spot` and `total` are absent, and the app draws a gap rather than a price.
It is time, not a count of slots, because the market moved from hours to
quarters and a box keeps both. To sum several rows up, weigh each mean by its
`coveredMs`.

A window needs at most 62 day rows or 24 month rows: a month and the month
before it, or a year and the year before it. The registry holds these as
`max_rows`. A window that needs more gets `E_RANGE_TOO_LARGE` with
`args {per, maxRows}`, before the box reads anything. The widest answer fits
the 16 KiB bulk bucket. An unknown `per`, or `toMs` not after `fromMs`, gets
`E_UNKNOWN_OP` with `args.field`.

## The box's own API

Gated on `api.passthrough`. The app can ask its box six things by name; the
box's own web page can ask it 132. Every new view therefore meant a box
release, and this ends that: `api.req` carries a method, a path under `/api/`,
a parsed query and an opaque body, and the box runs its own handler in process
and streams the answer back as `api.head`, then `api.chunk`s, then `api.end`.

**This is a security improvement, not a relaxation.** Those 132 routes are
already served on the home LAN with no authentication at all. Reaching them
through a Noise session pinned to an enrolled device, with a role behind it,
is strictly stronger than what households run today.

Bulk lane only. Every field varies in length with what was asked and answered,
and lane 0's fixed size is a privacy control rather than a budget.

**`api.req` has no headers field, deliberately.** The caller's identity rides
on the request context inside the box process, put there by the session that
already authenticated it. With no headers there is no path by which a byte the
client sends becomes a claim about who is asking. Adding the field later opens
exactly that hole.

The query is a parsed map, never a raw string. The box decides what a request
may do from its path, and a path decided over a string that can still carry a
`?` is a parser bug that becomes a privilege bug.

### Telling the two kinds of failure apart

One rule, and it needs no inspection of any body:

- **`api.head` arrived** — the box's HTTP layer answered, and `status` is the
  answer. A 403 or a 500 from a handler is a status, never an `E_` code.
- **`error` arrived on that id** — the passthrough refused, and no handler ran.

They are different message types on the same request id, so the app branches on
type and never on content. The caller decides what a 404 means.

### Four tiers, two doors

**The tier is a fact about the route, declared beside its handler, and never
about the method.** Ask what the code on the other side does:

1. **read** — answers a question, changes nothing, and hands back nothing that
   could be replayed as authority. A shared viewer may ask for it.
2. **configure** — changes a setting. A late execution is the same
   instruction, only later. Owner. Most of these also need a step-up;
   a few household settings skip the ceremony.
3. **actuate** — moves energy, or takes control of what is moving it. A late
   execution here is a *different* instruction.
4. **local** — served only on the box's own page, at home. Either the answer
   carries a credential or a whole file the box cannot vouch for, or doing it
   needs somebody standing at the box. It is not a permission an owner is
   missing: no role and no ceremony changes the answer, which is why it is a
   tier and not a role check.

The method decided this once, and it was wrong twice in the same review.
`GET /api/caldav/credentials` hands out a password that is a write channel into
dispatch; `POST /api/self_tune/start` drives every battery in the house through
±3000 W for minutes. Both read as ordinary from their verb alone. Neither is.
So the verb is not asked.

**A path no route claims is closed.** The box's router matches method and path
together, and anything it does not claim — an unpriced path, or a method a
route was never registered for — falls through to the file server that serves
the box's own page. The session does not carry that page, so the answer is
`E_UNKNOWN_OP`, never a 404. A 404 through the passthrough always means a
handler ran and did not find the thing asked for.

**What that costs, said plainly.** A new *read view* is free for a route the
box already prices as read, and of its 132 routes 55 are — every reading this
app draws a house from among them. It is not free for a route the box has
never priced: that one defaults closed, and serving it means a line in the
box's route table and a box release. This is the right direction to be wrong
in — a route nobody has priced is refused rather than served — but it is a
cost, and it is the reason to read the box's table before planning a view
around a path. The other 77 are 40 configure, 22 actuate and 15 local.

**The passthrough serves read and configure only.** An actuating route reached
through it is refused with `E_USE_CMD`. The reason is the invariant, not taste:
a command carries an expiry and the box revalidates against fresh state before
acting, and an HTTP request has no expiry. A request with no expiry must never
move energy. The rule a builder can apply without asking: *if a late execution
is a different instruction than the one given, it is a `cmd`; if it is merely a
late setting, it is a passthrough.*

The refusal carries an `op` argument **only when a command for that route
exists**. Today four do: `POST /api/mode` names `site.mode.set`,
`POST /api/planner/prefs` names `planner.prefs.set`,
`POST /api/loadpoints/{id}/soc` names `loadpoint.soc.set`, and
`POST /api/loadpoints/{id}/target` names `loadpoint.surplus_only.set` — the
one field of that route's body the session can set; the target and its
deadline still have no command. Every other actuating route names nothing, and
the honest reading of an absent `op` is that the box has no command for it
yet, so that control is not available over the session at all. An app that
assumed `op` was always there would draw a button leading nowhere.

**Home and Away** is such a setting. `GET /api/loadmodel` says `profile`,
`home` or `away`, and `away_until_ms`, the Unix time in milliseconds when the
house is lived in again, 0 for no end or at home. A box that leaves
`away_until_ms` out does not plan for an empty house: offer no choice there.
`POST /api/loadmodel/profile` takes `{"profile":"away","until_ms":…}`,
`{"profile":"away"}` or `{"profile":"home"}` from an owner, with no step-up. A
time that has passed or is more than a year ahead gets a 400. Away changes the
consumption the plan expects, for each quarter-hour up to the return, and
nothing else: no heating, no car, no limit.

A route whose body replaces a whole document rather than editing part of one —
`POST /api/config` is the one — is refused with `E_WHOLE_DOCUMENT` even for an
owner who has stepped up. A body built from an older idea of that document
silently drops every field the sender never knew about. On the LAN the browser
had just loaded it from this box; a phone through FTW Cloud, possibly a year behind,
has no such guarantee.

A `local` route is refused with `E_LOCAL_ONLY`, before the role and before the
ceremony, because neither of them changes it.

`configure` needs role `owner`. Most configure routes also need a `stepUp`
flag. A few skip the ceremony: the charging schedule, FTW Cloud's grant and
statistics, and `GET /api/version/check`, which tells the app whether a newer
Core exists. The session already proved who is asking, and a second Face ID is
more friction than the table-phone risk is worth. Installing that Core
(`POST /api/version/update`) still needs the flag. The box names those routes
beside the handler. The app still carries no list of tiers — it asks without
the flag, and a route that still needs a ceremony answers `E_NEEDS_STEP_UP`.

For routes that still need the flag, the box remembers a genuine ceremony for
a few minutes on that session, so a settings screen that writes several things
in a row prompts once. The app does not earn that by sending `stepUp` before a
ceremony; that would be claiming something that had not happened.

The order the box refuses in is fixed, and the app depends on it: whole
document, then role, then ceremony. A viewer who posts a whole document hears
`E_WHOLE_DOCUMENT`, not `E_SCOPE_DENIED` — the route is refused for everybody,
so naming the role would suggest a stronger caller could get through.

**What `stepUp` honestly buys.** The box cannot verify a passkey ceremony
happened: it has no relationship with the authenticator and is deliberately
never a WebAuthn relying party, because that needs an origin and the box is
never an origin. What the flag stops is a phone left unlocked on a table being
picked up and used to reconfigure a house. It stops nothing against a modified
client, which could already send a command today.

The box's contribution today is one line in its own log: the subject, the role,
the method, the path and the flag as it arrived. Nothing counts these, nothing
rate-limits them per enrolment, and none of them reaches the household's event
log. This paragraph claimed all three for a release, which is the worse half of
a security claim — the flag was being described as backed by machinery that was
never written. What the box does is record.

### What will not cross

Only `application/json`, `application/*+json` and `text/*`. Anything else meets
`E_UNSUPPORTED_MEDIA` at the status line, before a byte streams — refused by
class rather than by a list of paths, so a route added next year that streams
an archive meets it without anyone remembering. `GET /api/research/load/dump`
is the one such route the box prices as a read today, and it is where this rule
is tested from. `/api/support/dump` never reaches it: that one is `local`, and
a tier is decided before a handler runs.

Chunks are `API_CHUNK_BYTES` = 12 KiB, chosen so the envelope always lands in
the 16 KiB bulk bucket. Text answers that are merely large stream until the
box's ceiling and then stop with `api.end{truncated: true}`, which the app
treats as a failure — half a document is wrong in a way no caller above can
see. A chunk that arrives out of order fails the request for the same reason.

`hello_ok` carries `role` **and `scopes`**, and the redundancy is deliberate.
The app uses both only to decide what to draw: hiding a button is presentation,
and if the app is wrong and shows one, the box refuses what is behind it.

They are not two spellings of one fact. `role` is what a sentence can name —
"you have view-only access, so this is the owner's to change" — and `scopes` is
that role expanded, by the box, and it is what a control is checked against. An
app that reads only the role has to expand it through a role table of its own,
which is the app deciding what its own grant contains while the box decides
something else; this one did, and a box whose table had moved on was overruled
by an older copy of it.

A box that sends neither is one from before roles existed, and such a box lets
every paired phone do everything — so absent means owner, and the role's own
expansion stands in, or a household would watch its own controls vanish after
an update.

## Commands

Intent and execution are separate, and the gap between them is where safety
lives.

```ts
{
  t: 'cmd',
  b: {
    cmdId: string          // UUIDv7, idempotency key, kept 24 h on the box
    op: string
    args: Record<string, unknown>
    notValidAfterMs: number // mandatory
    expect: { rev: number, guards: Guard[] }
  }
}
```

`notValidAfterMs` is mandatory because a command queued offline must never
execute blindly later. "Charge the battery at 10 kW" arriving three hours late
is rejected with `E_CMD_EXPIRED` — and even inside its window, `guards` are
re-evaluated against fresh state at the dispatch boundary, so it is rejected
with `E_PRECONDITION` if the state of charge has since passed the limit.

`expect.rev` is one global `controlRev` per site, monotonic, bumped by every
mutation of controllable state.

Three separate clocks, three different events — not three versions of one:

| Elapsed | Meaning |
|---|---|
| 1 200 ms | Show "sending…" |
| 5 000 ms without `cmd.ack` | Transport failure: "didn't reach the box" |
| 15 000 ms without `cmd.result` | `unconfirmed` — the box accepted it, the hardware has not confirmed |

`cmd.ack` means the dispatcher accepted the intent and returns a lease with an
absolute expiry. `cmd.result` arrives separately, when the driver has **read
the value back**, carrying `observed: {value, src, uptimeMs}`. The echo of the
requested value is never sent as confirmation — that is the difference between
knowing a command was heard and knowing it happened.

## Errors

Stable `E_`-prefixed codes with `retryable`, `retryAfterMs` and machine-
readable `args`. The box sends codes; the client owns all prose, in every
language. The single exception is push payloads, which must carry rendered
text — those templates are generated from Core's
[push catalogue](../contract/push-catalogue.yaml) and shipped with the
firmware.

### Battery goals and reserve

The app command lane requires `ftw.dispatch.write`. An agent needs
`ftw.goals.request` and the specific operation in its grant. It sends
`agent.request` and waits for signed owner approval. The box validates the
arguments again at execution. A successful result records a planner setting.
It makes no claim about delivered energy.

| Operation | Arguments |
| --- | --- |
| `battery.goal.set` | `{"soc":0.8,"by_ms":…}` with an absolute Unix time in milliseconds up to seven days ahead, or `{"cancel":true}` |
| `battery.reserve.set` | `{"kind":"percent","value":30}`, `{"kind":"hours","value":4}` or `{"kind":"off"}` |
| `battery.soc_band.set` | `{"min_soc":0.5,"max_soc":0.6,"from_ms":…,"until_ms":…}` keeps the batteries inside that band. Omit `max_soc` for a floor, omit `min_soc` for a ceiling, set them equal for a target. Omit `until_ms` for a point at `from_ms`. Omit `from_ms` to start a hold now. `{"id":"…","clear":true}` removes one. `{"clear_all":true}` removes every band. |

The target is a fraction above zero through one. The planner uses whole
minutes and rounds a deadline down. The reserve accepts positive values
through 100 percent or 48 hours. Read back the goal at `/api/battery/goal`
and the reserve at `/api/backup_reserve`. A plan may follow the setting later.

### SoC bands

An SoC band is the charge the batteries should stay inside. A minimum
alone is a floor: the planner is free between that and the top. A maximum
alone is a ceiling. Both is a band, and a target is the band pinched shut
(`min` equal to `max`). Home Assistant and an agent set it. Core plans and
dispatches it, and does not write an inverter register.

`POST /api/battery/soc-bands` adds a band, or replaces the one with the
same `id`. Send at least one side, as `min_soc` / `max_soc` (0–1) or
`min_soc_pct` / `max_soc_pct` (0–100). `from_ms` defaults to now. Without
`until_ms` the band is a point at `from_ms`: a minimum point is at least
that full then, and maybe fuller, and is not held afterwards; a maximum
point is at most that full then, and is not held afterwards. `from_ms`
must be before `until_ms`. Either instant is at most 14 days ahead. A
band beyond the price horizon is stored and applied once it comes inside
the plan. A level above the battery's top is planned at the top. A band
the batteries cannot reach keeps its levels and reports `short_wh`.

Overlapping bands whose combined minimum would sit above the combined
maximum are refused with 409 and `reason: band_conflict`. Nothing is stored.

The floor of a slot is the highest of the operating minimum, the backup
reserve and every covering minimum. The ceiling is the lowest of the
operating top and every covering maximum. The battery is charged in the
cheapest slots that still arrive inside the band at the start, and is not
discharged below the floor or charged above the ceiling during a hold.
Surplus the ceiling will not store is exported when the mode allows it,
and past the export limit it is the existing PV spill. The band reports
`spill_wh`. The ceiling is not relaxed to absorb that surplus.

`POST /api/battery/goal` is the band with id `goal`: a minimum-only point
at `by_ms`. `GET` and `DELETE` on that route read and remove that one band.
`GET /api/battery/soc-bands` lists every band, `effective_floor_soc` and
`effective_ceiling_soc` (null when no maximum holds). `DELETE` on one id
or on the list removes them. Bands are stored until they end.

`/api/status` carries the same block as `soc_bands`. While the site is off
the grid the band is `released`: FTW applies no floor and no ceiling, and
sends nothing. The bands stay and apply again on the next on-grid plan.

```bash
# 21–28 December 2026 UTC, at least 40 %.
curl -s -X POST "$FTW/api/battery/soc-bands" \
  -H 'content-type: application/json' \
  -d '{"min_soc_pct":40,"from_ms":1797811200000,"until_ms":1798416000000}'

# 14 December 2026 13:00 UTC, at least 95 %. A point.
curl -s -X POST "$FTW/api/battery/soc-bands" \
  -H 'content-type: application/json' \
  -d '{"min_soc_pct":95,"from_ms":1797253200000}'

# 14 December 2026 13:00–18:00 UTC, at least 95 %.
curl -s -X POST "$FTW/api/battery/soc-bands" \
  -H 'content-type: application/json' \
  -d '{"min_soc_pct":95,"from_ms":1797253200000,"until_ms":1797271200000}'

# 21–28 December 2026 UTC, stay inside 50–60 % (a battery upgrade).
curl -s -X POST "$FTW/api/battery/soc-bands" \
  -H 'content-type: application/json' \
  -d '{"min_soc_pct":50,"max_soc_pct":60,"from_ms":1797811200000,"until_ms":1798416000000}'

# Sit at 60 % for that week. A target is a band pinched shut.
curl -s -X POST "$FTW/api/battery/soc-bands" \
  -H 'content-type: application/json' \
  -d '{"min_soc_pct":60,"max_soc_pct":60,"from_ms":1797811200000,"until_ms":1798416000000}'
```

### Full charge now and then

Some batteries need to reach 100 % now and then, so their BMS can balance
the cells and correct its charge level. `batteries.<name>.full_charge_days`
in the config, "Full charge at least every" under Settings, Batteries, is
the longest time between full charges: 7 to 180 days, 0 (the default) for
off. It is the owner's to choose, from the battery's manual.

A battery counts as full after two hours at 99 % or more, however it got
there, and that starts the interval again. A restart of Core starts the two
hours over. When a full charge is due, Core picks the cheapest hours in the
plan that reach the top, lifts Max charge to 100 % for that battery and holds
it there; other batteries on the site go on as usual. A battery that takes no
more charge above 95 % counts as full too. It uses at most the power the plan and
the main fuse allow, and an owner's SoC band wins over it. In self-consumption
it charges from solar only. It waits while the site is off the grid or in a
mode that does not follow the plan. One that ends below the top is tried again
after 1, 2, 4 and so on days, at most the interval.

`GET /api/status` lists the batteries that have it as `full_charge`, one row
each: `driver`, `days`, `state`, `last_full_ms` and `due_ms` (both null when
FTW has never seen it full, and it is due now), and the planned `from_ms`,
`until_ms` and `cost_ore`, the estimated extra cost against the plan without
it. `state` is `not_due`, `looking`, `no_hours`, `no_plan`, `planned`,
`charging`, `holding` or `retry`; after a failed one, `reached_soc` and
`retry_ms` say how far it got and when it is tried again.
