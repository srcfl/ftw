---
"ftw": patch
---

Settings → FTW app → Statistics no longer mentions a relay for the daily fleet report. No release ever used one: the report goes straight to FTW Cloud, which sees the box's address while the request is open and does not save it. What the box sends and where has not changed. `GET /api/fleet-ping` no longer carries `through_relay`, which was always false.
