---
"ftw": patch
---

A car with a departure goal no longer cuts the plan short on a day when the solar peak is larger than the battery can take plus the export limit. Core's reserve plan, which it uses for a car with a goal and when price optimisation fails, now charges the battery as hard as it can, holds export at the limit and marks the rest as solar the inverter must cut ("PV above export limit"), as Core's main planner does. Before, it published a plan that ended before the peak.
