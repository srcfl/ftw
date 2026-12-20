# Updates and release channels

[ADR 0007](adr/0007-self-updating-binary.md) defines the move to a native
Core. `v0.131.0-beta.1` is the first published native beta. No native stable
release or guided migration for an existing box has shipped.

There are two channels:

| Channel | Tag | Use |
|---|---|---|
| `beta` | `v0.X.Y-beta.N` | Test each candidate on real sites |
| `stable` | `v0.X.Y` | Promote the same source commit after beta validation |

An old saved `edge` choice becomes `beta`. Native Core selects only published
0.x releases with a matching Linux package and checksum. Its launcher keeps
the current and previous releases for a same-schema rollback. A full backup
is still needed to recover older data or a failed disk.

## Existing 1.x, 2.x and 3.x boxes

**2.x and 3.x will receive no further updates. All new releases use the new
0.x line. Switch now to follow current development. Do not install 3.x beta
or use it as an intermediate upgrade.** Old 0.x up to 0.130.x and 1.x are also
retired. Start with [Install and update FTW](native-beta.md), which identifies
the install type before giving commands.

A second SD card/host or separate Docker project lets an owner switch now with
new settings and data. Guided migration preserving config, history, identity
and goals has not shipped. Do not copy old databases into new Core or bypass
the fresh installer's checks. If those data must move first, get help for that
site and retain a verified backup off the host and a tested way back.

Old Docker's Update Center and updater still run their installed code. They
may offer old releases; choosing beta does not migrate to new 0.x. Do not use
those controls, moving image aliases, manual Core/updater swaps or retired
migration scripts to cross lines. The scripts on master refuse the old paths.

GitHub `releases/latest` and old Docker `:latest` aliases remain on old 2.x to
avoid sending incompatible packages to old clients. They are not current
release recommendations and will not receive new 2.x updates. New releases use
exact 0.x tags. Publication never installs a release on a site by itself.

### Pilot: an older native systemd site

This is not the user migration path. `migrate-native` in the
[operator CLI](../scripts/ftwctl.py) moves an older **direct native systemd**
site, one whose unit runs `/opt/ftw/ftw` as the `ftw` user, onto 0.x release
slots. It installs v0.198, the last release that imports the old history. The
owner's home box was moved with it. It stages the release under a separate
root, `/opt/ftw-native` by default, and switches the unit with a drop-in, so
such a box keeps a different layout from a fresh install. Run it on another
computer, through an SSH tunnel to the box's API:

```bash
ssh -N -L 18080:127.0.0.1:8080 box.example
python3 scripts/ftwctl.py --url http://127.0.0.1:18080 status
python3 scripts/ftwctl.py --url http://127.0.0.1:18080 backup --output-dir ~/FTW-backups
python3 scripts/ftwctl.py --url http://127.0.0.1:18080 migrate-native \
  --host box.example --tag v0.198.0-beta.1 \
  --data-dir /srv/ftw/data --config /app/data/config.yaml \
  --user-drivers /app/data/drivers --check-only
```

Remove `--check-only` and pass `--backup ~/FTW-backups/<printed-name>.ftwbak`
only after checking the paths against that box. The CLI requires a backup from
the last 24 hours whose size and SHA-256 match Core's verified archive. It
checks that the same archive still exists under the service's data bind on the
box and that its site identity matches the SSH host. This avoids copying a
large archive back to `/tmp` or mixing up two boxes on the same version. It
then changes only the systemd start override and compares version, health,
driver names and working driver count. On failure it tries the old start
command. If old Core cannot read the data after a failed trial, it restores
the verified archive before retrying old Core. Keep the printed recovery-copy
path if automatic recovery fails. The CLI prints the active phase, elapsed time and completed/total bytes when
known; it says when a total is unknown. If LAN auth is on, set `FTW_API_TOKEN`
in the CLI process environment. Never paste that token into a command line.

Then wait until
[the import is done](backup-and-restore.md#finish-an-old-history-import)
before you update the box to a newer release.

The pilot refuses Docker and Home Assistant installations. Use the separate
setup paths in [the switch guide](native-beta.md#coming-from-an-older-ftw) for
those sites. A successful empty-data smoke test does not prove migration of
a live household.

## Native 0.x releases

User-visible changes need a Changeset. The Version Packages PR updates
[`package.json`](../package.json) and [`CHANGELOG.md`](../CHANGELOG.md).
After it merges, the owner dispatches
[`native-release.yml`](../.github/workflows/native-release.yml) on `master`
for an exact `v0.X.Y-beta.N` tag. A beta waits for a green `simlab` status on
that commit: the simulation lab (srcfl/ftw-cloud `sim/`) runs every master
commit end to end, from a new box to an update and a failing card. The
workflow checks the source commit,
runs `make verify`, builds ARM64 and AMD64 packages, verifies their hashes
and publishes a prerelease. A `dry_run` checks the build without creating a
tag or release. A retry may keep a published asset only if its bytes match.

Before updating a test site, check that the workflow succeeded for the
chosen commit. The published `ftw-native-release.json` records that commit,
tag, channel, state schema and both package hashes. Match it to the release's
archives and `.sha256` files. Then follow
[Update a native box](native-beta.md#update-a-native-box) through SSH or a
local terminal and check the running version, health and live readings.
Publishing the release and installing it on a box are separate steps.

A native beta must run for a week on the home box and at least one other real
site with no open `release-blocker`. Only then can the owner dispatch the same
workflow for `v0.X.Y` stable, naming the tested `source_beta`. Stable checks
the published beta receipt and package hashes and uses the same source
commit. Beta and stable contain different embedded version strings, so each
package has its own hash and receipt. A tag, green CI run or published package
alone is not field validation.

On a native site the owner chooses when to update, from More → Version, on
the machine, or from their own timer or agent.
[Try the 0.x beta](native-beta.md) is the tester's guide. The installer puts
the `ftw` command on `PATH`:

```bash
ftw status                   # version, published release, last update, health
ftw update                   # install the next release on the saved channel
ftw update --channel stable  # change the channel first
ftw rollback                 # return to the previous release
```

`ftw update` first checks that the disk has room: three times the current
release, for the archive, the unpacked release and some margin for the data
on the same disk. Core then downloads and verifies the 0.x package, stages
the new slot and restarts through the launcher. A native update keeps the
data in place and takes no local rollback point. On a terminal each step
shows a bar with size, rate and time left and ends as one line with its
duration; in a log or script it is one line per step. Core records every
finished step with its own timing, so a step that ends between two reads is
still shown. `ftw update` waits through the restart, including a history
migration, and reports the version and health that result. A trial only
becomes current after its first control tick;
a failed trial falls back to the previous Core, and `ftw update` names the
Core that runs. Already current exits 0, so a script can run the step
unattended; a failed step exits 1. The same steps are Core API calls. A
release that changes stored data (the state schema) cannot be installed
natively yet; `ftw update` stops before it changes anything.

`ftw rollback` returns to the previous release when it reads the same data.
`ftw status` also shows free space for releases and backups, and any local
rollback points an older Core left; native Core does not use them, so they
can be deleted.
On a native or Docker install, More → Version shows the running version and
any newer release. **Update FTW** starts the same update through Core's API,
with no separate updater. The dialog shows downloaded bytes, completed steps and
connection loss during restart, then reloads and shows the result. A failed
version needs an explicit **Try this version again** action; an unsupported
change to stored data or an unready installation cannot start an update.
When the box keeps the release before, **Go back to** it runs the same step
as `ftw rollback`. After going back the dialog names the release it left, from
`from` in `GET /api/version/update/status`, and **Skip** stops offering that
release until a newer one is published (`POST /api/version/skip`).
`ftw` and the API still handle channel changes and backups. See
[ADR 0007](adr/0007-self-updating-binary.md) and
[full backup and restore](backup-and-restore.md).

Nothing updates by itself. When a newer release appears that an owner can
install from the app, the owners' phones get one `update.available` notice
(on by default, once per version, also across restarts and channel switches;
never for a skipped version). A release that changes stored data, an unready
installation, a disk without room for the download and a version that failed
on this box get no notice; the Version row says why.
Viewers get none. A tap opens the Version row, where the owner starts the
update. After it, `update.installed` says which version runs.

Docker 0.x from [`deploy/docker`](../deploy/docker) runs the same launcher,
with its release slots in a volume of their own at `/opt/ftw`. It has the
same **Update FTW** button, `ftw update`, trial and fallback. Docker's restart
policy starts the launcher again where systemd does on a native box. Run
`ftw update` and `ftw rollback` in a container of their own
(`docker compose run --rm --entrypoint ftw ftw update`): Core's restart ends
every other process in its container. The image carries one release. The
first start installs it; a rebuild with a newer `FTW_VERSION` installs that
release once, as a trial; an older one changes nothing. A balena box
([`deploy/balena`](../deploy/balena)) is built from the same image and starts
the same way, so a fleet deploy with a newer `FTW_VERSION` is such a
rebuild; a box goes back with `ftw rollback`, not with an older deploy. See
[Docker](native-beta.md#docker).

### Take a balena fleet back

When a release turns out bad, name it in `FTW_WITHDRAWN` and pin the fleet to
the balena release it ran before. Two commands, one right after the other:

```bash
balena env set FTW_WITHDRAWN v0.166.0-beta.1 --fleet <org>/<fleet> --service ftw
balena fleet pin <org>/<fleet> <commit of the earlier balena release>
```

Each box that runs the named release starts the image's older one, once as a
trial that falls back if it does not start, as an update does. Settings,
devices and history stay. A box that has already moved on to a later release
is left alone, and Core no longer offers the named release on any box in the
fleet. Several releases are separated by spaces.

- The launcher in the image a box goes back to must know `FTW_WITHDRAWN`. It
  comes with the release, so a fleet can go back to the first release that
  has it, and no further this way. Before its first release with
  `ftw-launcher` a fleet ran Core straight from the image, so there the pin
  alone is enough.
- A release that changes stored data cannot be left this way. The box stays
  on it and the log says so.
- A box that is offline goes back when it next gets the fleet's release.
- Deploy the corrected release as usual, and let the fleet follow it again
  with `balena fleet track-latest`. `FTW_WITHDRAWN` may stay: it names the
  bad release and nothing else.

Core, the compiled Energyplan worker and the Lua drivers pinned in
`drivers/BUNDLED_SOURCE.json` ship in one package, so `ftw update` and
`ftw rollback` move the drivers with Core. Core validates plans and keeps its
Go fallback. A newer driver installed from the signed channel runs until a
release brings a newer one, an older one chosen on purpose stays, and a
rollback runs the selection again; see
[device repository](device-repository.md). There is no optimizer sidecar in
the native install.

## Fix trials

An owner's AI assistant can try a Core fix on the owner's own box before
anyone reviews it as a pull request. The assistant sends one patch through
FTW Cloud's `core_fix` tool. CI builds it on the exact release the box runs,
the box runs it for a short window, and the owner keeps it or the box goes
back by itself. Every step that changes something needs `confirmed: true`
from the assistant and a live setup grant (`ftw.setup.write`).

**Read this before you say yes.**

- A fix runs with Core's full rights on the box: it reads and writes the
  settings, the stored secrets and the history, and it controls the
  equipment.
- The fallback guards against a broken fix, not a hostile one. A hostile
  patch can turn off its own revert, keep itself, or change files outside
  its slot.
- A revert, and the end of a trial without keep, puts back `config.yaml`
  and the settings document only. Anything else the fix changed stays:
  history, access grants, tokens, files and drafts. A revert removes
  nothing a hostile patch planted.
- The box trusts FTW Cloud for the fix's tag and SHA-256. It trusts anyone
  who can write releases or tags in `srcfl/ftw-candidates`, or who holds
  that repository's CI token for Cloud, to supply the build.
- The test results, the log tail and the error CI reports come from the
  job that ran the patched code, so a pass proves nothing about safety.
  The `core_fix` tool marks them as untrusted.
- The assistant sets `confirmed`. The box cannot tell the owner's yes from
  one that a web page or a document planted in the assistant's context.
  Read what the fix changes in Settings → System before you keep it.
- The patch, the build log and the test log are public and stay public in
  [`srcfl/ftw-candidates`](https://github.com/srcfl/ftw-candidates). Keep
  names, addresses and keys out of a fix.

1. **Build.** Cloud stores the patch and dispatches the
   `core-fix-candidate.yml` workflow in `srcfl/ftw-candidates`, which also
   holds its helper, its tests and the full list of refused paths. A trusted
   job fetches the patch from Cloud, refuses paths a fix may not touch,
   checks that the box's release tag in `srcfl/ftw` names the box's commit,
   and checks that the patch applies. A build job with no token and no
   secrets applies it and runs `go build` and the base release's packaging
   script for ARM64 and AMD64 as `<release>-fix.<id>`, for example
   `v0.182.0-fix.k3m9q2xa`. It runs no tests and no code from the patch. A
   separate test job runs `go vet` and the Go and web tests; it has no
   token, and its result is for reading only. A publish job checks the
   archives against the build job's SHA-256 values, refuses an archive more
   than twice the size of the base release's, and publishes them, with
   `fix.patch` and `ftw-fix.json`, as a prerelease. CI then posts the stages,
   a test summary, a bounded log tail, the tag and each archive's SHA-256 to
   Cloud.
2. **Trial.** The assistant asks the box to try the tag and the SHA-256 for
   its architecture, for 1 to 60 minutes (30 by default). Core reads
   `ftw-fix.json`, refuses a build for another tag, one built on another
   commit than the running Core's own (a development build with no clean
   commit tries no fix), or one more than twice the size of its own
   release's archive, checks the space for the real size, and refuses
   unless the published checksum names that SHA-256. It installs the build
   in its own slot, copies the settings and `config.yaml` aside, and
   restarts into the fix as a trial. It refuses while the settings from an
   earlier trial still wait to go back; a restart tries that again. The
   launcher starts the fix once, and only within five minutes of the build
   being ready on the box and before the next reboot; a later start runs
   the release instead.
3. **Keep or go back.** The fix never commits by itself. After its first
   control tick the owner can keep it, from the assistant or in Settings →
   System, which shows the fix id, the files it changes, the patch's SHA-256
   and a link to its release. When the window ends Core stops it cleanly
   and the release before it starts. A crash, a kill, a reboot or a stop
   for any other reason does the same: the launcher finds the trial slot
   still set and starts the release before it. That release then puts the
   settings back, settles the record and removes the fix's files.
   **Revert now** in Settings → System ends the trial at once. A kept fix
   runs as the current release with the usual hour of probation and stays
   until an update or a rollback replaces it; **Revert** in Settings →
   System goes back to the release before it. Keep writes the slots before
   the record, so a power cut between them still leaves a kept fix. A kept
   fix that a rollback brings back runs and commits like a release.

Each `core_fix` call writes its own row to the box's audit log, with the
action and the fix tag, whether the box accepted it or not.

A patch may change only `.go`, `.js`, `.mjs`, `.html`, `.css`, `.md`,
`.json`, `.yaml`, `.yml`, `.txt` and `.svg` files, so no cgo or assembly
source, script or binary. It also may not change CI, scripts, a `Makefile`,
Go or Node modules or toolchain lines, vendored code, `.gitattributes`,
`state-schema.json`, `go/internal/state/`, the launcher, `nativeupdate`,
`selfupdate`, `cmd/ftw/native_update.go`, the settings copy, the compiled
Energyplan workers, the bundled driver snapshot, the shared contract,
install files, the licenses or a symlink. A fix that changed stored data
could not fall back: a native box keeps no data snapshot ([ADR
0007](adr/0007-self-updating-binary.md)), so the box also refuses a build
whose state schema differs from the running release.

Fix trials need a native install whose launcher reads fix tags; the launcher
says so to Core in `FTW_NATIVE_FEATURES`. An older launcher would refuse the
slots and keep the box from starting, so Core refuses the trial until
`install.sh --refresh` replaces it. Docker and Home Assistant installs refuse
fix trials. Channels, update notices and the Home Assistant pin never offer a
fix tag: they read `srcfl/ftw`'s releases, and fix tags do not fit the
release grammar there. Each fix release names its base commit in
`ftw-fix.json`, so the source of every build is public.

## Host and old release details

FTW's Core update does not update the host operating system, kernel or Docker
engine. The operator handles host updates.

The old Docker workflows and receipts remain as historical and recovery
material, not a path for new releases. Their current definitions refuse
publication before checkout or registry writes; the Changesets version-PR job
still runs on pushes for new 0.x. Do not dispatch historical workflow revisions.
The native workflow cannot publish old Docker images or move old aliases.
New Core code refuses cross-line update requests, but that guard cannot change
an older installed binary. Do not use an old tag or script to
bypass the guided migration.

Release notes keep the old state-schema markers for the remaining Docker
line. The native package carries its own state-schema receipt; the launcher
checks it before staging and refuses automatic rollback across a schema
change. Source and tests in `go/internal/nativeupdate` define that behavior.
