---
"ftw": patch
---

An OCPP charger commanded on every control tick no longer writes two log lines each time. A first refusal, a change of status, a pause or a resume is still logged at once, and a repeating line at least every 10 minutes with the number held back.
