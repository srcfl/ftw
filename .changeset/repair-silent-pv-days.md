---
"ftw": patch
---

Days that lost Home use while the solar inverter was silent, for example under snow after an update, get it back. On the first start of this release FTW goes through the stored history once: where the electricity meter read and only the solar power was missing, Home use is counted from the meter with solar as 0 W, marked as an estimate, just as new days are. Minutes when the home exported keep their gap, since the panels were producing then.
