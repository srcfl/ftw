---
"ftw": patch
---

A solar hold at 0 W, or at 0 %, from the box page or `POST /api/pv/manual_hold` now limits each inverter to 2 W. Before, it sent nothing, so the inverters kept producing, and it lost track of a limit the plan had set: when the hold ended, that limit stayed on the inverter. Each inverter under a hold now gets at least 2 W, as under the assistant's hold, since a driver reads 0 W as no limit.
