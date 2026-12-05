---
"ftw": patch
---

Bundles sonnen 2.1.0 (srcfl/device-drivers#237), so FTW can control a
sonnenBatterie through its local API v2. Control needs
`capabilities.http.allow_write: true`; without it the driver only reads.
Each session switches the unit to manual mode with a confirmed PUT before any
setpoint. With no command for 60 s, the driver hands the unit back to its own
automatic mode, and it does the same in default mode and on shutdown. A
setpoint left by an earlier run is cleared at start. Discharge has so far
been tested only against a simulated unit.
