---
"ftw": patch
---

A full backup of a large history now takes minutes instead of hours. FTW copied the history row by row, so a history of many gigabytes ran into the two-hour limit on a Raspberry Pi and no backup was made, and a USB stick took many times the backup's size in writes. It now copies the database as it lies on the disk. Backups made before can still be restored.
