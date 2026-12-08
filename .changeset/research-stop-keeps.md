---
"ftw": patch
---

Turning research sharing off now stops the uploads and forgets the key, and
the days already sent stay with research. To have them deleted, the owner
emails the research id, which Settings shows while sharing is on. A box that
began sharing before this change keeps its promise: turning it off still
deletes what it sent. `GET /api/research/share` says which with
`stop_deletes`.
