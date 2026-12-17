---
"ftw": patch
---

A box whose clock runs ahead no longer deletes its charts or stops storing history. The age of old charts now counts the hours the box has recorded, not the clock alone. After a long stop, old detail stays until seven more days are recorded. `/api/health` shows how large that gap is. Site charts add readings from a clock that was set back to the minutes they already have, where they used to replace them.
