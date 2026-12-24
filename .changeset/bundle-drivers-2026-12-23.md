---
"ftw": patch
---

FTW ships newer drivers.

- A CTEK charger that is paused and started again no longer jumps to its full current. It goes back to what FTW last ordered.
- Ferroamp over Modbus reports the whole phase current, so FTW's fuse protection no longer reads less than the fuse carries.
- Sungrow, Ferroamp over Modbus and SDM630 leave out a reading the device did not give, instead of sending a wrong number. A Sungrow gets no feed-in limit until FTW has read the grid, solar and battery.
- SolarEdge, SMA solar inverters and sonnen report it when the device refuses to let go of FTW's limit, so FTW tries again. A Tesla that refuses to start charging is reported as refused.
- Tibber's daily totals are no longer stored as the meter's lifetime counters.
