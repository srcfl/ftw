---
"ftw": patch
---

When FTW stops, it now sends every device its safe default mode at the same time. Before, it went one device at a time, and each unreachable device could hold the rest back by 10 seconds or more. With a few of those, the system could kill FTW before the last devices got their default, and they kept the last power FTW had set.
