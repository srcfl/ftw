---
"ftw": patch
---

SMA (`sma` 2.2.3, `sma_pv` 1.1.4): FTW shows the grid power of newer SMA inverters. They keep it in two other registers, so before this it showed -1 W whatever the house used, or no grid meter at all.

Solis and Huawei (`solis` 2.3.0, `huawei` 2.3.0): when FTW looks for devices it now recognises a Solis hybrid with a battery and a Huawei SUN2000, so you no longer have to add them by hand.

Heishamon (`heishamon` 0.9.0) only reads now: FTW no longer changes your heat pump's Zone 1 heat curve offset, which stays with Home Assistant or the pump's own controller. All its readings stay.
