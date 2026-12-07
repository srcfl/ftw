---
"ftw": patch
---

The app and FTW Cloud get the solar meter's scale: field 15, `pv_rated_w`. It is the inverters' rated AC power when every solar driver reports one, else the panels' rated DC power from the config, and it goes only while the box measures solar.
