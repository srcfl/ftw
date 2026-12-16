---
"ftw": patch
---

Home Assistant now shows grid, solar and battery power, battery charge and the meter's phase values as unknown while the device behind them is offline. Before, it kept showing the last reading as if it were current. When one of several solar inverters or batteries is offline, the site total is unknown too, since a total without it is not the site's.
