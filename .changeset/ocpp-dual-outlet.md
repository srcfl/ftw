---
"ftw": minor
---

Charge two cars on one dual-outlet OCPP charger. FTW keeps each outlet's status, transaction and meter apart, so one car leaving no longer hides the other, and both sessions close with their own energy. Name an outlet as `<charger id>:1` or `:2` in a charger entry to give it its own current limit; a charger entry that names the plain id works as before.
