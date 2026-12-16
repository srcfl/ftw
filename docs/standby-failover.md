# Passive Standby Failover

A secondary FTW box on the same LAN can run in **passive standby** as a
lightweight backup ("limp-home" reserve) in case the primary FTW box goes
offline due to hardware failure, SD-card corruption, or network loss.

## Design principles

- **Own cryptographic identity:** Each standby box keeps its own `cloud.key`,
  `nova.key`, and `applink.json`. Do **not** clone private keys between boxes
  (which conflicts with hardware-bound `gatewayidentity` and FTW Cloud tunnels).
- **Fail-closed on boot:** When `standby.enabled: true`, the box boots in
  `standby` state with `ActuationHeld` active. It reads telemetry and stays
  reachable over HTTP/app, but blocks all device writes, EV commands, and
  autonomous-default dispatches so it never clashes with the active primary.
- **Driver-aware primary health probe:** The standby box polls the primary's
  `GET /api/health` endpoint on `poll_interval_s`. A primary that returns HTTP
  200 with `drivers_ok == 0` and at least one offline or faulted driver is
  treated as unhealthy (it can no longer control the site). A partially
  degraded primary with `drivers_ok > 0` still counts as healthy so a single
  secondary cloud driver outage does not cause a takeover.
- **Self-fencing:** Before transitioning to `ready` or `active`, the standby
  box verifies that it can reach at least one of its own configured drivers
  (`own_healthy: true`). If the standby box itself lost LAN/Wi-Fi connectivity,
  takeover is blocked (`takeover_blocked_reason: "standby_devices_offline"`).
  A box with no drivers, or whose drivers have not delivered a first reading
  since boot, is blocked the same way.
- **Safe default (`manual`) vs unattended (`auto`) takeover:**
  - `takeover_mode: "manual"` (default): After `failover_after_s` of primary
    outage, the standby enters `state: "ready"` while keeping `ActuationHeld`
    active until an operator confirms via `POST /api/standby/takeover` (and can
    step down anytime with `POST /api/standby/release`).
  - `takeover_mode: "auto"` (opt-in): Releases `ActuationHeld` automatically
    after `failover_after_s` when `own_healthy` is true.
  - In **both** modes, once the primary answers healthy again continuously for
    `recover_after_s`, the standby automatically returns to passive `standby`.
- **Peer loop guard:** A peer reporting `"standby": {"state": "standby"}` or
  `"ready"` on `/api/health` is not treated as an authoritative primary.

## Split-brain and LAN partition warning

Because the probe runs over the local network without an external third-party
witness, **`takeover_mode: "auto"` cannot distinguish a dead primary from a
LAN partition** where the primary is still connected to the inverter/charger
while the standby cannot reach the primary.

When the primary comes back after a takeover, **both boxes can actuate for a
short while**, in both modes: the standby steps down only once the primary has
answered healthy for `recover_after_s`, and it looks every `poll_interval_s`.
With the defaults that is up to about 45 s. `POST /api/standby/release` ends it
at once.

- Keep the default `takeover_mode: "manual"` if you want zero risk of
  split-brain actuation during LAN glitches.
- If you opt into `takeover_mode: "auto"`, connect both boxes via wired
  Ethernet on the same switch to minimize partition risk.
- A future out-of-band witness (for example, querying FTW Cloud for the
  primary's live tunnel heartbeat) can further harden unattended `auto`
  failover without extra local hardware.

## Configuration

Add a `standby:` block to the backup box's `config.yaml`:

```yaml
standby:
  enabled: true
  primary_url: "http://ftw-primary.local:8080"
  takeover_mode: "manual" # default: "manual"; opt-in: "auto"
  poll_interval_s: 15     # default: 15 (range 5..300)
  failover_after_s: 180   # default: 180 (range 30..3600)
  recover_after_s: 30     # default: 30 (range 5..600)
  probe_timeout_s: 5      # default: 5 (range 1..30)
```

For a stripped-down reserve running for hours or a few days, the standby box
only needs the essential local drivers (site meter / battery inverter, fuse
limits, essential heating or EV loadpoint) and does not need to copy
`history.db` or `forecast-archive.db`. If running from a USB stick on a spare
Raspberry Pi, keep static config and custom drivers on the stick and mount
runtime SQLite state (`state.db`, `cache.db`) on `tmpfs` or local ext4 storage
to avoid flash wear and FAT32 locking issues.

## Observability and manual control

When standby mode is enabled, `GET /api/health` includes a `standby` object:

```json
{
  "status": "ok",
  "standby": {
    "enabled": true,
    "state": "standby",
    "takeover_mode": "manual",
    "actuation_held": true,
    "primary_url": "http://ftw-primary.local:8080",
    "primary_healthy": true,
    "own_healthy": true,
    "last_probe_at_ms": 1797247200000,
    "last_primary_seen_ms": 1797247200000,
    "state_changed_at_ms": 1797240000000,
    "failover_count": 0,
    "failover_after_s": 180,
    "recover_after_s": 30
  }
}
```

Manual confirmation endpoints (require `Configure` auth):

- `POST /api/standby/takeover` — confirm takeover when the primary is unhealthy
  and `own_healthy` is true. Refused with 409 until the primary has been probed
  once after boot.
- `POST /api/standby/release` — immediately return to passive `standby`. In
  `auto` mode the box takes over again after `failover_after_s` if the primary
  is still down.

When `standby.enabled` is false or omitted, `/api/health` is unchanged.
