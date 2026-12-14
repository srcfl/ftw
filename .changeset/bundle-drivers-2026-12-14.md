---
"ftw": patch
---

Two of the bundled drivers move to their newest versions.

- Ferroamp (`ferroamp` 2.2.1): a battery under 1 % is read as under 1 %. Before, 0.9 % was read as 90 %, so FTW could ask an empty battery for power.
- Tesla over Bluetooth (`tesla_vehicle` 0.4.0) says the car is at the site, and reads it again when FTW asks at a plug-in, so FTW asks less often which car it is.
