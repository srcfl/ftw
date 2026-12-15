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

_(next step)_

## 3. Host interface (Go ↔ JS)

_(next step)_

## 4. Homey app

_(next step)_

## 5. Measurements and Homey limits

_(next step)_

## 6. Next steps

_(next step)_
