---
"ftw": minor
---

A driver can now state the version of what it measures, `measurement_version` in its `DRIVER` table. For a meter, PV or battery driver that states it, FTW keeps the learned load and PV forecasts when a release changes the driver's script but not its readings. Before, any change to such a script started the forecasts over from nothing, often several times a winter. A driver that does not state the version behaves as before.
