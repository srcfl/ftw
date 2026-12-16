---
"ftw": patch
---

An OCPP 2.0.1 charger now reports session energy, not its lifetime meter total, in two cases. When a transaction starts without a meter reading, Core now counts from the first reading the charger sends. When Core restarts during a charge, Core now takes up the running transaction from the next event that names it and counts energy from that reading; energy from before the restart is still lost. Before, the planner could read the lifetime total as energy already charged, treat the car as full and stop charging. An end that names another transaction than the running one no longer ends the running one, and an end for a transaction Core never saw no longer records a session.
