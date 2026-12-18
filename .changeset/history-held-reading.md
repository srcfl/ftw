---
"ftw": patch
---

History no longer counts a device's last reading as measured after a failed read. When a driver's poll fails, the app still shows the earlier value for up to a minute, but the day's totals now treat it as unknown and hold it only as long as the history rules allow, so solar or battery energy the device never made is not added to the day.
