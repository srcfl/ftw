---
"ftw": patch
---

Charge now, a pause and a battery boost no longer report a save error while the save is still on its way. The box gave the write two seconds to reach storage, and an SD card often takes longer, so a choice that worked was answered with "could not confirm it was saved". The box now waits as long as one write may take before it gives up, six seconds.
