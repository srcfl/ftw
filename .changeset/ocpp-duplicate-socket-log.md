---
"ftw": patch
---

When an OCPP charger redials while its old connection is still open, the log now says so. The charger is still refused until the old connection closes, but it no longer looks like a wrong password with no trace in the log.
