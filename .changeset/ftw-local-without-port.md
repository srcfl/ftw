---
"ftw": patch
---

`http://ftw.local` now opens the box's page without `:8080`. FTW answers the usual web port and sends the browser on to its page. Boxes on the balena image get this with the next deploy. A Linux computer installed earlier gets it after the refresh in "Launcher and command updates" (docs/native-beta.md) and a restart, because the service definition changed.
