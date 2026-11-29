---
"ftw": minor
---

A backup reserve keeps energy in the battery for a power cut: a share of
its capacity, or what the house draws over the next hours by the cautious
forecast. Set it with `POST /api/backup_reserve` (`{"kind":"percent","value":30}`,
`{"kind":"hours","value":4}` or `{"kind":"off"}`); it is stored and holds
across restarts. The planner never plans discharge under it, and dispatch
stops discharge at it in every mode, the hourly import limit included. Only
fuse protection may use the energy under it, since a tripped main fuse is an
outage too. A battery under its reserve refills at the cheapest price, at
the latest 12 hours after it fell short, in a mode that may charge from the
grid; in self-consumption the reserve is a floor that solar refills.
`GET /api/backup_reserve` shows what the plan does for it. The settings
screen follows.
