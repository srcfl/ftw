---
"ftw": minor
---

An external system can set a battery minimum state of charge over a time window, or by one moment.

`POST /api/battery/reserve-windows` adds or replaces a window (`soc` or `soc_pct`, optional `from_ms`, optional `until_ms`). Without `until_ms` it is a point goal, the same shape as `POST /api/battery/goal`, which is unchanged. The battery is charged in the cheapest slots that still reach the level at the start, and is not discharged below it during the window. A level above the battery's top is planned at the top. A window the batteries cannot reach reports the shortfall. Windows last across a restart and drop when they end. While the site is off the grid the floor is not enforced. FTW does not write the inverter's minimum-charge registers.
