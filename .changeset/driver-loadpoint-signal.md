---
"ftw": patch
---

Core tells a charger's driver at start whether a loadpoint uses it, as
`config._loadpoint`. The driver can then stop a charger FTW steers when FTW
starts after a crash, before the first order, and leave a charger FTW only
reads alone.
