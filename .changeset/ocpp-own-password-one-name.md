---
"ftw": patch
---

A charger's own OCPP password now admits only that charger. Before, it also admitted a connection under the name of any charger that uses the shared password. Such a connection is now refused, and the log says why.
