---
"ftw": minor
---

A battery goal asks for at least a charge level by a time, for example a full
battery before a planned power cut. Set it with `POST /api/battery/goal`
(`{"soc_pct":80,"by_ms":...}`), up to 7 days ahead; a new goal replaces the
old, `DELETE` clears it, and it ends when it is due. It holds across
restarts until then. The planner charges for it at the cheapest time it can
and shows the shortfall when the battery cannot get there in time. A goal
above the battery's top charge level is planned at the top, and
`GET /api/battery/goal` says so. In self-consumption it is met from solar
only.
