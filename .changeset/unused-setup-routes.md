---
"ftw": patch
---

Removed two API routes that no page, app or assistant used: `POST /api/drivers/fingerprint` and `GET /api/ev/providers`. The setup scan still names the devices it finds on the home's network. FTW no longer names a device at an address or port you type in; pick its driver and test it instead.
