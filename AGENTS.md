# FTW Core guide

The one guide for people and agents in Core. Shared skills live in
[`.agents/skills/`](.agents/skills/); `.claude/skills` links there.

FTW makes mixed home energy equipment work together through local planning,
safe control and clear feedback. Its default must serve a novice and earn an
expert's trust. [VISION.md](VISION.md) and [docs/roadmap.md](docs/roadmap.md)
set the direction; they do not claim that all of it has shipped. Fredrik owns
the direction; Sourceful develops and maintains FTW. To contribute, read
[CONTRIBUTING.md](CONTRIBUTING.md). Licence: AGPL-3.0-only with the
Energyplan combination permission; `contract/` and `go/protocol/` are
Apache-2.0 ([LICENSING.md](LICENSING.md)).

## Product rules

- Meet a concrete household need with the least total complexity. Every new
  setting, service or framework needs a reason. Keep expert access and Lua
  customization.
- Simplifying keeps working behaviour. Removing a setting handles its stored
  state; hidden configuration must not keep steering a site.
- Keep request, acceptance, command, device response and measured effect
  apart. Show freshness and failures in the normal view.
- A screen shows facts. Explain only when something is off, or one tap away.
- Battery wear cost defaults to zero. Include charge/discharge efficiency.
  Keep min/max SoC limits apart from forecast-based caution.
- Agentic first. Setup, configuration and troubleshooting go through the
  owner's own assistant; the box's pages stay complete; the apps serve daily
  use. Build each capability for the assistant first: a tool that says what
  it does and which right it needs, and a refusal that names the cause, the
  missing right and where the owner grants it.
- Keep the loop open and safe. An assistant may try a driver or Core change
  on the owner's own box, keep it on the owner's yes and send the tested
  change as an issue. Core validates every command, trials end on their
  own, and maintainers review every change before a release.
- Automation and agents express goals, schedules and proposed plans; Core
  validates and dispatches. Temporary control expires; stored user goals
  persist. Local operation survives loss of the caller or the cloud.
- Decide scope exclusions with the owner as needs arise.

## Architecture

- **Core**: [`go/cmd/ftw`](go/cmd/ftw), [`go/internal`](go/internal) and
  [`web`](web). Core owns state, telemetry, control, safety, API and UI.
- **Drivers**: Lua, run by [`go/internal/drivers`](go/internal/drivers);
  [`lua.go`](go/internal/drivers/lua.go) defines the host API. Each driver
  implements `driver_init`, `driver_poll`, `driver_command` and a safe
  `driver_default_mode` ([docs/writing-a-driver.md](docs/writing-a-driver.md)).
  `drivers/*.lua` is a snapshot that `make drivers` fetches from
  [`srcfl/device-drivers`](https://github.com/srcfl/device-drivers) at the
  commit in [`drivers/BUNDLED_SOURCE.json`](drivers/BUNDLED_SOURCE.json).
  Never edit it here: fix the driver there, then move the pin.
- **Optimizer**: the compiled Energyplan worker in [`optimizer`](optimizer),
  behind the contract in [`go/internal/mpc`](go/internal/mpc). It proposes
  plans; Core validates them and keeps a Go fallback. Energyplan's source,
  tests and benchmarks stay in its private repo; Core gets only compiled
  workers, checksums, licences and notices
  ([docs/energyplan-contract.md](docs/energyplan-contract.md)).

A separate module needs a concrete benefit, a narrow versioned contract, its
own failure and update behaviour, and a safe state when it is missing. No
optional module bypasses Core safety. Read
[docs/architecture.md](docs/architecture.md) for the system map and
[docs/site-convention.md](docs/site-convention.md) before changing power math.

Other entry points: control tick in [`go/cmd/ftw/main.go`](go/cmd/ftw/main.go),
config in [`go/internal/config`](go/internal/config) and
[`config.example.yaml`](config.example.yaml), routes in
[`go/internal/api/api.go`](go/internal/api/api.go), safety in
[`go/internal/control`](go/internal/control) and
[`go/internal/telemetry`](go/internal/telemetry), storage in
[`go/internal/state`](go/internal/state).

## Invariants

- Positive W flows into the site; negative W flows out. Only a driver
  converts vendor signs.
- Planner output is never sent straight to hardware. Core validates every
  command.
- Stale site-meter data stops dispatch.
- A failed or stale driver gets its autonomous default mode.
- Every clamp guards a quantified hardware or control risk.
- Persistent device state is keyed by stable hardware identity, not a YAML
  name.
- Database queries stay in [`go/internal/state`](go/internal/state).
- The box is the record. Clients express intent; the box decides.
- Never fake live. Freshness is two fields, `carrier` and `srcState`
  ([docs/protocol.md](docs/protocol.md#freshness)).
- Never hand-write a name that lives in
  [`contract/registry.yaml`](contract/registry.yaml); Core generates its
  constants ([contract/README.md](contract/README.md)).
- Lane 0 frames have a fixed length; the padding is a privacy control. Over
  the relay they keep a fixed cadence. Through FTW Cloud one goes after each
  finished driver poll, whether or not a value moved, plus a beat when none
  has gone for the subscribed period, so the timing shows the poll rhythm and
  never which reading moved (Fredrik, 16 October 2026). The proposed FTW
  Cloud uplink is not padded, so it sends lane 1 frames without the bulk
  buckets and never lane 0. A phone's own session rides inside it as `tun`,
  with its lane 0 padding intact.
- FTW Cloud may hold a readable copy of what the owner enabled. It carries
  the phones' sessions with the box as ciphertext it cannot read or forge,
  and never chooses actions; the box judges what arrives as it does over the
  relay ([ADR 0008](docs/adr/0008-ftw-cloud.md), proposed;
  [docs/protocol-cloud.md](docs/protocol-cloud.md)).
- Local execution is the default; cloud is opt-in.

## Code

- Log with `slog`.
- Prefer explicit mutexes and simple ownership over clever atomics.
- Keep packages cohesive; depend on narrow interfaces.
- Go tests sit beside the code as `_test.go`; full-stack tests live in
  [`go/test/e2e`](go/test/e2e).
- Code, types, tests and driver metadata are the detailed docs. Write prose
  only for architecture, safety rules or operator steps the code cannot
  explain. When behaviour looks wrong, read the source and its tests before
  adding a document. Keep [docs/](docs/) small and current.

## Build and test

```bash
make test         # Go suites
make verify       # tests, compose migration, vet and build
make e2e          # full local stack
make dev          # simulators + app
make siterig      # FTW against device-simulator's house and a real fuse
make siterig SITERIG_SET=s1-25,m2-25  # the scenarios you work on
make build-arm64  # Raspberry Pi binary
make release      # local release artifacts only
npm test          # web tests
```

Run the narrow package or test while you work, then `make verify` before
handoff. To prove a Core, API or control change on a running instance, use
[`.agents/skills/verify-ftw`](.agents/skills/verify-ftw/SKILL.md).

Leave the full site rig to its own machine. It runs every scenario on each open
pull request from this repository that touches control, drafts too, and posts
the result as the status `siterig/fast`
([how](go/test/site/README.md#where-it-runs)).

These rules have a check; the check is the authority:

| Rule | Check |
|---|---|
| No driver source committed; every pinned driver fetches | `scripts/sync-bundled-drivers.sh --check`, `make drivers-present` |
| A changed driver raises its version | `make driver-versions`, `make driver-versions-across-pin` |
| Generated contract constants match the registry | `cd go && go test ./internal/appproto ./internal/apiauth ./internal/notifications` |
| `go/protocol` imports nothing from the box | `make protocol-boundary` |
| The FTW Cloud uplink reaches no control code | `make cloudlink-boundary` |
| No new direct reads of cached telemetry | `.github/scripts/check-telemetry-reads.sh` |
| No data races in the control-loop packages | `.github/scripts/race.sh` |
| A user-visible change has a changeset; never `major` | `.github/workflows/changeset-check.yml` |
| The published box image holds today's onboarding | `scripts/check-box-image.sh`, also run by `scripts/deploy-balena.sh` |
| No agent planning docs or scratch notes | `.github/check-no-planning-docs.sh` |
| No new legacy brand copy | `.github/brand/check-brand-cleanup.sh` |

## Working with others

Several people run agents here at once.

- Name the PR in every `gh pr view`, by number or URL. Without one, `gh`
  takes the current branch, often `master`.
- Read a PR's reviews before you recommend closing, replacing or reworking it.
- An open PR on the files you are about to change goes first: build on
  it, or say so and pick other work.
- Age alone does not let you close a PR or move another person's commits.
  Keep unique work and talk to the active author.
- "This already exists" needs evidence: a test or a run for behaviour, both
  versions rendered for anything visual.
- One coherent change per PR, inside the owner's chosen scope. Pair
  cross-repo changes. Needed fixes, security, recovery and maintenance still
  go ahead.
- Do not request reviewers or ping people automatically; follow an explicit
  owner assignment ([APPROVAL_POLICY.md](APPROVAL_POLICY.md)).
- A person reviews web/UI changes in a browser. AI review, a GitHub approval
  or reading the source is not enough.
- Keep VISION.md and the roadmap current, and mark proposed behaviour as
  proposed until it ships. Task breakdowns, run logs and work reasoning go in
  the PR description, not the repo. A code PR carries its tests and, when
  needed, a changeset.

## Releases

Operator detail: [docs/self-update.md](docs/self-update.md). Install paths:
[docs/install.md](docs/install.md), [docs/native-beta.md](docs/native-beta.md).

- **Versions.** Changesets drive the 0.x line: `patch` for a fix, `minor` for
  a visible new capability or a change that needs user action. The owner
  approves a `minor` in the PR.
- **Channels.** Only two. **beta** gets every candidate; **stable** promotes
  the exact commit already published and validated as beta.
- **Drivers ship with Core.** A release carries the pinned drivers, and
  `ftw update` and `ftw rollback` move them with Core, so a driver fix is a
  pin bump in the next beta. The signed driver channel brings new drivers to
  every box between releases; update and rollback keep an owner's chosen
  driver version ([docs/device-repository.md](docs/device-repository.md)).
- **The box image follows onboarding.** People flash a published `.img` with
  one release inside, named in `deploy/balena/image-version`. A new box runs
  that release through its first setup, however new the fleet's is. So as soon
  as a change affects onboarding, make and publish a new image: Bluetooth,
  Wi-Fi, pairing, the setup steps, `deploy/balena`, or the balenaOS under it.
  The change is not finished until that image is out. Before it is published,
  flash a card from the file itself and set the box up with both the iPhone
  and the Android app. Everything else reaches the boxes through the fleet
  and needs no new image.

To release:

1. Merge the Version Packages PR.
2. Dispatch [`native-release.yml`](.github/workflows/native-release.yml) on
   `master` for `v0.X.Y-beta.N` from that exact commit.
3. Run the beta for a week on the home box and at least one other real site,
   with no open `release-blocker`.
4. Dispatch the same workflow for `v0.X.Y` stable, naming the tested beta.
   It checks the source commit and assets and keeps GitHub
   `releases/latest` on the old 2.x line. Newer betas may ship meanwhile; it
   refuses a stable only when a newer stable exists.
5. The signed driver channel needs no step: device-drivers promotes each
   `drivers-beta` to `drivers-stable` in the same run. By hand:
   `gh workflow run ftw-drivers-release.yml -R srcfl/device-drivers --ref main -f channel=stable`.

The workflow runs only from `master`, and a beta tag must match
`package.json` there. There is no patch branch: fix on `master`, publish the
next beta and promote that; its week on real sites starts again.

The owner cuts every release unless they hand that duty to someone. A beta
needs green CI and nothing else; the owner may merge ahead of a pending
review, which then happens on the running beta. A merge does not publish a
beta; the target is one a week
([ADR 0007](docs/adr/0007-self-updating-binary.md)). Testers report findings
in issues that name the beta. Label a finding `release-blocker` when the line
must not reach stable until it is fixed. Green CI alone does not set product
priority.

2.x and 3.x get no more releases, not even safety hotfixes or betas. Do not
recommend 3.x beta as an install or a step on the way. The old Docker
tags and receipts stay for recovery and audit only, and Git history keeps the
workflows. Do not dispatch old workflow revisions or the old Home Assistant
path, and do not move old `latest` aliases to 0.x, since installed old clients
cannot migrate through them.

To switch a site, use a second SD card or host, or a separate Docker project
with new data; guided migration of settings and history has not shipped.
Keep the old data, verify backup and recovery, and confirm that only one Core
controls the equipment, also after a reboot.
