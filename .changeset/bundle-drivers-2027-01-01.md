---
"ftw": patch
---

FTW ships two more driver fixes. Neither has been tried on the devices yet.

- A NIBE heat pump read over the local network no longer drops offline between its readings, which come once a minute.
- TeslaMate sends an empty value when the car does not report one. FTW now treats it as unknown and no longer keeps showing the old charge level, cable or position as current.
