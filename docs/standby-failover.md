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
- **Automatic failover and recovery:** The standby box polls the primary's
  `GET /api/health` endpoint on `poll_interval_s`. If the primary is
  continuously unreachable for `failover_after_s`, the standby box releases its
  actuation hold (`state: "active"`) and takes over control. Once the primary
  answers healthy again continuously for `recover_after_s`, the standby box
  returns to passive standby (`state: "standby"`).
- **Peer loop guard:** A peer that reports `"standby": {"state": "standby"}` on
  `/api/health` is not treated as an authoritative primary.

## Configuration

Add a `standby:` block to the backup box's `config.yaml`:

```yaml
standby:
  enabled: true
  primary_url: "http://ftw-primary.local:8080"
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

## Observability

When standby mode is enabled, `GET /api/health` includes a `standby` object:

```json
{
  "status": "ok",
  "standby": {
    "enabled": true,
    "state": "standby",
    "actuation_held": true,
    "primary_url": "http://ftw-primary.local:8080",
    "primary_healthy": true,
    "last_probe_at_ms": 1797247200000,
    "last_primary_seen_ms": 1797247200000,
    "state_changed_at_ms": 1797240000000,
    "failover_count": 0,
    "failover_after_s": 180,
    "recover_after_s": 30
  }
}
```

When `standby.enabled` is false or omitted, `/api/health` is unchanged.
