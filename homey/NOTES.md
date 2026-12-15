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

Measured 2026-12-15 on the development machine: Linux 7.3 aarch64 (Asahi,
16 KiB pages), Node 22.23.2, Go 1.26.11; core built at `cf8a223a` by
`homey/scripts/build-core.sh`; one Sungrow driver over Modbus TCP against
`sim-sungrow`; control interval 2 s. Not measured on a Homey.

### Size

| Artifact | Raw | gzip -9 |
|---|---:|---:|
| `ftw-core.wasm` | 17,629,251 B | 4,383,771 B |
| … before the Parquet stub (protobuf kept alive by inits) | 25,345,787 B | 5.7 MB |
| app package as the CLI would pack it (wasm, `wasm_exec.js`, 45 Lua drivers 1.05 MB, JS, settings) | 18.7 MB | 4.75 MB (tar.gz) |

Inside the wasm: 11.2 MB code, 6.4 MB data. Largest code: Go runtime
1.18 MB, gopher-lua 0.97, crypto internals 0.90, `net/http` 0.83,
`crypto/tls` 0.65, `internal/drivers` 0.56, `net` 0.39, yaml 0.34,
`internal/control` 0.29, paho MQTT 0.27 (name-section parse of the build).

### Memory and time

"Private" is RssAnon + VmSwap from `/proc/self/status`: memory this process
owns wherever the kernel put it. RSS on this machine also holds about 39 MB
of file-backed pages for the `node` binary, shared with every Node process.
A bare `node` process: 8.2–8.8 MB private, 44–47 MB RSS.

| | V8 defaults | `--liftoff-only` (app default) |
|---|---:|---:|
| load (compile + instantiate) | 114–125 ms | 88–190 ms |
| `start` (config, Lua driver init) | 170–240 ms | 177–190 ms |
| private after load | 120 MB | 68 MB |
| private, steady (40 s) | 148 MB | 71 MB |
| private, 2 min (two runs) | — | 75 MB |
| peak RSS (`VmHWM`) | 265 MB | 115–119 MB |
| wasm linear memory (Go heap and stacks) | 16.3 MB | 16.3 MB |
| JS heap used | 6–7 MB | 6–8 MB |
| CPU, whole process | — | 1.4–2.3 % of one core |

- **TurboFan is most of the cost.** V8 compiles hot wasm functions a second
  time with TurboFan, and those threads and their code add about 75 MB
  private and 150 MB at peak. Liftoff's baseline code is plenty for a loop
  that ticks every 2 s, so `FtwCore.load` sets `--liftoff-only` with
  `v8.setFlagsFromString` before compiling. Node documents setting flags
  after start-up as unsupported; it measurably works on Node 22.23.2 here,
  and it applies to the whole app process.
- `--no-wasm-tier-up` without `--liftoff-only` made it worse (265–270 MB
  RSS). Lazy compilation is V8's default already. `GOGC=50` saved about
  1 MB of linear memory; `GOGC=25` nothing.
- Of the roughly 66 MB the core adds, about 16 MB is wasm linear memory
  (it never shrinks), 6–8 MB JS heap, and an estimated 17.6 MB V8's own copy
  of the module bytes (kept for lazy compilation); the rest is Liftoff code
  for the functions that have run. This split is an estimate from the
  figures above, not a heap profile.
- **The hot working set is small.** The host was short of memory during the
  2-minute run (Mylla was building): the kernel swapped out about 45 MB of
  the 75 MB, and control went on, at RSS 42–47 MB and about 30 MB of
  resident private memory.
- A restart briefly holds two instances: external memory went 18 → 35 MB
  after a config change and back to 18 MB after a major GC. Not a leak.
- **No long run yet.** Private memory rose from 66 MB at start to 75 MB at
  2 minutes in two runs (lazily compiled functions, Go heap growth). A
  10-minute run was stopped at about 2.5 minutes by the session's
  memory-pressure guard (the host, not this process, was short), so whether
  it levels off is not measured. A soak of hours on a Homey is next step 1.
- 16 KiB pages round up more than the 4 KiB pages on a Homey Pro's CM4, so
  RSS here may read somewhat high. The Homey's Cortex-A72 is slower than this
  machine; expect several times longer load and start, unmeasured.

### Homey's limits

Collected 2026-12-15. Athom publishes one number, a guideline; the kill
thresholds come from users on the forum.

| Topic | Finding | Source |
|---|---|---|
| Memory guidance | Developer Tools: "A Homey app should not use more than 30 MB of memory", shown as PSS | Athom text quoted at community.homey.app/t/152562 (2026-03) |
| Kill mechanism | `memwarn` / `cpuwarn` events count warnings up to a limit; then "the app is killed". No numbers | apps-sdk-v3.developer.homey.app/Homey.html |
| Kill threshold, Pro 2023 | **unofficial**: warning above 150 MB, killed after about 50 s above it, at once above 300 MB; a Modbus app killed at 150.1 MB | community.homey.app/t/152562; /t/158723 (2026-08) |
| Kill threshold, Pro 2016–2019 | **unofficial**: about 80 MB | community.homey.app/t/152562 |
| Typical apps | **unofficial**: 30–45 MB PSS, 78–91 MB RSS | community.homey.app/t/152562 |
| Memory per app, history | v12.9.0-rc.3 raised it, rc.5 reverted it ("resulted in issues for some users") | community.homey.app/t/78211/568, /569 |
| Free memory | Homey refuses to start an app when free memory is short; a 2 GB Pro 2023 with 43 apps had about 160 MB free in 2026-11 | community.homey.app/t/79626, /t/161972 |
| Node.js | "As of Homey v12.9.0, all Homey platforms run apps on Node.js v22" | apps.developer.homey.app/the-basics/app |
| CLI | `homey` 4.6.4 needs Node ≥ 24; `app run` needs Docker on Pro 2023 and later | apps.developer.homey.app/the-basics/getting-started; registry.npmjs.org/homey |
| WebAssembly | not mentioned by Athom, neither allowed nor forbidden; no known app uses it. The JIT is on (an app tunes TurboFan with `v8.setFlagsFromString`) | community.homey.app/t/158723 |
| Native addons | "discouraged… Use packages written in plain JavaScript instead" (wasm avoids this) | apps.developer.homey.app/the-basics/app |
| `/proc` | **unofficial**: not mounted in the app sandbox; `process.memoryUsage()` RSS fails with ENOENT | community.homey.app/t/158723 |
| Sandbox and storage | apps are chroot'ed; `/userdata/` is writable | apps.developer.homey.app/guides/homey-cloud; …/the-basics/app/persistent-storage |
| Package size | no limit published; a 36 MB (zipped) Python app exists | apps.developer.homey.app/app-store/guidelines; community.homey.app/t/152539 |
| Hardware | Pro (Early 2023): quad-core ARMv8 (CM4, Cortex-A72), 2 GB RAM; Pro (2026): 4 GB | homey.app/en-at/news/homey-pro-retail-launch; homey.app/en-se/news/introducing-homey-pro-2026 |
| LAN | raw TCP to Modbus devices works from apps (existing Modbus TCP apps); use discovery addresses, `.local` names do not reliably resolve | apps.developer.homey.app/wireless/wi-fi/discovery; community.homey.app/t/104497, /t/109245 |
| Homey Cloud | no LAN access; several apps share one Node process | apps.developer.homey.app/guides/homey-cloud |

### Assessment

- **Fits the unofficial Pro 2023 limit; misses Athom's guideline.** About
  75 MB private and 115–119 MB peak RSS here stays under the reported 150 MB
  kill point with some margin, and in the range of ordinary apps' RSS. It is
  about twice the 30 MB PSS guideline, and near the reported 80 MB limit of
  the 2016–2019 models. Target Homey Pro (Early 2023) and later only.
- The 150 MB margin is the risk: the peak is during load and start, and a
  restart briefly holds two instances. Measure on a device before anything
  else (next steps).
- Size is not a problem: 4.75 MB compressed against no published limit.
- The app measures itself with `v8.getHeapStatistics()` and
  `process.resourceUsage().maxRSS`, which work without `/proc`, and logs
  `memwarn`/`cpuwarn`.

## 6. Next steps

In order; the first one decides whether the rest is worth doing.

1. **Run it on a real Homey Pro (Early 2023 or 2026).** Install with the CLI
   (Node 24, Docker), add the FTW site device, paste a config for a Modbus TCP
   inverter or the simulator on the LAN. Measure what Homey counts (Developer
   Tools PSS, `memwarn`/`cpuwarn`, `resourceUsage().maxRSS`), load and start
   time on the Cortex-A72, whether V8 honours `--liftoff-only` set at
   run time, and whether memory levels off over hours (section 5 has only
   2 minutes). Check that `.local` names fail as expected and that raw TCP to
   port 502 works from the app sandbox.
2. **Shrink memory toward Athom's 30 MB guidance.** The Modbus-only build
   is done (section 8: 13 MB less private memory). Still to measure, each
   before keeping it: JSON-only config (yaml 0.34 MB), `wasm-opt -Oz`, fewer
   inits; `GOMEMLIMIT` once the Go heap is known. V8 keeps a copy of the
   module's bytes, so every MB of wasm costs twice.
3. **Move the dispatch gate into a shared package.** Done:
   `internal/sitelogic` (section 7). `cmd/ftw` and `ftw-homey` call one gate.
4. **Cut the compile-time dependencies instead of stubbing them.** `control`
   imports `mpc`, which imports `state` (SQLite, Parquet); `drivers` imports
   `config`, which imports `state`. Narrow interfaces there would remove
   `homey/go.work` and its stubs, and shrink init work.
5. **Persistence.** Driver state that Core keeps in SQLite (energy
   counters, learned limits, battery models) has no home here. A small
   key-value interface backed by Homey's settings or `/userdata/` is enough
   for v0 features; history stays out.
6. **Pairing by discovery.** The App Store rejects apps that ask for an IP
   address where discovery could work. Map driver metadata to Homey mDNS-SD
   and SSDP discovery, and fill `host`/`port` from the discovery result
   instead of the YAML.
7. **Homey Energy.** Separate devices (grid meter, solar panel, home
   battery) in Homey's own classes and signs, converted at that door
   (`docs/site-convention.md`: "SI prefixes and 0–100 percents exist only at
   a door"). Flow cards for mode and gate state.
8. **Safety after a crash.** When the wasm instance dies, no default mode is
   sent. Either a JS-side last resort (close every socket so the devices'
   own communication-loss fallback starts at once, as now) is accepted and
   documented per driver, or drivers declare that fallback in their
   metadata and the app refuses drivers without one.
9. **Planner.** Energyplan as a second wasm module in the same app
   (in-process, as on the ESP32) behind the `mpc` contract, or the Go DP
   fallback, once memory headroom is known.
10. **Timezone.** js/wasm's `time.Local` is a fixed offset from `Date`, with
    no DST rules. Tariff-window and schedule modes need the IANA zone from
    `homey.clock.getTimezone()` and `time.LoadLocation` with embedded tzdata
    (`time/tzdata`, about 450 KB).
11. **Validate a config before stopping the running core.** Today saving
    an invalid config stops FTW (devices go to their default) and then
    refuses the new one. A `check(config)` export would let the app keep
    the old core running.

## 7. One logic base: `internal/sitelogic` (design)

Goal (Fredrik, 2026-12-15): the box, Homey and the ESP32 run one shared
body of control logic. Extract the pure decisions into a small Go package
with no I/O, no database, no `net/http` and no reflection-heavy
dependencies, so that it builds with Go and with TinyGo. `cmd/ftw` and the
Homey wasm both call it, which also removes the gate that `ftw-homey`
copied.

### Rules of the package

- **No I/O.** No files, sockets or clock: `now` is always an argument. No
  goroutines and no locks; callers keep their own (`ctrlMu` today).
- **No logging.** A decision that Core logs today comes back as a value
  (an event or a warning), and the caller logs it with `slog`. Log lines
  keep their messages and fields.
- **Plain values in and out.** No `telemetry.Store`, `config.Config`,
  `mpc` or `loadpoint` types. Readings arrive as small structs that the
  adapter fills.
- **Imports, checked by a test:** standard library `errors`, `math`, `cmp`,
  `slices`, `maps`, `sort`, `strings`, `strconv`, `time`; and
  `internal/socfloor`, which itself imports only `math`. Not `fmt`,
  `encoding/json`, `reflect`, `log/slog`, `sync`, `context`, `net`, `os`.
- Path `go/internal/sitelogic`. It stays `internal`: the ESP32 build is a
  TinyGo `main` in this module (`go/cmd/ftw-logic`), so nothing outside the
  module imports it and there is no public API to version yet.

### Layers

| Layer | Box (`cmd/ftw`) | Homey (`cmd/ftw-homey`, js/wasm) | ESP32 (TinyGo) |
|---|---|---|---|
| Decisions | `sitelogic` | `sitelogic` | `sitelogic`, as wasm in WAMR or wasm3, or native |
| Adapter: telemetry → inputs, locks, logging | `internal/control` | `internal/control` | the Rust firmware fills inputs through exports |
| I/O: drivers, API, storage | Core | Core's drivers over Node sockets | the Rust firmware |

`internal/control` keeps its exported API (`control.State`,
`ComputeDispatch`, `ObserveSiteMeterFreeze`, `control.Mode*`,
`control.PowerLimits`) as type aliases and thin adapters. Its 30,000 lines of
tests therefore keep exercising the same behaviour through the same calls.

### Stage A: this step

| Piece | From | Interface in `sitelogic` |
|---|---|---|
| Site dispatch gate | `cmd/ftw/site_dispatch_safety.go` (copied in `ftw-homey`) | `GateInput{Meter, MeterSeen, MeterUpdatedAt, FuseAmps, Phases, PhaseMetrics []Metric, Timeout, Now}` → `EvaluateGate(GateInput) GateDecision`; `GateDecision{Reason string}` with `Allowed`, `OffGrid(held)`, `FrozenMeter(frozen)`, `OwesDefaults(held)`; reasons `GateMeterStale`, `GatePhaseCurrentsStale`, `GateOffGrid`; `PhaseCurrents(metrics, phases, timeout, now)` |
| Defaults once per closed spell | `staleSiteDefaultTracker` (copied in `ftw-homey`) | `DefaultTracker.Update(blocked, siteMeter, names) (pending, entered, recovered)` |
| Frozen site meter | `control/meter_freeze.go` | `MeterFreeze.Observe(meter, ok, at, MeterSample, map[DeviceKey]Device, now) FreezeEvent`; `Frozen()`; `RepeatsAfterMove(meter, updatedAt)`. The JSON parsing of the meter's phase fields and the telemetry reads stay in `control` |
| Modes | `control/dispatch.go` | `Mode`, the eight mode constants, `AllModes`, `IsValidMode`, `Mode.IsPlannerMode`, `Mode.BatteryMayNotExport`. `PlannerMPCMode` and the UI catalogue stay in `control` (planner, labels) |
| Battery power limits | `control.PowerLimits`, `cmd/ftw/battery_power_limits.go` (copied in `ftw-homey`) | `PowerLimits` with `SoCFloor`, `HardSoCFloor`, `SoCCeiling`, `ChargeCap`, `DischargeCap`; `MaxCommandW`; `BatteryPowerLimits(driverChargeW, driverDischargeW, overrideCharge, overrideDischarge *float64) (PowerLimits, []LimitWarning)` |

The gate adapter `control.SiteMeterGate(tel, state, meter, fuseAmps,
phases, timeout, now)` reads the meter and its phase metrics, runs
`ObserveSiteMeterFreeze`, and calls `EvaluateGate(...).FrozenMeter(...)`.
`cmd/ftw`'s `siteMeterGateLocked` and `ftw-homey`'s gate both call it.
`ftw-homey` adds two preconditions of its own in front: a stopped core, and
a site without a meter (the box allows dispatch without one; Homey v0 has
no mode that needs it).

**Done (2026-12-15).** `go/internal/sitelogic` holds the pieces above, with
`boundary_test.go` enforcing the import list and pure tests for the gate,
the defaults tracker and the limits. In `control`, `Mode`, `PowerLimits` and
`MaxCommandW` are aliases. `meter_freeze.go` and the new `site_gate.go` are
adapters: they read telemetry, parse the meter's JSON and log with the same
messages and fields. `cmd/ftw`'s gate file is now aliases and one wrapper.
The Homey core calls `State.SiteMeterGate` and `sitelogic.DefaultTracker`
in place of its copies. Those copies had already drifted: the Homey gate
read the meter with `OnlineMeterW` where the box uses the reading's own
time.

Test changes are renames only: `offGrid` → `OffGrid` and the like, now
exported, plus one phase-current test moved from `cmd/ftw` to `sitelogic`
with the function it tests. All tests pass: `internal/control` (151 s),
`sitelogic`, `ftw-homey`; the `cmd/ftw` gate, off-grid, tracker and limit
tests (`-run`, not the whole package); and `api`, `appproto`, `appuplink`,
`configreload`, `ha` and `journal`. `go vet ./...`, the native
`go build ./...`, the js/wasm build, the telemetry-read check and the
protocol boundary check pass too.

### Stage B: dispatch decisions (next)

`ComputeDispatch` is one 5,800-line file that reads the telemetry store
about 100 times and the planner's types about 25 times. It moves bottom-up:

1. The pure helpers first: PI controller, slew limits, fuse phase math,
   battery full and minimum SoC, export guard.
2. A `Snapshot` struct replaces the store reads. It holds the site meter
   (W, phase values, time, held or frozen), each battery (W, SoC, time,
   limits, capacity, device ceilings), PV, chargers, the fuse and the
   planner's slot directive as plain values.
3. `DispatchState` is `control.State` without telemetry or `mpc`: PI,
   slew, previous targets and holds.
4. `sitelogic.Dispatch(state, snapshot, now) Result`. `control.ComputeDispatch`
   keeps its signature and builds the snapshot, so the existing tests keep
   covering it unchanged.

Stage C is the planner. `mpc`'s plan and slot directive become plain types
in `sitelogic`. The Go DP fallback can follow; Energyplan stays a separate
compiled worker under its own contract.

### ESP32 interface (TinyGo)

The ESP32 firmware is Rust on ESP-IDF, built for the Core2's Xtensa ESP32
and the Tab5's RISC-V P4. TinyGo cannot link into that build, so the
realistic route is a TinyGo `wasm-unknown` module run by WAMR or wasm3,
with exports that take scalars and a fixed binary layout in linear memory:
no JSON, no WASI, no JS. A native TinyGo `esp32` build only proves that the
code compiles for Xtensa. Stage A's check exports the gate and the limits
to measure size; the full tick export comes with stage B.

### TinyGo check (2026-12-15)

`scripts/tinygo-check.sh` runs the `sitelogic` tests under TinyGo, builds
`go/cmd/ftw-logic` for `wasm-unknown` and checks the module in Node
(`testdata/smoke.mjs`), then builds it natively for the Core2 and an
ESP32-P4 board. `cmd/ftw-logic/main_test.go` pins the same answers for the
normal Go build, so CI covers the exports without TinyGo.

TinyGo 0.45.0 (1 December 2026; it requires Go 1.26 and adds initial
ESP32-P4 support) is installed in `~/.cache/tinygo-0.45.0` from the
release's linux-arm64 archive (sha256 checked), with no system install.

| Build of `cmd/ftw-logic` | Size |
|---|---:|
| TinyGo `wasm-unknown`, `-opt=z -no-debug` | 12,251 B (6,236 gzipped); no imports; 128 KB linear memory |
| TinyGo `-opt=s` / `-opt=2` | 12,488 / 14,270 B |
| TinyGo `m5stack-core2` (Xtensa ESP32) | 9,076 B code, 64 B data, 8,936 B bss |
| TinyGo `esp32p4-module-devkit` | 9,066 B code; 131 KB bss is the target's heap and stack reserve |
| Normal Go, `GOOS=wasip1` | 2,074,425 B (606,939 gzipped), and it exports nothing: only TinyGo honours `//export` |

The `sitelogic` tests pass under TinyGo, the boundary test included. All 12
smoke checks pass in Node with an empty import object. A TinyGo build takes
1.5 s and about 240 MB RSS for wasm, and 3.5 s and 600 MB for the Xtensa
target.

### Open questions for Fredrik

- **Licence.** Core is AGPL-3.0-only; the ESP32 firmware's licence "is not
  settled" (its README). Linking `sitelogic` into that firmware needs either
  a compatible firmware licence or a separate licence for this package, as
  `contract/` and `go/protocol/` have.
- **A site without a meter.** The box opens the gate without a configured
  site meter; Homey v0 refuses. Should one rule hold everywhere?

## 8. Modbus-only Homey build (`ftw_modbus_only`)

Measured 2026-12-15, same machine and Node as section 5, at `201bac38` plus
this change.

### What pulled in `net/http` and TLS

`go list -deps` of the js/wasm build, non-standard packages that import
`net/http`, `crypto/tls` or `crypto/x509`:

| Package | Why |
|---|---|
| `internal/drivers` | Lua `http_*` (with a cookie jar, which brings `x/net/publicsuffix`) and `ws_*` capabilities |
| `gorilla/websocket` | the `ws_*` capability |
| `eclipse/paho.mqtt.golang` | MQTT (its WebSocket transport and TLS) |
| `simonvetter/modbus` | its TLS client; `internal/modbus` uses only its timeout sentinel |
| `cmd/ftw-homey` | `installRoots`: Node's CA store for `crypto/x509` |

In an empty js/wasm program, importing `net` costs 2.53 MB, `net/http`
4.70 MB, `crypto/tls` 4.39 MB, and a reachable TLS handshake 7.22 MB.

### The tag

`ftw_modbus_only` swaps, per file, the implementation for a refusal:

- `drivers/lua_host_http.go` (moved out of `registerHost` unchanged, with the
  transport helpers), `lua_http_request.go`, `ws_cap.go` →
  `lua_host_http_lean.go`. Every `http_*` and `ws_*` function stays defined
  and returns `nil, "<name>: not available in this FTW build (Modbus only)"`;
  `NewGorillaWS` returns no client. `HostEnv.TrialHTTP` is typed by an alias
  so `host.go` needs no `net/http`.
- `modbus/sv_timeout.go` → `sv_timeout_lean.go`. The lean build links no
  simonvetter client, and the text match in `isTransportError` still
  catches its "request timed out".
- `cmd/ftw-homey/mqtt.go` → `mqtt_lean.go`. A driver with an `mqtt` block is
  refused when it is added: `mqtt capability: mqtt: not available in this FTW
  build (Modbus only)`.
- `cmd/ftw-homey/roots_js.go` → `roots_js_lean.go` (no CA store).

Without the tag, every build is as before: the native `go build ./...` and
the `drivers`, `modbus` and `ftw-homey` tests pass. Test files for the
removed code carry `!ftw_modbus_only`. The lean build's own test:
`go test -tags ftw_modbus_only -run ModbusOnly ./internal/drivers`.
`LEAN=1 homey/scripts/build-core.sh` builds it and stages only the drivers
that call none of `http_*`, `ws_*` or `mqtt_*`.

### Size and memory

Both cores built the same way, run by `run-node.js` for 40 s with
`--liftoff-only` and `test/sungrow-sim.yaml`. **No device answered**: the
simulator was not running, so the Sungrow driver got "connection refused"
on every poll and the gate stayed `site_meter_stale`. This compares load,
start and idle with reconnect attempts. Steady polling added 4–7 MB in
section 5 and is not measured here.

| | default | `ftw_modbus_only` |
|---|---:|---:|
| `ftw-core.wasm` | 17,648,201 B | 10,272,656 B (−42 %) |
| gzip -9 | 4,388,014 B | 2,687,137 B |
| staged drivers | 45, 1.4 MB | 25, 720 KB |
| load | 112 ms | 62 ms |
| `start` | 179 ms | 169 ms |
| private after load | 68.3 MB | 45.2 MB |
| private, 40 s | 64.3 MB | 50.8 MB |
| peak RSS (`VmHWM`) | 113.8 MB | 95.6 MB |
| wasm linear memory | 14.5 MB | 11 MB |
| JS heap used | 6 MB | 6 MB |
| CPU, whole process | 0.2–0.7 % | 0.2–1 % |

A bare `node` is 8.4 MB private, so the core's own share falls from about
56 MB to 42 MB. PSS moved with page-cache reclaim on this busy machine
(102 → 58 MB within one default run), so private memory is the figure to
compare.

### What it costs

20 of the 45 bundled drivers call `http_*`, `ws_*` or `mqtt_*` (13 HTTP, 2
WebSocket, 8 MQTT; some use more than one), so they cannot run in this
build. Among them is Ferroamp over MQTT. The 25 that can: ctek, ctek_v2,
deye, deye-svk, ferroamp_modbus, foxess_h3_smart, fronius,
fronius_smart_meter, goodwe, growatt, huawei, kostal, pixii, sdm630, sma,
sma_pv, sofar, solaredge_legacy, solaredge, solaredge_pv, solis,
solis_string, sungrow, victron, zuidwijk_p1.

### A shutdown bug these runs found

With no device answering, `stop()` crashed in both builds with
`TypeError: Cannot read properties of undefined (reading 'exports')` in
`wasm_exec.js` `valueNew`. Go runs every runnable goroutine before it hands
a call back to JS. Because no write had to wait for a socket, the program
exited inside the `new Promise(executor)` that `stop` returns, and
`wasm_exec.js` then read the instance it had just deleted. Section 5's runs
had a live simulator and never hit this. Fix: `main` waits one timer tick
before it returns, so the program always ends from a top-level resume. Both
builds now stop cleanly (19–23 ms, exit 0).

### Toward 30 MB

At about 51 MB private, the lean core still holds well over Athom's 30 MB
(which is PSS, and Homey's own figure has not been measured; section 6
step 1). What remains: an estimated 10 MB is V8's copy of the module bytes, 11 MB
is Go's linear memory (it never shrinks), and the rest is Liftoff code and
V8 itself. Within this design, the next levers are those in section 6
step 2. A core far below 30 MB would run `sitelogic` as a TinyGo module
(12 KB, section 7) with drivers outside Go. That is a different
architecture and a question for Fredrik.
