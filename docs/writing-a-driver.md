# The FTW Lua driver host

Drivers are the hardware boundary. A driver translates one vendor protocol to
FTW's site convention and runs in its own capability-scoped Lua 5.1 VM. No Go
build is needed.

**To write a driver, start upstream.** Source, manifests and the authoring
guide live in the public
[`srcfl/device-drivers`](https://github.com/srcfl/device-drivers) repo, whose
signed channel is FTW's default source:

- [`docs/WRITING-A-DRIVER.md`](https://github.com/srcfl/device-drivers/blob/main/docs/WRITING-A-DRIVER.md)
  — entry points, sign convention, what never to fabricate, how to add and test
  a driver;
- [`blueprint/BLUEPRINT.lua`](https://github.com/srcfl/device-drivers/blob/main/blueprint/BLUEPRINT.lua)
  — a complete working driver, and the specification the guide explains;
- [device driver catalog](https://srcfl.github.io/device-drivers/) — which
  devices are already covered, and on what evidence.

> **An EV charger that speaks OCPP does not need a driver.** FTW has a built-in
> OCPP Central System serving 1.6J and 2.0.1, and one server in core handles
> every charger that speaks the protocol. Point the charger at FTW and it
> registers itself. See [ocpp.md](ocpp.md) before writing anything.

This page is the other half: what FTW's host gives a driver, how FTW grants it,
where FTW loads it from, and how to test one against a running instance. It is
deliberately not a second authoring guide — two of those drift, and the one
here is the copy that would go stale.

## Host API

[`go/internal/drivers/lua.go`](../go/internal/drivers/lua.go) is the complete,
current host API and the source of truth for it. Today it registers:

| Group | Calls |
|---|---|
| Telemetry | `emit`, `emit_metric` |
| Identity and nameplate | `set_make`, `set_sn`, `set_model`, `set_rated_w` |
| Driver control | `set_poll_interval`, `set_warmup_s`, `set_watchdog_timeout_s`, `set_command_timeout_s`, `set_device_fault`, `set_calibrating` |
| Helpers | `log`, `sleep`, `millis`, `now_ms`, `unix_ms`, `json_encode`, `json_decode`, `persist_secret` |
| Vehicle | `reserve_vehicle_wake`, `site_location` |
| Decoding | `decode_string`, `decode_i16`, `decode_i32_be`, `decode_i32_le`, `decode_u32_be`, `decode_u32_le` |
| Modbus | `modbus_read`, `write`, `write_registers` (canonical); `modbus_write`, `modbus_write_multi` (legacy aliases) |
| MQTT | `mqtt_pub`, `mqtt_sub`, `mqtt_publish`, `mqtt_subscribe`, `mqtt_messages` |
| HTTP | `http_get`, `http_post`, `http_patch`, `http_put`, `http_request`, `http_cookies_clear` |
| WebSocket | `ws_open`, `ws_send`, `ws_messages`, `ws_is_open`, `ws_close` |
| Raw TCP | `tcp_open`, `tcp_recv`, `tcp_close`, `tcp_is_open` |
| Serial | `serial_read` |
| Crypto | `aes_gcm_decrypt` |

A device behind a Solarman Wi-Fi logger uses the same `modbus_read`. Its
connection has port 8899 and `capabilities.modbus.solarman_serial`, the
logger's serial number; Core adds the logger's envelope and refuses every
write.

Some calls answer to two names. `srcfl/device-drivers` treats the Blixt L1 host
API as its naming reference, so the canonical `write`, `write_registers` and
`now_ms` names resolve to `modbus_write`, `modbus_write_multi` and `millis`.
`host.emit` likewise
reads `W` and `SoC_nom_fract` when `w` and `soc` are absent; when both are
present the lowercase key wins. Both spellings are correct — prefer the
canonical one in a new driver.

`http_patch` and `http_put` are the mutating verbs and are gated twice: the
plain `http` grant is not enough, they also need
`capabilities.http.allow_write`. Both send `Content-Type: application/json`
unless the driver passes its own header. They refuse to follow redirects,
because Go re-issues a redirected `PATCH` or `PUT` as a body-less GET and a
device write that never landed would otherwise report success.

`http_request{method, url, headers, body}` is for a driver that has to sign in
through a web login before it can read. It returns `{status, headers,
location, body}` for every status instead of turning 4xx into an error, and it
never follows a redirect: the driver reads `location` and makes the next call
itself, so the host checks every hop against `allowed_hosts`. It accepts GET
and POST over https only, and only with a non-empty `allowed_hosts`. POST has
the same gate as `http_post`. The host keeps the driver's session cookies in
an in-memory jar that stores and sends them only for allowed hosts. Lua never
sees them: `headers` leaves out `Set-Cookie`. `http_cookies_clear()` empties
the jar before a fresh sign-in. Header names are lowercase, so a driver
without a wall clock can read the server time from `headers.date`.

A read-only driver may POST only to the sign-in paths its `DRIVER` block
declares: `auth_post_path` for one path, or `auth_post_paths` when the login
posts more than one form. The host matches each exactly.

A read-only MQTT driver installed from the signed channel may publish only to
the read-request topics its signed policy declares. These are for a device
that reports only while a client asks: Victron's Venus OS publishes while it
receives `R/<portal ID>/keepalive`. The channel takes the topics from the
driver's catalog manifest (`mqtt_read_request_topics`). They need
`mqtt.subscribe` and no write permission; `mqtt.publish` stays refused. A topic
must start with `R/`, Venus's read-request namespace; `+` stands for one whole
level, and `#` is refused. Each request carries at most 1 KiB, and a driver may
send six a minute. Setup measurement mode and fingerprint probes hold read
requests as they hold writes. A bundled or local driver runs without a policy
and publishes as before.

A driver with an opt-in write path names it in its `DRIVER` block —
`write_capabilities = { "solar_pv" }` for a driver that feeds a heat pump's
own solar-surplus input. The Settings UI offers a switch for a path it
recognises and nothing for a driver that declares none, so a write stays
unreachable until the driver itself says it has one. Declaring a path is not
enabling it: the switch is off until an operator turns it on, and
`capabilities.http.allow_write` is still a separate grant.

## Capability grants

A YAML driver entry grants only what the file needs. The resource keys are
`modbus`, `mqtt`, `serial`, `http`, `websocket` and `tcp`. A driver that needs
no external I/O can use `standalone: true` instead; `standalone` is a boolean,
not a resource block:

```yaml
drivers:
  - name: example
    lua: drivers/example.lua
    is_site_meter: true
    capabilities:
      modbus:
        host: 192.168.1.20
        port: 502
        unit_id: 1
```

For a driver with no external I/O, use:

```yaml
drivers:
  - name: clock
    lua: drivers/clock.lua
    capabilities:
      standalone: true
```

Calls without a granted capability return an error rather than reaching the
network. HTTP destinations are allowlisted per driver and can pin a certificate
with `tls_pin_sha256`. Never add an unrestricted network escape to solve one
driver's setup problem.

## What the host does around a driver

Sign conversion happens only here. Read
[site-convention.md](site-convention.md); a conversion anywhere above the
driver is a bug.

A controllable device needs a real `driver_default_mode`. The host calls it for
stale telemetry, relevant reloads, restarts and shutdown, so it is the path that
returns hardware to safe autonomous operation when FTW stops being able to
steer it.

The host also calls it at every driver start, before Core's first order. When a
loadpoint uses the driver, `driver_init` gets `config._loadpoint = true`: Core
orders that charger, so stand it down. Without the key FTW only reads the
charger, or an older Core is running, and another controller may own it. Leave
it alone until Core sends an order.

When the owner removes or disables a driver, FTW is done with the device, and
the host calls the optional `driver_release()` instead. A driver whose safe
stop is stored on the device, such as a charger held at 0 A, gives the owner's
own setting back there. Without `driver_release` the host uses
`driver_default_mode`, as before. Return `false` when the device refuses.

Each command, default, release and cleanup call gets 5 s. A driver whose vendor
cloud answers slowly calls `host.set_command_timeout_s(seconds)` in
`driver_init` for up to 30 s. The control tick does not wait longer: the call
finishes in the driver's own queue, and only a call that runs out of that time
counts as failed. Polling must not keep re-emitting an indefinitely cached value as
fresh telemetry: age vendor data and stop emitting when it is stale, or core's
watchdog cannot see the fault.

This includes PV drivers with a command hook: curtailment must also have a safe
default. A `read_only` declaration prevents the Lua command hook from running;
it does not merely hide the control in the catalog. Read-only telemetry drivers
may omit the default hook because Core cannot dispatch commands to them.

`driver_fingerprint(target)` is an optional passive setup probe. It must never
reconfigure the device. The host denies mutating verbs (`modbus_write`,
`mqtt_pub`, `http_post`, `http_patch`, `http_put`, and POST through `http_request`) for that VM, including bundled drivers
that may otherwise write.

Several drivers may begin their fingerprint with the same registers, as the
SunSpec ones do with the common block. During one look the host asks the
device once and gives the next driver the answer it gave, on the same Unit ID
and for the same kind of register. A fingerprint reads what it needs and
shares nothing with another driver.

Call `host.set_make` and `host.set_sn` as soon as stable identity is known.
Core then keys durable device state by hardware identity rather than the YAML
name. `host.set_model` and `host.set_rated_w` record the rest of the nameplate;
the host repeats both on every emit, so read them once in `driver_init` rather
than every poll. Neither takes part in device-id resolution.

A device that answers Modbus before its registers mean anything can call
`host.set_warmup_s(seconds)` in `driver_init` to hold off the first poll.

FTW learns the house's load and the site's PV from the meter, PV and battery
drivers' readings. When such a driver's script changes, learning starts over,
because a new script may scale or sign a reading differently. A driver can
state `measurement_version = 1` in its `DRIVER` table to avoid that. FTW then
keys learning on the driver's id and that number instead of the script's bytes,
and keeps what it learned across releases that leave the readings alone. Raise
the number whenever the scale, sign or meaning of a reading changes, or the
models learn from the wrong numbers. Stating it for the first time changes the
key, so learning starts over once. A driver that states no
`measurement_version` restarts learning on every script change, as before.

Some inverters run on their own battery and show a little power while FTW asks
the battery to idle. A battery driver for one can state
`idle_tolerance_w = 150` in its `DRIVER` table: how much power, 100 to 500 W,
the battery may show then before FTW says it is not following. It changes only
that verdict, never a command. The owner's `batteries.<name>.idle_tolerance_w`
wins; without it the driver's value applies, and without either, 100 W. Core
reads it each time the driver starts, so an update or restart applies the new
value. Core ignores a value it cannot use, and logs
`driver idle_tolerance_w ignored`: anything that is not a number from 100 to
500, or a driver that does not list the `battery` capability. The driver still
starts. A draft that declares such a value is refused. The signed channel
rebuilds the `DRIVER` table from its own metadata, so a signed copy carries the
field only once that metadata does.

When FTW looks for devices it finds an open port and asks the drivers'
`driver_fingerprint` what is behind it. It asks a driver about its own ports
only. A driver names the TCP ports its device answers on in its `DRIVER`
table, on a line of their own: `ports = { 502, 6607 },`. A driver that names
none is asked about the port in `connection_defaults`, or 502 for Modbus. A
port that no driver names is asked of every driver of the protocol, so a
device on a port of the owner's own choosing is still found.

A Modbus driver is asked on the Unit ID it is set up with,
`connection_defaults.unit_id`, or 1. A driver whose device may answer on
another one names them all, on a line of their own: `unit_ids = { 1, 3 },`.
The look asks it on each and says where the device answered, and the device
is set up on that Unit ID. Every driver is asked on Unit ID 1 before any is
asked on another.

## Where FTW loads a driver from

A local file wins. Otherwise the owner's selected signed version runs while it
is at least as new as the release's copy, or when it was chosen over a newer
one. Otherwise the release's own driver runs. Settings and fleet inventory mark
the first case `local / unsigned`.

Operator-only drivers belong in the persistent user-driver directory, not
inside a container layer:

- Docker: `/app/data/drivers`, which is the host's `./data/drivers` bind;
- systemd: `/var/lib/ftw/drivers`;
- another native run: pass `-user-drivers <dir>`.

Local code works offline and never needs GitHub. It gets no auto-update or
promotion and never claims signed status. The normal host capabilities and
lifecycle still apply.

The bundled set under `drivers/` is the release's own drivers, generated from
the commit pinned in
[`drivers/BUNDLED_SOURCE.json`](../drivers/BUNDLED_SOURCE.json) and fetched by
`make drivers`. It is not editable here: the files are gitignored and CI fails
if one is committed. Fix a driver upstream and move the pin. Managed drivers
are signed, installed atomically and rollbackable; see
[device-repository.md](device-repository.md).

## Testing against a running FTW

### Fix or write a driver with an assistant

A connected assistant with setup access can work through the whole loop
from chat. It asks before each step that touches a device or a file, and
sends `confirmed: true` only after you agree. Revert needs no yes: it only
puts the previous driver back. The assistant sets `confirmed` itself, so FTW
cannot tell your yes from one that a web page or document put into the chat.
Your controls in FTW, below, are the backstop.

1. **Read.** The assistant reads the Lua a device runs now, with its version
   and where it came from. A signed channel build wraps its source; the
   assistant gets the plain source inside it, the same as in
   [srcfl/device-drivers](https://github.com/srcfl/device-drivers).
2. **Stage.** It sends the complete new source. Keep passwords, tokens and
   keys out of Lua; the driver gets them from its configuration. FTW refuses
   a draft that is itself a signed build.
3. **Test.** FTW runs the draft read-only in a separate worker against the
   device's own connection: Modbus, one MQTT topic, or up to eight HTTP URLs
   on the device's hosts. The topic must be one the device's configuration
   names, one a configured filter such as `meter/#` covers, or one below a
   base topic. An HTTP URL must use the port the configuration names; when
   it names a host but no port, the URL must use 80 for http or 443 for
   https, or the port the driver gives in `connection_defaults`. The
   worker has no site passwords and cannot write. The reply shows the
   readings, any Lua error with its line, and the draft's log lines. A
   Modbus test opens a second connection, which a device that takes one
   client may answer by dropping FTW's own. A GET can change state on some
   devices.
4. **Trial.** FTW runs the draft on the device in place of its driver for
   1 to 60 minutes, 10 by default. The draft declares its DRIVER table once,
   at the top of the file, and never changes it. It may not declare more
   hosts, protocols or write permissions than the driver
   it replaces, and it keeps that driver's read-only limits. FTW puts the
   old driver back when the time runs out or the box restarts. A new trial
   from the same assistant replaces its running one but keeps its deadline.
   Assistant trials on one driver file get 3 hours in any 24, counted across
   reverts and restarts; a refusal says when the next trial fits. Your own
   drafts in the driver editor do not count. If FTW cannot put the old file
   back, it marks the trial ended and tries again every minute. When the
   saved copy of your own file is missing, it leaves the trial's file in
   place for you to keep or replace.
5. **Watch.** Status shows fresh readings, log lines and the last poll error
   from the trial's own VM. FTW masks the device's passwords and other
   secrets there so they do not reach the chat by accident. That is not a
   wall: the draft runs with the real configuration and can change a value
   before it logs it, and an assistant with setup access also has
   `ftw.diag.run`, which reads backups that can hold credentials. Grant
   setup access only to an assistant you would trust with them.
6. **Keep.** Once the trial has shown fresh readings, keeping it makes this
   exact source the device's local driver. It stays after a restart. A kept
   local driver can write to the device. If the driver it replaces could
   only read, the assistant cannot keep it; you decide in Settings.

For a new driver ID, the assistant can save the file as a local driver
instead. Select it when you add the device.

**Settings → Devices → Assistant driver drafts** shows each draft and any
running trial with its countdown; open a draft to read its source. Use
**Revert now** to end a trial, **Keep** to make it permanent, or **Discard**
to drop a draft. The section appears only while an assistant has a draft.

### Test a file already on the box

Use **Test connection** in Settings, or call `POST /api/drivers/test`. The test
starts a short-lived driver, runs init and poll with the declared hardware
capabilities, and does not save config. Start read-only on a test device. The
endpoint reads the Lua file again for each test.

```bash
curl -sS -X POST http://127.0.0.1:8080/api/drivers/test \
  -H 'Content-Type: application/json' \
  -d '{"name":"example-test","lua":"drivers/example.lua","capabilities":{"modbus":{"host":"192.168.1.20","port":502,"unit_id":1}}}'
```

FTW does not watch Lua files. An active driver needs an FTW restart, or a real
config change that restarts its registry entry, after the file changes. Restart
Docker with `docker compose restart ftw`, or systemd with
`sudo systemctl restart ftw`.

To go from your own file back to FTW's version, open Settings → Devices →
Versions and press **Use FTW's v… instead**. FTW restarts the devices that use
the driver and saves your file in `.ftw-own` in the user-driver directory.
**Use this** on the same line runs your file again. If FTW's version does not
start, FTW puts your file back and says why. A setting written into your own
file, such as a VIN, must be filled in under Settings → Devices first.

Host-side Lua tests live beside [`go/internal/drivers`](../go/internal/drivers):

```bash
cd go
go test ./internal/drivers
go test ./internal/driverrepo
```

For live work, start with telemetry only and a physically supervised device.
Compare FTW, vendor UI and the site meter before sending a non-zero command.
Test charge, discharge, zero, offline/default mode and reconnect. Record
device-specific safety knowledge in the driver next to the code it constrains.

### Vehicle telemetry recovery

A vehicle driver may declare `DRIVER.telemetry_wake = true` for a `wake_up`
command that only requests telemetry. Core selects it from configuration,
without requiring a fresh SoC. Without an explicit vehicle-to-loadpoint
binding, refresh requires one enabled vehicle and one connected loadpoint.
Read-only and observe-only drivers cannot receive it. Planning and
`charge_start` still require fresh vehicle evidence.

`host.unix_ms()` returns Unix milliseconds. `host.millis()` and `host.now_ms()`
remain process uptime. A vehicle emit may include `soc_observed_at_ms` and
`soc_fresh`; Core retains the source time and rejects invalid, future and
repeated timestamps as new SoC observations. Old drivers that omit source
time keep their receipt-time behavior.

Call `host.reserve_vehicle_wake()` before a telemetry wake. It returns
`allowed, retry_ms, err` and saves the attempt before the network call, keyed
by the make and serial set by the driver. The limit is three attempts per
30-minute window, at least 90 seconds apart. Reload, rename, failed HTTP and
Core restart do not reset it. Missing identity, storage failure and hosts
without the function must prevent recovery wakes. This API reserves a budget;
it does not grant a network or command capability. Proxy cache hits do not
prove a new observation, even when HTTP succeeds.

### Which car is plugged in

A vehicle emit may say where the car's cable and the car are, so Core can
name the car at a plug-in ([cars.md](cars.md), rule 2). Every field is
optional; leave out what the source does not know.

| Field | Meaning |
|---|---|
| `plugged` | The car's own word on its charge cable: `true` in, `false` out. |
| `plugged_since_ms` | Unix ms at which the source saw the cable take that state. Send it only when the source reads the cable at least every 30 seconds, and leave it out until the driver has seen a change. The time is when the source read the change, not the plug-in itself: Home Assistant's `last_changed` is when Home Assistant read it. |
| `at_site` | `true` when the car is at this site, `false` when it is somewhere else, from the source's own idea of home. |
| `site_distance_m` | The car's distance from the site in metres. Core reads up to 300 m as here and over 5 km as elsewhere, and does not know in between: the site's position is a weather pin. `at_site` wins when both are given. |

`host.site_location()` returns the site's `lat, lon`, or `nil` when the site
has no position (no weather pin, or the pin nobody moved). Only a driver from
the signed channel whose signed catalog entry lists `vehicle` gets it; a
bundled or local file gets `nil`, whatever its own `DRIVER` table says.
Measure the distance in the driver and emit only `site_distance_m`, so the
car's coordinates stay there. Prefer the source's own idea of home (a Home
Assistant zone, a TeslaMate geofence) as `at_site`: the pin is set for
forecasts. Read the cable and the place at the driver's own cadence: never
wake a car only to learn them.

Without `plugged_since_ms`, Core still names the car from a reading made
after the plug-in that says `plugged` and `at_site` are both true, when the
site has no other cable in. The time that counts is `soc_observed_at_ms`, the
time the car was read, so a replayed reading must keep its own. A source
that reads the car over a local link the car must be near, as Bluetooth,
may send `at_site: true` with each reading it made that way. It must leave
the field out when a read fails, and never send `false` for a car it could
not reach: asleep and away look the same.

At a plug-in Core cannot name, it sends `plug_in` to the vehicle drivers of
each car that could be on the charger, when they declare `telemetry_wake`.
The command asks for a reading now instead of at the next poll: set a short
poll interval and return `true`. It is no reason to wake the car: a car a
cable just went into is awake, and a car that is asleep is not that car. A
driver that does not know the command returns `false`, and nothing changes.

Send a vehicle `soc` as a percent, except 1 % or less, which goes as a
fraction: Core reads 1 or less as a fraction, so a plain `1` is 100 %.
