---
"ftw": patch
---

Charge now, a pause and other charger choices no longer answer "FTW could not confirm it was saved" at once when an earlier write had failed once and was being tried again. FTW now waits, up to its usual six seconds, for the retry and the new choice to reach the disk, and reports a failure only if they do not.
