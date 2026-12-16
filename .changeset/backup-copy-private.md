---
"ftw": patch
---

The raw database copy a backup makes in `/dev/shm` can now be read only by FTW's own user. Before, any other account on the box could read it, settings passwords included, while the backup ran.
