---
"ftw": minor
---

An OCPP charger with no password field can now carry the password in its address: `ws://<box>:8887/<password>/<charger-name>`. FTW checks it like a Basic-auth password and never logs or shows it. FTW also logs every refused charger connection with the reason, at most once a minute per charger, so a charger that never appears leaves a trace.
