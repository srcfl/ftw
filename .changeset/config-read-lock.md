---
"ftw": patch
---

Saving settings no longer races with the planner, the EV charger's solar surplus or the savings page. They read the settings while a save replaced them, so in rare cases one plan, one control step or one savings answer used half old and half new values.
