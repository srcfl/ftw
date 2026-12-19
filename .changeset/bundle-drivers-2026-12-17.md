---
"ftw": patch
---

A new box recognises a Solis hybrid and a Huawei SUN2000 the first time it looks for devices. Before, it said that something answered that FTW does not know yet, and the device had to be added by hand.

SMA (`sma` 2.2.3, `sma_pv` 1.1.4): FTW shows the grid power of newer SMA inverters. They keep it in two other registers, so before this it showed -1 W whatever the house used, or no grid meter at all.

HeishaMon (`heishamon` 0.9.0): FTW reads the heat pump and no longer moves its heat curve.
