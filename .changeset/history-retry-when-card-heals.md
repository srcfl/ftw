---
"ftw": patch
---

When the memory card refused writes for a few minutes and then worked again, FTW went on saying it could not save history for up to five more minutes, and the nightly disk check could call history.db damaged when the card had only refused a write. FTW now saves history again as soon as the card takes a write, and the disk check calls a database damaged only when reading it fails.
