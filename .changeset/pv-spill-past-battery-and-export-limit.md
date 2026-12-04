---
"ftw": patch
---

A solar peak larger than the battery can take plus the export limit no longer stops the plan before the peak. On a site where FTW cannot curtail solar, Core's planner now charges the battery as hard as it can, holds export at the limit and marks the rest as solar the inverter must cut ("PV above export limit"). It keeps the battery room for that peak whenever it can, even when a negative price would pay to fill it early or a wear price is set, and forecast caution keeps that room too. Energyplan still reports such a day as infeasible, so the plan comes from Core's planner until Energyplan learns the same.
