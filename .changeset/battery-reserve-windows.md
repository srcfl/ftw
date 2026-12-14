---
"ftw": minor
---

An external system can keep the batteries inside a state-of-charge band for a time, or ask them to be inside it at one moment.

`POST /api/battery/soc-bands` adds or replaces a band. A minimum alone is a floor, a maximum alone is a ceiling, and both is a band the planner works inside. A target is that band pinched shut. `POST /api/battery/goal` is the same list: a minimum-only point. Overlapping bands that cross are refused. While the site is off the grid the band is released, minimum and maximum. FTW does not write the inverter's minimum-charge registers.
