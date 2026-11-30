---
"ftw": patch
---

The bundled `easee_cloud` driver, 1.5.1, reports 0 W for a charger with no
car (srcfl/device-drivers#290). With 1.5.0, a restart while no car was plugged
in left the charger's power unknown until the next car arrived. Home use then
went unknown, History lost those hours and the daily saving went negative.
Nothing else in the bundled drivers changed.
