---
"ftw": patch
---

When a charger reports that the car has stopped drawing (paused by FTW or the car, preparing or finishing), FTW now counts the car at 0 W from that moment instead of keeping its last draw until the charger's next meter value, up to 10 s later. The minute a car stops no longer shows Home use as unknown. When the car starts again, its draw counts as unknown until the charger reports it.
