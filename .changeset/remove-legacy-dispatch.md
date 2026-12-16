---
"ftw": patch
---

The setting `planner.legacy_dispatch` is gone, and so is the older `planner.use_energy_dispatch`. They put back an older way for the batteries to follow the plan. Every box now follows the plan's energy budget and the live meter, as a box without the setting already does. A box that has one of them saved starts as usual, says so in its log and drops it.
