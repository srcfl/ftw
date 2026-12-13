---
"ftw": patch
---

A start/stop charger on the recommended power step is no longer shown as
limited while it charges at its full current. The step has room for 240 V, and
FTW read it at 230 V as 16.7 A from a 16 A charger. FTW still warns when the
charger offers less than its full current.

A device test of a driver an assistant wrote no longer fails now and then with
"ended without a complete result". The test could run out of address space
before it used the memory it is allowed.
