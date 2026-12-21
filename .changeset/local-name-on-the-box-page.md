---
"ftw": patch
---

A device can be added by its `.local` name on the box's own page. The guide prefers that name for a device a scan found, and Settings → Devices offers it, but the driver was saved without `allow_unverified_local`, so on a box the name was never resolved and Add and test said that no telemetry came. The page now saves a device given by a `.local` name with that permission, for that driver alone, and tests it the same way. A device given by its address is saved as before.
