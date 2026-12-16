---
"ftw": patch
---

When Energyplan has made a plan, Core no longer solves the same plan again in the background just to compare the two. That took about 96 seconds of CPU time a day on one Raspberry Pi 4, and nothing used the result. Core's own planner still takes over when Energyplan fails or makes a plan Core rejects. The "DP shadow" line is gone from the plan's Advanced view.
