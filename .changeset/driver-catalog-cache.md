---
"ftw": patch
---

The box answers its status page with much less work. Each status request read and parsed every driver file to find the configured V2X chargers, which took tens of milliseconds and 10 MB of memory traffic per request, once a second while a page or app was open. Core now keeps each driver's parsed description until the file changes.
