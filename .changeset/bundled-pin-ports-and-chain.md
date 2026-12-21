---
"ftw": patch
---

The bundled drivers move to device-drivers 0c5c7f47. `huawei` 2.3.1, `solaredge` 2.2.1 and `solaredge_pv` 1.3.1 name the ports their devices answer on, so a look for devices asks a Huawei on 6607 about the Huawei driver alone and a SolarEdge on 1502 about the two SolarEdge drivers alone. The two SolarEdge drivers now follow the SunSpec model chain to the grid meter when they decide which of them reads a device, and read the common block in one read. `sma` 2.3.1 and `sma_pv` 1.2.1 name Unit IDs 1 and 3, so an SMA that an installer set to Unit ID 1 is found and set up there; `victron` 2.3.1 names its Unit ID, 100.
