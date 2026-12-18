---
"ftw": minor
---

Bundle Energyplan 0.10.0 (`v0.10.0-beta.1`). Household load and PV
forecasts are more accurate, also in the first days of learning, and a
forecast takes less time. The bundled worker is now Energyplan's build for
FTW, as its Home Use license says: it answers only FTW Core and plans at most
4 batteries and 4 cars per site. For a larger site Core keeps its last
validated plan. Energyplan 0.10.0 saves its forecast learning in a new form:
after `ftw rollback` to a release with an older Energyplan, that forecast
pauses and Core plans on its own forecast until FTW is updated again. The
learning is kept. Optimizer and forecast protocols v1 remain unchanged.
