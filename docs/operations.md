# Operations

New sites run new 0.x under systemd, or the same release package in Docker.
2.x and 3.x receive no further updates. Switch using
[Install and update FTW](native-beta.md); it covers every old and new layout.
A new setup is available now; guided migration of old data is not ready.
The control loop is local; Energyplan ships with Core and Core falls back
safely when it is unavailable.

## Install

[Install and update FTW](native-beta.md) is the full guide and explains how
to choose a published new 0.x beta. Use the installer from the same tag you
install, on a fresh 64-bit Raspberry Pi OS, Debian or Ubuntu host.

Follow the complete [native install block](native-beta.md#install). It stops
on errors and uses a temporary download. Do not run it on the old SD card.

Do not use GitHub `releases/latest`; it stays on 2.x for old boxes.
`--fresh-host` confirms that no FTW site exists, including a stopped Docker
site in a custom directory, and the installer refuses a site it recognises.
It checks the package's SHA-256, creates the
[native layout](#native-deployment) and starts `ftw.service`. Open
`http://<host>:8080/setup` on the LAN, then check health and live device
readings. If the install stops partway, inspect `journalctl -u ftw`, then
rerun with `--resume --tag` and the same tag. It keeps any data already saved.

Docker runs the same release package; see [Docker](native-beta.md#docker).

Existing Docker, Home Assistant and older native sites can switch with a
separate new setup; preserve old data and follow the one-Core checks in the
guide. No native 0.x package for macOS has shipped; the old macOS Docker
installer is retired.

## Everyday commands

Native (see [native-beta.md](native-beta.md#everyday-commands)):

```bash
ftw status                                  # version, releases, last update, disk, health
ftw update [--channel beta|stable] [--retry]
ftw rollback                                # previous release, same data
ftw backup --output-dir /media/usb/ftw      # verified full backup, copied off the disk
ftw support [--output FILE]                 # redacted support file
ftw claim [reset]                           # a new box's claim code; reset starts over
sudo systemctl restart ftw
journalctl -u ftw -n 200 --no-pager         # logs; -f follows
```

Docker 0.x, in `~/ftw-local`: `docker compose ps`,
`docker compose logs --tail 200` and `docker compose exec ftw ftw status`.
It runs the same launcher; update and go back with
`docker compose run --rm --entrypoint ftw ftw update` and `… ftw rollback`,
in a container of their own because Core's restart ends `exec` sessions.

Older Docker installs (1.x–3.x), in `~/ftw` or `/opt/ftw` on the old
Raspberry Pi image: `docker compose ps`,
`docker compose logs -f ftw ftw-updater` and `docker compose restart ftw`.
They keep their Update Center. Do not use it, the retired paired-upgrade
procedure or a moving Docker alias to cross release lines.

The host operating system is maintained separately; see
[self-update.md](self-update.md).

## Persistent state

The data directory is `/var/lib/ftw` on a native install,
`~/ftw-local/data` in Docker 0.x and `data/` in an older Docker install. It
holds:

- `config.yaml` — operator configuration;
- `state.db` plus SQLite WAL files — settings, state and learned models;
- `history.db` — history in SQLite (10 s for 90 days, 1 h for 5 years) and the
  energy ledger;
- `history.journal` — the newest history, at most 15 minutes of it, until
  history.db has it; never delete or copy one of the two without the other;
- `cache.db` — prices and forecasts; past prices cost the savings history
  and come back only from a full backup;
- `forecast-archive.db` — issued forecasts and quarter-hour measurements
  kept for later analysis, at most 1 GiB; Core moves a damaged file aside
  and starts an empty one;
- key files such as `nova.key` — the box's identity; keep them with the data;
- `drivers/` — custom and managed drivers;
- `backups/` — full backups, unless `state.backup_dir` points elsewhere.

A box that ran an older version may still have a `cold/` directory with
Parquet files. Core does not read them. Release v0.198 was the last one that
could import them; a full backup still carries them. If the dashboard says
that older device charts are missing, see
[Finish an old history import](backup-and-restore.md#finish-an-old-history-import).

Do not store mutable state inside a container. In Docker the data directory
must be writable by uid 100/gid 101. A native install runs as the `ftw` user.

Make a verified full backup with `ftw backup --output-dir <another disk>`.
It captures the persistent data, verifies file hashes and SQLite, and
records the installed component versions. In Docker 0.x, back up the data
directory while FTW is stopped. See
[backup-and-restore.md](backup-and-restore.md).

A native update takes no local rollback point: `ftw rollback` returns to the
previous release with the current data. Older Docker installs keep bounded
pre-update rollback points of the settings database and configuration. They
remain on the same disk and cannot recover a failed SD card.

Core exposes a read-only storage check at
`GET /api/storage/inventory`. It reports allocated, live and free SQLite pages
for `state.db` and `cache.db`, and for `forecast-archive.db` once Core has
opened it, their WAL/SHM sizes, and free space on the volume that contains
the data directory. It does not expose paths, scan a storage
engine's internal files, change retention, checkpoint WAL, run `VACUUM`, or
delete data. `GET /api/backups` lists full backups, their sizes and where
Core's own schedule stands.

## Configuration

[`config.example.yaml`](../config.example.yaml) and
[`go/internal/config`](../go/internal/config) define the current schema.
Edits are validated before application. A rejected hot reload leaves the
previous live configuration intact.

Driver set and most control values reload live. Listener addresses, state
paths and some integration transports are startup bindings; restart after
changing them. When unsure, inspect the restart classification in
[`go/internal/config/restart_required.go`](../go/internal/config/restart_required.go).

## LAN and API access

FTW accepts state-changing requests without credentials only when they are
addressed through a local name or address: loopback, private/link-local IP,
`.local`, `.localhost`, or `.home.arpa`. The setup
wizard follows the same rule, and the actual client address must also be local.
Browser writes must also be same-origin; FTW checks `Origin`, `Host`, and
`Sec-Fetch-Site` and does not advertise CORS.
The box refuses to be framed: every response includes
`Content-Security-Policy: frame-ancestors 'none'` and `X-Frame-Options: DENY`.
Local non-browser clients such as `curl` and Home Assistant may omit browser
fetch headers, but JSON bodies must use `Content-Type: application/json`.
Active reads that start discovery, begin an authorization flow, or force an
external update check pass through the same boundary. So do reads of config,
logs, support dump and report, driver source and identity, integration
status, notification history and rules, system and storage info, local
repository and snapshot paths, research dump, the app-link device list, driver
health, EV charger detail, planner diagnose, time series, and the fleet-ping
payload. Live dashboard reads such as status, energy, prices, plan,
loadpoints and history stay open, even if someone publishes the port. Still do
not publish the box directly to the internet.

Mutation requests addressed through any other hostname or a public IP fail
closed. To expose that API intentionally, generate a random token of at least
32 characters and give it to Core as the environment variable `FTW_API_TOKEN`:

- Native: run `sudo systemctl edit ftw`, add
  `Environment=FTW_API_TOKEN=<secret>` under `[Service]`, then
  `sudo systemctl restart ftw`. The drop-in stays when `install.sh --refresh`
  replaces the unit. Local users can read it; on a shared machine use
  `EnvironmentFile=` with a root-only file instead.
- Docker 0.x: add the entry below to a `compose.override.yaml` beside
  `compose.yaml`, keep the value in `.env` with mode `0600`, and run
  `docker compose up -d`.
- Older Docker installs already pass it from the project `.env`; run
  `docker compose up -d ftw` after setting it.

```yaml
services:
  ftw:
    environment:
      FTW_API_TOKEN: ${FTW_API_TOKEN}
```

Send the token as a Bearer credential:

```bash
curl -X POST -H "Authorization: Bearer <same-random-secret>" \
  https://ftw.example.net/api/restart
```

On the Home Assistant app the same call shuts Core down and re-execs the
binary in-process. Supervisor does not restart a stopped app unless Watchdog
is on, so exiting would leave the app stopped.

The same Bearer is accepted on the LAN when `api.lan_auth` is on. `FTW_API_TOKEN`
and the house password are independent secrets: the token is not hashed as a
password guess, and a mismatch does not lock Settings.

The built-in browser UI does not store API tokens. For a public/FQDN browser
deployment, put FTW behind an operator-managed HTTPS reverse proxy with login
or session authentication and have that trusted proxy inject the Bearer header
upstream.

Recovery cannot be disabled by a bad token: connect through `localhost`, the
host's private IP, or its `.local` name, correct/remove `FTW_API_TOKEN`, and
restart Core. Tokens shorter than 32 characters are ignored and remote
mutations remain locked.

`FTW_API_TOKEN` is an operator-managed mechanism, not the credential for
remote access; remote access is the FTW app. See
[architecture.md](architecture.md#remote-access-boundary).

A reverse proxy on the box itself must send a forwarding header, such as
`X-Forwarded-For`, `Forwarded` or `Via`. Core takes a loopback request with
a loopback `Host` (`localhost`, `127.0.0.1` or `[::1]`) and no such header
for the box itself, which needs no sign-in. A
`.local` or `.home.arpa` name is the home network's name for the box, not
the box itself. With the header, Core judges the request as one
from the home network: it signs in where the box asks, with the house
password or, on a box with an owner and none, the claim code. nginx sends none unless
told to: add `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`.

### House password

The house password (`api.lan_auth`) keeps other devices on the home network
out of Settings and stops them letting an assistant in. Live status stays
readable without it; a viewer caller is minted for those reads.

- **A new box** asks for it on the setup wizard's last step and on the
  assistant setup path. The Home Assistant app asks for none: Home
  Assistant signs its users in. A script that posts first-run settings
  without `house_password` leaves the lock off.
- **A running box without one** asks for it where it is needed: Settings →
  System → House password, or Settings → Access, right above the
  assistant's code. Any browser that reaches the box may set the first
  one. While the lock is off that browser is already an owner, so setting
  it grants nothing new; it closes the door behind it. Choosing it signs
  that browser in. `POST /api/config` cannot flip the flag.
- **Any password** is accepted, however short. The page warns below 8
  characters; the choice is the owner's.
- **When it is on**, protected LAN routes need the password, a browser
  session, or `FTW_API_TOKEN`. Scripts send `Authorization: Bearer
  <house-password>` or `Authorization: Bearer <FTW_API_TOKEN>`. The browser
  sign-in sets an `HttpOnly` session cookie (`ftw_lan`, 30 days). Five
  wrong passwords lock every sign-in for 30 seconds; retrying the API
  token never counts. From another device, changing or turning off the
  password needs it.
- **The box itself** (`127.0.0.1` / `::1`) needs no password for settings,
  so `ftw` commands keep working and `ftw password reset` can turn it off.
  A browser on the box signs in like any other before it lets an
  assistant in. Drivers cannot reach the API at all; anything else that
  runs on the box can already change every setting.

**Forgot it**, or someone else set it first: turn it off on the box, then
choose a new one on the box's page.

```bash
ftw password reset
```

The `ftw` command moves with `install.sh --refresh`, not with `ftw update`.
If it answers `unknown command password`, run the same step with Core's own
binary for the release `ftw status` names:

```bash
/opt/ftw/releases/v0.X.Y/ftw password reset
```

On Docker, run the box's own binary in its container:

```bash
docker compose exec ftw /app/ftw password reset
```

Either signs every browser out. Without shell access to the box, the
password cannot be reset.

### Saving all settings from a script

`POST /api/config` replaces every setting, so it must name the revision it
was built on. Read `GET /api/config`, change what you need, and send the
answer's `ETag` back as `If-Match`. Without the header the box answers
`428` and saves nothing; with an older revision it answers `409`, because
something else saved in between. There is no wildcard.

### Claim code

A new box waits for its owner on FTW Cloud while it has no house password
and no agent, phone or watch, and its claim link is on (see
[agents.md](agents.md#a-new-boxs-claim)). Its owner asks their assistant to
set up FTW and types the box's claim code when it asks. A box from the FTW
image has the code on its card; `install.sh` prints it. On the box:

```bash
ftw claim            # the code, and whether the box waits for its owner
ftw claim reset      # remove every assistant and make a new code
ftw claim --json     # either one as one JSON object, for a script
```

`ftw claim reset` is for a box that someone else claimed first, or a box
passed on. It ends every assistant's access, ends the hour-long locks after
wrong codes and always makes a new code. The code on the card or label
then no longer works; `ftw claim` and the box's page say so. A box with a
house password or a paired phone stays owned and takes no claim. Settings →
Access does the same reset, and its switch turns the claim link off and on.

Keep the code once the box has an owner. On the home network, without a
house password, it proves the box is yours. One rule holds: any request
from another device that changes who has access needs the code; the box
itself and an owner's phone do not. So the page asks for it before a reset,
before it turns the claim link on or takes a first house password, before
any pairing code (a guest's too), before it changes or removes a phone,
before it turns FTW Cloud on or off or the app link off, before it removes
an assistant, declines its request or cancels an invitation, and before it
lists, makes, hands out or deletes a backup. `ftw backup` on the box needs
no code. After five wrong codes from one device that device waits 30
seconds; other devices, and the house password's sign-in, do not. Lost it?
Run `ftw claim` on the box, which always shows it. A
backup leaves the code out. A box restored from one takes the label's code
again if it still used it, or else makes a new one; `ftw claim` shows which. `install.sh` stores its answer to "Set up
with your assistant?" in `/var/lib/ftw/claim-link`; the switch overrides it.
On Docker, run `docker compose exec ftw /app/ftw claim`, and `ftw backup`
the same way. Without host networking, `ftw` on the host reaches Core
through Docker's bridge, so Core does not take it for the box itself; the
command says to run it inside the container.

An owner pairing code comes from the box itself, from a browser signed in
with the house password, or, on a box with no house password, from any
device on the home network (29 August 2026). Once such a box has an owner,
that device signs in with the claim code first, for an owner's code, a
guest's code, a role change or a removal alike. The first pairing on a box with no
owner phone is an owner whatever the code said, so a guest who removed the
owner's phone could otherwise take the box with a guest's code.

The FTW app and Home Assistant MQTT are unchanged.

### "remote access to protected API routes is disabled"

The full message is `remote access to protected API routes is disabled;
configure FTW_API_TOKEN or use a local address`. The dashboard still loads —
the message appears when a protected request (saving settings, a scan) is
refused. It means the request failed the locality rules
above, and "local" is judged on the request, not on which network the
browser sits on:

1. **The address in the browser's address bar** must be a private or
   loopback IP, `localhost`, or a `.local`/`.localhost`/`.home.arpa` name.
2. **The address the connection arrives from** must be loopback, private, or
   link-local.

Being on the same LAN as the box satisfies neither by itself. The common
ways to trip the boundary from the couch next to the Pi:

- **A plain hostname without a dot** — `http://myhost:8080`. Since v2.2.1
  a no-dot name is deliberately not local (a DNS-rebinding guard), so an
  address that worked before an update stops working. Use the `.local`
  name or the IP instead.
- **A router-issued name with a dot in it** — `pi.lan`, `ftw.fritz.box`,
  `box.home`. Only the suffixes listed above count as local names.
- **Tailscale** — both `100.x.y.z` addresses (CGNAT space) and `*.ts.net`
  names count as remote.
- **IPv6** — when the name resolves to a global IPv6 address, the browser
  connects from a global address and fails the second rule, even with a
  `.local` name in the address bar.
- **A reverse proxy or Home Assistant ingress reached through a public
  URL** — the request arrives carrying the public hostname.

The reliable fix for a browser is to open the UI through the box's private
IPv4 address, for example `http://192.168.1.123:8080`. Setting
`FTW_API_TOKEN` does not change what the built-in UI sends — the token is
only for API clients that attach the `Authorization: Bearer` header, as
described above — and a `?token=...` query parameter in the URL does
nothing.

## Logs and health

`curl -fsS http://localhost:8080/api/health` answers on every install; the
commands above show logs. Warnings about stale site-meter telemetry are
safety actions, not cosmetic noise. Dispatch remains idle until fresh data
returns.

## Troubleshooting

### Driver offline or tick count stopped

Check the driver-specific error and transport connectivity. Core should already
have marked it offline and sent its default mode. Restart only after capturing
the useful log context. If telemetry resumes, watchdog recovery is automatic.

### Batteries do not follow the plan

Check, in order:

1. site-meter freshness and sign;
2. selected mode and current plan freshness;
3. asset SoC/capability;
4. fuse/per-phase saturation;
5. driver health and command errors;
6. optimizer status and fallback messages.

A safety clamp or fallback should be visible in status/logs. Do not raise a
limit until the physical installation and configuration agree.

### Optimizer unavailable

Inspect Core logs and `/api/components` for the Energyplan worker status.
Core uses its Go fallback when needed; recovery needs no data reset.

### MQTT device missing

Verify the broker address from the same network namespace as core, then inspect
broker and driver logs. Device credentials and topic mappings belong to the
driver configuration.

### A device `.local` name does not resolve

With `allow_unverified_local` enabled, FTW resolves `.local` device names
itself because a `CGO_ENABLED=0` Go binary never consults NSS. Without the
option, FTW leaves the name to Go's system DNS path. FTW's own lookup has two
backends, and the log line for a successful lookup says which:

```
resolved host over mDNS host=zap.local addr=192.168.1.42 via=avahi
```

**`via=avahi`** — the host's `avahi-daemon` answered over its socket. This is
preferred when available because avahi already holds a record cache. When NSS
and the socket mount are configured, `getent hosts zap.local` asks the same
daemon, though cache timing can still differ.

**`via=multicast`** — FTW queried the LAN directly. This is what happens when
the avahi socket is absent, and it needs no host software at all.

Failures log `mDNS resolution failed`, and the message names both backends when
both were tried.

Either way multicast has to reach the LAN. A native install is on the host
network, and `deploy/docker/compose.yaml` uses `network_mode: host`. In a
bridged container multicast does not reach the LAN, so configure devices by IP
there. The direct path sends on every active, non-loopback multicast
interface. It supports IPv4 and IPv6; a link-local IPv6 answer is used only
with its interface zone, and an unscoped link-local answer is discarded.

mDNS has no built-in authentication. Treat a `.local` name as a LAN trust
boundary, reserve names used by control drivers, and use TLS certificate pins
where the driver supports them. Network allowlists still check the configured
host name and port before resolution; they do not prove that an mDNS responder
is the intended device.

That risk is not unique to names, which is why the opt-in below gates the
resolver rather than the connection. A raw IP address is no more an identity on
a LAN than a name is — it can be claimed by ARP, and DHCP can hand it to a
different device with no attacker involved at all. The durable check is the
identity a device reports once connected: make and serial, or its MAC.

So by default FTW does not use *its own* mDNS answer for a `.local` name: the
name goes to the system resolver, and on platforms that answer `.local`
themselves — Home Assistant does, through Supervisor's DNS service — it simply
works. Opt in per driver to let FTW
resolve the name itself, over Avahi or the LAN:

```yaml
capabilities:
  allow_unverified_local: true
  modbus:
    host: inverter.local
    port: 502
```

The box's own page turns this on for you. A device you give a `.local` name,
in the guide or under Settings → Devices, is saved with it, and so is one a
scan found by its name; the page says that FTW finds the device by name. A
device given by its address is saved without it. The page never turns it
off, so a driver you set it for by hand keeps it. A file you write yourself,
and a device an assistant adds, still need the line.

For the Home Assistant bridge, set `homeassistant.allow_unverified_local: true`
instead. It applies to every transport — HTTP, WebSocket, MQTT, Modbus and raw
TCP — and is per driver, so a name allowlist never becomes a server identity for
another driver. Literal IP addresses and ordinary DNS names are untouched.

Without it, a `.local` dial is not refused; it is handed to the system resolver,
and the log records why FTW's own answer was not used. That matters on a host
where nothing else resolves `.local` — a native or Docker install whose
`resolv.conf` points at the router — because there the name will simply not
resolve until you opt in.

HTTP and WebSocket requests to `.local` hosts always bypass configured proxies,
so credentials and control payloads stay on the LAN path. Ordinary DNS names
still use the configured proxy. A TLS pin does not bypass the mDNS gate yet.

#### Letting FTW use avahi

A native install uses `/run/avahi-daemon/socket` when the host runs
`avahi-daemon`. In Docker, host networking shares ports, not Unix sockets, so
avahi has to be bind-mounted in. Add this line to `compose.yaml`:

```yaml
    volumes:
      - /run/avahi-daemon:/run/avahi-daemon:ro
```

Mount the *directory*, not the socket file inside it. If the host path is
missing Docker creates it, and an empty directory is harmless — whereas a
directory created where the socket belongs stops `avahi-daemon` from ever
starting. Restarting avahi detaches the mount, so restart FTW after you do.

This is an optimisation, not a requirement: device connectivity is unchanged
without it.

Under the Home Assistant add-on none of this applies: Supervisor mounts only a
fixed set of named paths, so the socket cannot be provided and FTW always
queries the LAN directly. The add-on runs with `host_network: true`, which is
what makes that work.

### Configuration rejected

Read the validation error, compare with
[`config.example.yaml`](../config.example.yaml), fix the file and
save again. Do not delete `state.db` to resolve a YAML error.

### Port already in use

```bash
sudo ss -ltnp | grep ':8080'
```

Stop the conflicting service or change the configured API port, then restart.

## Native deployment

The installer creates:

```text
/opt/ftw/ftw-launcher             starts the current release slot
/opt/ftw/slots.json               current and previous release, trial state
/opt/ftw/releases/<tag>/          Core, ftw-backup, web, bundled drivers, Energyplan
/var/lib/ftw/                     config.yaml, state.db, history.db, drivers/, backups/
/etc/systemd/system/ftw.service   deploy/ftw-native.service, alias forty-two-watts.service
/usr/local/bin/ftw                operator command
```

[`deploy/ftw-native.service`](../deploy/ftw-native.service) runs the launcher
as the `ftw` user. `ftw update` changes only the release slots; the launcher,
the `ftw` command and the unit move with `install.sh --refresh`
([native-beta.md](native-beta.md#launcher-and-command-updates)).

## Release recovery

No 0.x stable has shipped; run a beta only on an agreed test site. A beta and
its promoted stable build identify the same commit.

- Native: `ftw rollback` returns to the previous release when it reads the
  same data. If Core does not start and `ftw` cannot reach it, roll back
  offline:

  ```bash
  sudo -u ftw /opt/ftw/ftw-launcher -root /opt/ftw rollback
  sudo systemctl restart ftw
  ```

- A whole balena fleet: see
  [Take a balena fleet back](self-update.md#take-a-balena-fleet-back).
- Docker 0.x: `docker compose run --rm --entrypoint ftw ftw rollback`. If
  Core does not start, roll back offline and let Docker start it again:

  ```bash
  docker compose run --rm --entrypoint /app/ftw-launcher ftw -root /opt/ftw rollback
  docker compose restart ftw
  ```

  A lower `FTW_VERSION` in `.env` does not go back.
- Across a state-schema change, restore a full backup made before the update;
  see [backup-and-restore.md](backup-and-restore.md).
- Older Docker installs (1.x–3.x) roll back within their own line through
  their Update Center. Never use it to reach 0.x.
