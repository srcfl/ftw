---
"ftw": patch
---

The bundled `vag_vehicle` driver, 0.3.1, selects the newest SoC reading by
measurement timestamp and explains its selection in bounded, VIN-masked logs
(srcfl/device-drivers#213). The bundled `deye-svk` driver, 0.2.3, skips energy
headroom calculation when a poll cannot read SoC (srcfl/device-drivers#224).
