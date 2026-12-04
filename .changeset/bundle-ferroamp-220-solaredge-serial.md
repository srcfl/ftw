---
"ftw": patch
---

The bundled `ferroamp` driver, 2.2.0, never sends the EnergyHub a setpoint
above the limit the hub reports when it refuses one ("Max allowed power level
is 18000.0 W."), or above `ehub_max_w` when set. It now scales a setpoint by
what the ESOs measurably deliver, so a site where one ESO stands at its limit
reaches its target instead of about 75% of it. Multi-ESO sites report power,
SoC and fault code per ESO (srcfl/device-drivers#299). Planner PV curtailment
accepts this version, whose pplim commands are unchanged.

The bundled `solaredge_pv` 1.2.3 and `solaredge_legacy` 0.3.4 drivers read the
serial number only once the inverter answers, and ask again every five
minutes rather than never after three misses. An inverter asleep at a restart
no longer leaves the forecast identity pending until the next restart
(srcfl/device-drivers#298).
