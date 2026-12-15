# FTW on Homey Pro — v0 spike notes

Spike branch `claude/homey-v0`, based on `master` 7d8b44e2 (2026-12-15).
Goal (Fredrik, 2026-12-15): run FTW's own Go core on an Athom Homey Pro by
compiling it to WebAssembly and loading it in a Homey app (Node.js). Keep the
same codebase; strip to the control core plus the Lua driver engine.

Status: spike. Nothing here has run on a Homey yet.

## 1. Map of the FTW core

`go/cmd/ftw/main.go` is the composition root (about 4,900 lines; `main()`
alone is about 3,400). It wires ~60 internal packages. The control tick
(`main.go`, "Control loop", one tick per `site.control_interval_s`, default
2 s; watchdog 60 s) does, in order:

1. grid state (on grid / islanded) from inverter reports (`gridstate`);
2. battery model learning and self-tune (`battery`, `selftune`);
3. **watchdog**: `telemetry.WatchdogScan` marks stale drivers offline and
   sends them their autonomous default (`Registry.SendDefault`);
4. **pre-dispatch freshness gate** (`cmd/ftw/site_dispatch_safety.go`): stale
   site meter, frozen site meter or stale phase currents close every
   physical dispatch path and send defaults once;
5. loadpoints (EV) and cars (`loadpoint`, `cars`);
6. **dispatch**: `control.ComputeDispatch(tel, ctrl, capacities, fuseMaxW)`
   gives per-battery targets, sent as `{"action":"battery","power_w":W}`
   through `drivers.Registry`;
7. PV curtailment and solar feed commands;
8. replan triggers for the planner (`mpc`);
9. persist the tick to SQLite (`state`).

### Packages, and what Homey needs

| Area | Packages | Homey v0 | Notes |
|---|---|---|---|
| Telemetry store | `telemetry`, `units` | **needed** | Pure Go, no deps. Kalman smoothing, health, watchdog. |
| Lua driver host | `drivers` (gopher-lua), `config` (driver structs), `mdnsresolve`, `modbus`, `mqtt` (paho) | **needed** | The host already abstracts I/O: `ModbusCap`, `MQTTCap`, `WSCap`, `TCPCap`, `SerialCap` and an HTTP transport. Every one of them dials through `mdnsresolve.Dialer`. |
| Control | `control`, `loadpoint`, `socfloor`, `events`, `battery` | **needed** | `control` imports `mpc` for plan types (`SlotDirective`, `PVCurtailment`, modes) and `loadpoint` for EV state. |
| Safety gate | `cmd/ftw/site_dispatch_safety.go`, `driver_failure_default.go` | **needed, re-done** | Lives in package `main`, so it cannot be imported. v0 re-implements the meter-stale and frozen-meter gate; it should move to an internal package so both entries share one copy. |
| Planner | `mpc` (Go DP fallback + Energyplan worker over `os/exec`), `energyforecast`, `forecast`, `prices`, `pvmodel`, `loadmodel` | **leave out of v0** | `mpc` must still *compile* because `control` imports it. No `os/exec` at runtime in wasm; see "Planner" below. |
| Storage | `state` (modernc SQLite, Parquet), `modelstate` | **leave out** (compile only) | `state` is reached through `mpc` and `config`. Not opened at runtime; Homey v0 keeps state in memory and Homey settings. |
| Config | `config` | **types only** | YAML config, SQLite-backed settings store. v0 takes a small JSON config from the Homey app. |
| HTTP API + UI | `api` (29k lines), `web`, `apiauth`, `appproto` | leave out | Homey shows capabilities and its own settings page; the wasm exports `status()` and `setMode()` instead of port 8080. |
| Cloud and apps | `cloudlink`, `appuplink`, `appenroll`, `gatewayidentity`, `nova`, `research`, `fleetping`, `statsrelay`, `energyreport`, `communitycase` | leave out | |
| Updates | `selfupdate`, `nativeupdate`, `ftwcli`, `driverrepo` (signed channel) | leave out | Homey updates the app. Drivers ship in the app. |
| Backup, disk | `backup`, `diskcheck` | leave out | |
| Integrations | `ha`, `ocpp`, `notifications`, `evcloud`, `heatrun`, `thermaltwin`, `cars` | leave out | Homey *is* the home-automation side. |
| Devtools | `devtools`, `driverlab`, `scanner`, `proxy`, `arp`, `sitesim` | leave out | `sitesim` is useful for tests. |

### Build blockers for wasm (verified on go1.26.11, 2026-12-15)

| Blocker | Where | Reached from |
|---|---|---|
| `modernc.org/sqlite` → `modernc.org/libc` has no wasm files | `internal/state` (6 files use `sqlite.Error`, `sqlite.Backup`) | `control` → `mpc` → `state`; `drivers` → `config` → `state` |
| `github.com/goburrow/serial` has no js/wasip1 port | `internal/drivers/serial_cap.go` | `drivers` |
| `diskAvail`, `lockBackupScratchDir` exist only for `unix` and `windows` | `internal/state/compact_*.go`, `backup_scratch_*.go` | `state` |
| `syscall.Exec`, `Flock`, `Statfs` | `cmd/ftw/reexec.go`, `internal/nativeupdate` | `cmd/ftw` only — not needed by a new entry |
| `os/exec` at runtime | `internal/mpc/optimizer_transport.go` (Energyplan worker) | `mpc` — compiles, fails at run time |
| No sockets in js/wasm (`net` is an in-memory fake) | every device connection | `mdnsresolve.Dialer` |
| `net/http` uses `fetch` only off Node | Go's `roundtrip_js.go` disables fetch when `process.argv0` starts with `node`, and when a `DialContext` is set | Lua `host.http_*` |

The cleanest long-term fix for the first row is to cut the import chain:
`control` should not need `state` to read plan types, and `drivers` should
not need `state` to read driver config. That is a Core refactor, out of scope
for the spike; the spike stubs the module instead (section 2).

### What the ESP32 work teaches here

`srcfl/ftw-esp32` (read-only clone at `~/repos/ftw-esp32`) is a Rust
ESP-IDF firmware, not a Go port. Since the brief was written it has grown a
`device` feature with Lua drivers (mlua over C Lua 5.5, read-only Modbus TCP)
and Energyplan's storage-only solver in-process, but still no dispatch path,
no SQLite and no Go Core. Lessons from `docs/firmware-spike.md` that apply:

- **In-process planner.** Energyplan's worker was a binary only; the spike
  moved it to a library (`Worker::handle(&[u8]) -> Vec<u8>`, same protocol
  v1 as stdin/stdout). On Homey the same split applies: no child processes
  inside wasm, so the planner must run in-process. Options: Energyplan built
  to wasm (wasm32-wasip1 or wasm32-unknown-unknown) and loaded by the Homey
  app next to FTW's wasm, with JS shuttling the protocol bytes; or Core DP
  only. Energyplan's source is private, so only compiled wasm could ship.
- **Panics.** ESP-IDF has no unwinding, so a planner panic reboots the box,
  and the firmware keeps the last valid plan plus a crash-loop guard. In Go
  wasm a panic that is not recovered ends `go.run()` and the instance is dead
  (the Go runtime exits). The Homey app must notice the exit, put drivers in
  their default mode, and restart the instance with back-off — the same
  crash-loop guard idea.
- **Priorities.** The firmware runs control above everything else. In js/wasm
  there is one thread: a long planner solve or a long Lua call blocks the
  control tick and the Homey app's own event loop. Keep work per tick small;
  a planner would need its own worker thread (`worker_threads`) or instance.
- **Size budgets matter.** The ESP32 image is 3–4 MB; see section 5 for the
  wasm budget on Homey.

## 2. wasm target

**Choice: `GOOS=js GOARCH=wasm`.** Built by `homey/scripts/build-core.sh`
from `go/cmd/ftw-homey`.

| | js/wasm | wasip1 |
|---|---|---|
| Async host calls | A Go goroutine blocks on a channel; the runtime returns to the JS event loop and resumes when the Promise settles. Node sockets fit with no tricks. | Host imports are synchronous. Node's async sockets would need a worker thread plus `SharedArrayBuffer`/`Atomics.wait`, or JSPI (`--experimental-wasm-jspi`, off by default in Node 22.23). |
| Timers, goroutines | `time.Sleep`, tickers and goroutines run on `setTimeout`; the instance keeps running between calls. | Same scheduler, but a reactor needs `//go:wasmexport` and the host must drive it. |
| Node hosting | `wasm_exec.js` ships with the Go toolchain (`$(go env GOROOT)/lib/wasm`). | `node:wasi` still prints an `ExperimentalWarning` in Node 22.23. |
| File system | Go's `os` calls Node's `fs` through `globalThis.fs` (the Lua drivers are read from the app folder). | WASI preopens; fine, but no gain here. |
| Sockets | None (`net` is an in-memory fake): the host lends them (section 3). | `sock_accept` only; no outbound connect. |
| Size | 17.6 MB raw, 4.4 MB gzip (section 5). | About the same code; no measured win. |
| Tooling | No extra tools; `go vet`/`go build` with `GOOS=js`. | Same. |

wasip1 would win for a non-JS host (wazero in Go, a native Homey bridge) or
if Homey ever runs wasm outside Node. Revisit if JSPI becomes default in the
Node that Homey ships.

### How the blockers were replaced

Native builds, tests and `go.mod` are unchanged. The wasm build adds:

- **`homey/go.work`** (used only through `GOWORK=homey/go.work`) swaps three
  modules for compile-only stand-ins under `homey/gostub/`:
  - `modernc.org/sqlite`: keeps `sqlite.Error` and `sqlite.Backup`;
    registers no `database/sql` driver, so any attempt to open a database
    fails loudly ("unknown driver") instead of pretending to store.
  - `github.com/goburrow/serial`: `Open` fails; reached through
    `internal/drivers` and `github.com/simonvetter/modbus` (RTU), which
    `internal/modbus` imports for one timeout sentinel.
  - `github.com/parquet-go/parquet-go`: `internal/state` reads legacy Parquet
    history with it. The real module imports protobuf, whose package inits
    keep its descriptors and 2.3 MB of protobuf code alive. The stand-in took
    4.2 MB of code and 3.5 MB of data out: 25.3 MB → 17.6 MB (gzip 5.7 →
    4.4 MB).
- **`internal/state/compact_wasm.go`, `backup_scratch_wasm.go`**: wasm
  versions of `diskAvail` and `lockBackupScratchDir`, which existed only for
  `unix` and `windows`. Same behaviour as Windows ("unsupported").
- `syscall.Exec`, `Flock`, `Statfs` and `os/exec` live in `cmd/ftw` and
  `internal/nativeupdate`, which the Homey entry does not import. `mpc`
  still links `os/exec` but nothing calls it.

Dead-code elimination already drops nearly all of `state` (7 KB left) and
`mpc` (<1 KB): the stand-ins are about imports and package inits, not about
code the core runs.

### The entry: `go/cmd/ftw-homey`

- `core.go` (all platforms): parses an ordinary FTW config with
  `config.Parse` (YAML or JSON; site, fuse, batteries, drivers), starts the
  drivers through `drivers.Registry` with FTW's own Modbus and MQTT
  capabilities, and runs the control tick:
  1. `telemetry.WatchdogScan` → stale drivers get their default mode;
  2. the site gate: no site meter, stale or frozen site meter, or stale phase
     currents (once the meter reports them and a fuse is set) close dispatch
     and send every driver its default once per closed spell;
  3. `control.ComputeDispatch` → `{"action":"battery","power_w":W}` through
     the registry, with no lock held while commands go out.
  Modes: `idle`, `self_consumption`, `peak_shaving`, `charge`. Planner modes
  are refused with `ErrModeUnavailable`. `Stop` removes every driver, which
  runs its default mode.
- `main_js.go` (js/wasm): the bridge to the host (section 3).
- `main_other.go` (native): the same core on the platform's sockets:
  `ftw-homey -config c.yaml -base-dir <dir> -mode self_consumption`.
- `core_test.go` with `testdata/fake_site.lua` (no I/O): dispatch reaches the
  Lua driver; a stale meter closes dispatch and defaults once, not per tick;
  planner modes are refused. Passes with `-race`.

Differences from cmd/ftw's tick, on purpose for v0: no loadpoints/EV, PV
curtailment, solar feed, off-grid latch, self-tune, battery model learning,
planner, persistence or API. A site without a meter does not dispatch
(cmd/ftw lets it). The gate logic is a copy of `cmd/ftw/site_dispatch_safety.go`
because package `main` cannot be imported; it should move to an internal
package that both entries use (section 6).

Native proof (2026-12-15, go1.26.11): `go build ./...` passes with no
workspace; `go test ./internal/mdnsresolve ./internal/modbus ./internal/mqtt
./internal/drivers ./cmd/ftw-homey` pass; `go vet ./internal/state` passes.
The `_wasm.go` files are not in the native file list (`go list`).

Run against `go/cmd/sim-sungrow` (real `drivers/sungrow.lua` over Modbus
TCP, native build, `self_consumption`, PV from the sim's time-of-day curve):
the gate starts closed (`site_meter_stale`, default sent) until the first
meter reading 4 s in, then grid export goes from −3.5 kW to about −0.2 kW in
10 s while the battery charges at about 3.7 kW.

## 3. Host interface (Go ↔ JS)

**Decision: the host lends raw TCP sockets; every protocol stays in Go.**
FTW's driver host already funnels every device connection — Modbus TCP
(`internal/modbus`), MQTT (`internal/mqtt`, paho's custom dial), Lua
`host.http_*` (the transport's `DialContext`), WebSocket and raw TCP — through
one dialer, `mdnsresolve.Dialer`. So one hook,
`mdnsresolve.SetHostDialer(fn)`, moves all of them onto Node sockets, and the
Modbus framing, MQTT, HTTP/1.1, TLS (with pinning), allowlists, timeouts and
error classification are Core's own code, unchanged. The alternative —
JS implementing Modbus/MQTT/HTTP clients with npm libraries — would duplicate
protocol semantics FTW tests (transport vs. refused errors, reconnect
back-off, redirect rules for writes) and grow the app.

With a host dialer the host resolves names (`.local` included) — the same
trust as the system-resolver fallback `mdnsresolve` already takes. Natively the
hook is nil and nothing changes (`internal/mdnsresolve/host_dial_test.go`).

### Contract

Go side: `go/cmd/ftw-homey/main_js.go`, `hostnet_js.go`. JS side:
`homey/app/lib/ftw-host.ts` (no Homey dependency). The host sets
`globalThis.ftwHost` before `go.run()`:

| Member | Direction | Shape |
|---|---|---|
| `tcpConnect(host, port, timeoutMs, onEvent)` | Go → JS | `Promise<{id, localAddress, localPort, remoteAddress, remotePort}>`; rejects `{code, message}` (Node's error code: `ECONNREFUSED`, `ETIMEDOUT`, `ENOTFOUND`, …) |
| `onEvent(kind, payload)` | JS → Go | `"data"` (`Uint8Array`), `"end"`, `"error"` (`{code, message}`), then always `"close"` last |
| `tcpWrite(id, bytes)` | Go → JS | `Promise<void>`, resolved when Node accepted the bytes |
| `tcpClose(id)` | Go → JS | destroys the socket; `"close"` follows |
| `rootCertificates` | JS → Go | Node's `tls.rootCertificates`; Go installs them with `x509.SetFallbackRoots` when the container has no CA files |
| `ready(api)` | Go → JS | once, with `{version, start(optionsJSON), status(), setMode(mode), stop()}`; every call returns a Promise |
| `exited(reason)` | Go → JS | the core is about to exit |

`start` takes `{config, base_dir, mode}`: `config` is an ordinary FTW config
(YAML or JSON), `base_dir` resolves driver Lua paths. `status()` returns the
`Status` JSON in `core.go`: mode, dispatch gate (`ok` or the reason),
grid/PV/battery as `{w, at_ms}` with the oldest contributing timestamp, SoC,
targets, and per-driver health. A value that is not live is absent, never a
stale number.

Go maps Node error codes to what Core's transport checks expect: errnos
(`syscall.ECONNREFUSED`, …), `*net.DNSError`, `os.ErrDeadlineExceeded` (a
`net.Error` with `Timeout()`), all wrapped in `*net.OpError`. Deadlines are
Go timers; a dial cancelled while Node is still connecting closes the late
socket.

### js/wasm rules this depends on

- **A Go function called from JS must not block on anything async.** File
  reads (Node `fs` callbacks), log writes, sockets and driver commands all
  are. Every export therefore runs on its own goroutine and returns a
  Promise; `hostConn.handle` (called from Node's event loop) only appends to a
  buffer and signals.
- **After Go exits, nothing may call into it.** `wasm_exec.js` leaves Go's
  timers scheduled, and Node delivers socket events on later ticks; either
  calls `_resume()` on a dead instance, which throws inside Node's event loop
  and would take a Homey app down. The host makes late resumes no-ops, clears
  Go's timers and stops delivering socket events when `go.run()` settles.
  `go.exit` never calls `process.exit`.
- Go's stdout/stderr go through `globalThis.fs`; the host keeps Node's `fs`
  for files (Lua drivers) and routes fds 1 and 2 to a logger.
- One core per process (`globalThis.ftwHost` is a singleton).

### Run it in plain Node

```sh
make drivers && homey/scripts/build-core.sh
cd homey/app && npm ci && npm run build
go run ./go/cmd/sim-sungrow -addr tcp://127.0.0.1:5502 &   # from the repo root
node .homeybuild/scripts/run-node.js --config test/sungrow-sim.yaml \
  --base-dir ../.. --mode self_consumption --for 60
```

Result (2026-12-15, Node 22.23.2, `sim-sungrow`, real `drivers/sungrow.lua`
over Modbus TCP through Node sockets): load 100–190 ms, `start` 170–240 ms;
gate `site_meter_stale` until the first meter reading, then grid export goes
from about −2.1 kW to within ±100 W in 15 s; `stop()` returns the inverter to
self-consumption, closes its socket and exits cleanly. Same behaviour as the
native build.

Known gaps: no backpressure (inbound bytes buffer in Go without limit; fine
for Modbus/HTTP-sized traffic); UDP is not lent (no mDNS from Go, no UDP
drivers); `.local` names resolve only if the Homey container's resolver
answers them (unverified); `time.Local` in js/wasm is a fixed offset from
`Date`, without DST rules — the v0 modes do not read the wall clock.

## 4. Homey app

`homey/app` is a Homey Apps SDK v3 app in TypeScript (`platforms: local`
only: Homey Cloud runs several apps in one process and has no LAN access, and
`wasm_exec.js` sets globals). Layout:

| Path | What |
|---|---|
| `app.json` | manifest: one driver `site`, custom capabilities `ftw_mode` (picker), `ftw_soc`, `ftw_dispatch` |
| `app.ts` | runs one core for the app; config and mode are app settings; status every 5 s to the device |
| `drivers/site/` | the "FTW site" device; pairing lists exactly one |
| `settings/index.html` | paste the FTW YAML config; saving restarts the core |
| `lib/ftw-host.ts` | the Node host (section 3) |
| `assets/ftw/` | `ftw-core.wasm`, `wasm_exec.js`, `drivers/*.lua` (built by `npm run core`, not committed) |
| `scripts/` | `run-node.ts`, `fake-homey.ts`, `validate.js`; kept out of the package by `.homeyignore` |

Lua drivers live in `assets/ftw/drivers`, because Homey's `drivers/` holds
Homey device drivers. Config paths such as `lua: drivers/sungrow.lua` resolve
against `assets/ftw`.

**Device.** Grid, solar and battery power are `measure_power.grid`, `.pv`,
`.battery` in FTW's site convention (+ into the site), with the sign in each
title; `ftw_soc` is the capacity-weighted SoC in %; `ftw_mode` sets the mode
(stored as the app setting `mode`; a refused mode is not stored and Homey
reverts the picker); `ftw_dispatch` says whether FTW steers the battery and,
if not, why. A closed gate or an unhealthy driver also sets the device
warning. A reading that is not live is `null`, and the device is unavailable
with the reason while the core is not running. `measure_battery` is left out
on purpose: Homey means a device's own battery by it. The device is
`excludedByDefault` from Homey Energy, which expects Homey's own device
classes and signs (next steps).

**Lifecycle.** Start, stop and restart are serialised. A refused config
leaves FTW stopped with the reason on the device until a new config is saved.
A core that dies (Go panic or exit) is restarted after 5 s, then 10, 20, …
up to 5 minutes; five failures in 10 minutes leave it stopped (the ESP32
lesson: a crash loop must not keep re-initialising hardware). `onUninit`
stops the core, which runs every driver's default mode. After a crash no
default mode runs (the Go side is gone): devices rely on their own
communication-loss behaviour until a new core starts.

**Checks.**

- `npx tsc` passes (TypeScript 5.9.3, `@tsconfig/node22`, SDK types
  `homey-apps-sdk-v3-types` 1.8.4). The `dom` lib supplies the `WebAssembly`
  types, which `@types/node` 22 lacks.
- `npm run validate` (homey-lib 2.55.1, the validator inside the `homey`
  CLI): valid at `debug`; `publish` wants driver images (not made). The CLI
  itself was not run: `homey` 4.6.4 needs Node ≥ 24 (and Docker for
  `app run`); this machine has Node 22.23.2 and no global installs were
  allowed. Nothing has run on a real Homey yet.
- `npm run fake-homey` runs `app.js` and the device under a stand-in for the
  SDK (settings, timers, capabilities, availability, warnings) against
  `sim-sungrow`. Result, 2026-12-15: no config → unavailable with the reason;
  core cannot load → counted as a failure, retried after 5 s, then running;
  self-consumption brings grid from about −2.4 kW to about −0.5 kW within the
  first poll (target 0, the simulator is noisy);
  mode `idle` → "devices run on their own", stored; `planner_self` refused,
  not stored; invalid YAML → stopped, unavailable, readings null; config
  restored → steering again; app stop → unavailable "FTW is stopped".

Not done: flow cards, Homey Energy devices, discovery-based pairing,
translations, images, and a run on a real Homey Pro.

## 5. Measurements and Homey limits

_(next step)_

## 6. Next steps

_(next step)_
