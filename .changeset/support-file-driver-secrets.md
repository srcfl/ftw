---
"ftw": patch
---

The support file now hides each driver's secrets the way the settings page does. Before, a secret whose name did not say "password" or "token", such as the session cookie for a vehicle portal or a `local_key`, went into the file in plain text. A user name and password written into a device URL are hidden too, in the settings and in every log line and error text. The help report hides the same secrets.
