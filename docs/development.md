# Development

The repository is split into core, drivers and optimizer. See
[architecture.md](architecture.md) before moving responsibilities between
them.

## Fast loop

```bash
make dev          # Ferroamp + Sungrow simulators and core; creates config.local.yaml when missing
make sim-ocpp     # Evify OCPP charge points against a running FTW
make test         # Go suites
make e2e          # explicit full-stack simulator test
npm test          # web tests
make verify       # pre-commit: tests, script checks, Energyplan bundle check, vet and build
make ci           # Go suites, e2e, builds and browser smoke
```

Prefer a narrow package or test while iterating, then run `make verify`. Use
`make ci` for a complete local handoff pass. `make verify` and `make release`
also need Python 3 for the release scripts and the bundle verifier.

Run core alone:

```bash
cd go
go run ./cmd/ftw -config ../config.local.yaml -web ../web
```

The UI listens on the configured API port, normally 8080.

## Optimizer

The optimizer is the compiled Energyplan worker checked in at
`optimizer/native/bundle`; see [its README](../optimizer/native/README.md).
There is no toolchain or virtual environment to set up. Development builds plan with Core DP unless
`planner.engine: energyplan` is set; Core then runs the worker for this host
from that directory. `make native-solver-test` verifies the bundle and runs
the worker tests when the host has a bundled worker.

## Live-data UI work

`FTW_PROXY_UPSTREAM` forwards local `/api/*` requests to a live LAN instance
while serving UI files from the worktree. Writes are blocked by default.

```bash
FTW_PROXY_UPSTREAM=http://192.168.1.20:8080 \
  go run ./go/cmd/ftw -config config.local.yaml -web web
```

Set `FTW_PROXY_READONLY=0` only for an intentional live write session.

## Containers

[`deploy/docker`](../deploy/docker) builds a local 0.x image from a published
release package; see [native-beta.md](native-beta.md). The root
`docker-compose.yml` and `docker-compose.macos.yml` (Core, `ftw-updater`
sidecar and Mosquitto) belong to the frozen 1.x–3.x Docker line. Local Compose
overrides are machine-specific and untracked.

## Generated files

`bin/`, `release/`, `artifacts/`, `dev-data/`, local databases, caches and
`node_modules/` are disposable and ignored. Do not treat generated output or
agent plans as project documentation.

`drivers/*.lua` is ignored too: it is a snapshot of the commit pinned in
[`drivers/BUNDLED_SOURCE.json`](../drivers/BUNDLED_SOURCE.json), fetched, never
authored here. A fresh clone or `git worktree` therefore starts without it,
and the first `make test` fetches it; this needs `curl`, `jq` and network
access. `make drivers` fetches it again. Later runs cost nothing.

## A test box

First setup is tried on real hardware with a real phone.
[`scripts/testbox.sh`](../scripts/testbox.sh) turns a Raspberry Pi (Raspberry
Pi OS Lite 64-bit, on the network, with ssh and passwordless sudo) into a box
that runs this checkout:

```bash
scripts/testbox.sh <ssh-host> install   # build this checkout, install it as install.sh does
scripts/testbox.sh <ssh-host> reset     # factory reset: a new box again
scripts/testbox.sh <ssh-host> status    # owner, phones, Bluetooth, FTW Cloud
scripts/testbox.sh <ssh-host> logs      # follow Core's log
scripts/testbox.sh <ssh-host> offline   # take its Wi-Fi away for a while
scripts/testbox.sh <ssh-host> online    # give it its Wi-Fi back now
```

`install` and `reset` wipe every trace of a home, so they run only on a box
the script installed, and refuse a computer that has an FTW of its own. The
box talks to the real FTW Cloud; a reset first asks it to forget the home.
After either, the box is new and the app beside it finds it over Bluetooth
([pairing.md](pairing.md#beside-the-box-over-bluetooth-proposed)).

A box in a home is on the air over Bluetooth for a minute and a half after
it starts, and while a phone is there. A test box stays on the air, so the
people and agents who test against it reach it at any hour: `install` sets
`FTW_NEARBY_ALWAYS_ON=1` for the `ftw` service
(`/etc/systemd/system/ftw.service.d/testbox.conf`). To see what a home's box
does, remove that file, run `sudo systemctl daemon-reload` and restart
`ftw`; `journalctl -u ftw` says when the box leaves the air.

To start over, run `reset`, then let the phone forget the home under
**About FTW → Remove this phone**: the next thing the app shows is the box
found again. The box also takes a reset from an owner's phone over
Bluetooth, but nothing in the apps asks for one yet.

To see the app's Wi-Fi step, a new box needs no network: `offline`
disconnects its Wi-Fi, keeping the saved network, and the phone shares its
own from the app. Should that fail, the box connects again by itself after
ten minutes, or at its next restart.

A box with no network is out of ssh's reach, so `reset`, `offline` and
`online` go over Bluetooth too, from a Mac beside the box:

```bash
swift scripts/testbox-ble.swift reset              # Wi-Fi back, then a factory reset
swift scripts/testbox-ble.swift offline 30         # Wi-Fi away for 30 minutes
swift scripts/testbox-ble.swift online
```

`install` puts `ftw-testbox-ble` on the box for this: a root service that
adds a second Bluetooth service beside Core's and runs the same scripts
these commands run over ssh. It takes a command from anyone in range,
without pairing, so it exists on a test box only: no release carries it,
and each command first checks for `/etc/ftw-testbox`. macOS asks once
whether Terminal may use Bluetooth. A reset also removes every phone's
Bluetooth bond, so the phone pairs anew. The box keeps a trace of its
Bluetooth traffic since the last reset, for a try that went wrong:
`sudo btmon -r /var/tmp/ftw-testbox.btsnoop` on the box (the one before is
`.btsnoop.1`).
