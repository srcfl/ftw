---
"ftw": patch
---

A box with a large history can make full backups again. FTW copied the history row by row, so a history of many gigabytes ran into the two-hour limit on a Raspberry Pi and no backup was made, and a USB stick took many times the backup's size in writes. It now copies the database as it lies on the disk. The check of the finished backup still takes a while: half an hour for 10 GB on a fast computer. Backups made before can still be restored.
