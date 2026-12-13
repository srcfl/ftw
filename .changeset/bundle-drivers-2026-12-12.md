---
"ftw": patch
---

27 of the bundled drivers move to their newest versions.

- Most inverters, meters and chargers are read again by themselves when they were asleep or silent as FTW started. Before, some stayed without a serial number or a reading until a restart. This covers CTEK, Deye, Ferroamp, Fronius, GoodWe, Growatt, Huawei, Kostal, SMA, Sofar, SolarEdge, Solis, Sungrow and Victron.
- A register that does not answer gives no reading instead of 0 W on Huawei, MyUplink, Pixii, SolarEdge PV, Solis string and Sungrow.
- Easee: a switch between one and three phases waits until the charger has stopped, so the new phase count takes effect. An Easee that FTW steers pauses when FTW starts and charges again at FTW's first order. One that FTW only reads is left alone.
- HeishaMon can be set to read-only with `control: false`.
- Tesla over Bluetooth now says whether the cable is in, so FTW can tell which car is on a charger.
- Deye SvK (`deye-svk`) starts again. Before, it stopped at the serial number.
