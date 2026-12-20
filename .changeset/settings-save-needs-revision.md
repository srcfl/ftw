---
"ftw": minor
---

Saving all settings at once through `POST /api/config` now needs the `If-Match` header with the `ETag` from `GET /api/config`. A save without it used to replace the settings silently, undoing any change made since the copy was read. The box now refuses it with 428 and says how to send it. The box's own pages already send the header; an old script that posts the whole settings document must read them first and send the ETag back.
