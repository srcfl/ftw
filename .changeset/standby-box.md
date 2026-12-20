---
"ftw": minor
---

A second box can stand by for the first. Set `site.standby_for` to the
primary box's address and restart: the standby reads its own devices and
writes to none of them. If the primary has been down for 3 minutes, the owner
can move control of the home to the standby with `POST /api/standby`; it
holds again as soon as the primary answers. Every restart starts it held.
`/api/health` shows its state. Not tested on hardware.
