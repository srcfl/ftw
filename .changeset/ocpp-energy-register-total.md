---
"ftw": patch
---

OCPP session energy now reads only the charger's total energy register. A charger that also sends one register per phase could have the last phase's share read as the total, so session energy came out far too low or below zero. An OCPP 2.0.1 charger that scales its energy register with a unit multiplier is now read at the right size; Core already did this for power.
