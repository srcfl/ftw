# A standby box

A second FTW box on the same network can stand by for the first. While the
primary runs, the standby reads its own copy of the devices and writes to
none of them. If the primary dies, the owner moves control of the home to the
standby, and the fuse, the battery and the limits are guarded again within
minutes instead of after a repair. To replace a dead box for good, restore
its latest [full backup](backup-and-restore.md) onto the spare; a standby
does not copy state, history or keys.

Nothing here has been tested on hardware.

## Set it up

1. Install FTW on the spare and claim it on FTW Cloud like any box. It keeps
   its own identity; never copy `cloud.key`, `nova.key` or `applink.json`
   from the primary.
2. Add the same meter and battery drivers as on the primary, through setup.
   Leave chargers on OCPP out (see Limits).
3. Set one key, through the setup draft (`setup.edit`, then `setup.commit`
   after the owner's yes) or in `config.yaml`, and restart:

   ```yaml
   site:
     standby_for: http://192.168.1.40:8080   # the primary box
   ```

   The key is read at start, so a box becomes a standby, or stops being one,
   only by restarting. It starts held.

## What a standby does

- **It holds.** No device write at all: no setpoint, no default on start or
  on a stale driver, no charger stand-down, no phase change, no host write
  from a driver. The dispatch gate reads `standby_passive`. Every start
  holds again, even after it was active.
- **It watches the primary.** Every 15 s it reads `GET <primary>/api/health`
  (5 s timeout). The primary counts as down when it does not answer, answers
  `starting`, reads none of its devices (`drivers_ok` 0), or is itself a
  standby that holds. Two standbys never count each other as a primary.
- **It shows its state** in a `standby` block on its own `/api/health`:
  `state` is `standby`, `ready` (the primary has been down for 3 minutes;
  still held) or `active`; `reason` and `primary_seen_ago_s` say why.

## Take over

Taking over is manual. A primary that cannot be reached may still be
controlling the home, for example behind a broken switch, so the standby
never takes over by itself.

- **Through the owner's assistant:** the FTW Cloud tool `standby_set`, with
  the setup grant ("Set up and configure"). The assistant tells the owner
  that the standby will control the devices and asks; it takes over only
  after the owner's yes in the chat. Holding again needs no yes.
- **From a phone:** the op `standby.set {active}` under `ftw.dispatch.write`.
  No app sends it yet.
- **On the box's network:** `POST /api/standby {"active": true}`.

The standby refuses, naming the reason:

| `reason` | Means | Do |
|---|---|---|
| `standby_not_configured` | `site.standby_for` is not set | set it and restart |
| `primary_healthy` | the primary answers and reads its devices | find out why it looks dead to the owner |
| `primary_unknown` | not yet checked, or down for under 3 minutes | wait and ask again |
| `standby_devices_offline` | no driver has read since start, or the site meter is stale | fix the standby's connections first |

An active standby is an ordinary box: Core validates every command, and a
stale site meter stops dispatch as on any box.

## When the primary returns

On the primary's first healthy answer the standby holds again by itself. For
at most one poll (15 s) both boxes may write. Taking over again is manual,
so the two cannot flap. To keep the old primary from returning, unplug it or
stop it before taking over.

## Limits

- **Chargers on OCPP** connect to one central system, the primary. They stay
  with it; a standby does not control them.
- **Modbus gateways that take one client.** Some inverters and meters serve
  only one Modbus TCP connection. A standby polling them can starve the
  primary, whose site meter then goes stale and stops dispatch. Check each
  device with both boxes running before relying on it.
- **Drivers that write while starting.** A driver whose `driver_init` writes
  to the device is refused while the standby holds. Check after a takeover
  that its readings and control work, and restart the driver if not.
- The standby's state, plans and history start empty; it learns as any new
  box does.
