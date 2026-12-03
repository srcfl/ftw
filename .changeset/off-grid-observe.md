---
"ftw": minor
---

While the site is off the grid, FTW stops sending setpoints, PV curtailment
and watchdog defaults, and keeps showing battery state plus EPS load. The
status says the inverter has control and the plan is suspended. An unknown
grid reading, including during a config reload, does not turn control back
on. A charger may still be held at 0 W; that is the only write.
