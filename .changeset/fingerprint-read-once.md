---
"ftw": patch
---

A look for devices asks a device once for what it has already answered. Several drivers begin with the same registers, as the SunSpec ones do with the common block, and a device was read again for each of them: slow work against a Wi-Fi logger that answers one read at a time. What a device answers is now kept for the look and given to the next driver that asks for the same registers on the same Unit ID, also when it asks for a part of them. A read the device did not answer is asked again.
