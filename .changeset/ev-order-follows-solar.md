---
"ftw": patch
---

A car charging from solar no longer writes the charger's order to the SD card on every control tick. A cut, a start, or a change of phases is still saved at once; a rise is saved within a minute, and at once when FTW stops or restarts cleanly.
