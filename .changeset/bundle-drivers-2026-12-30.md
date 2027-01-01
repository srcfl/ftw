---
"ftw": patch
---

FTW ships newer drivers. None of these fixes has been tried on the devices yet.

- Growatt, Sofar and Fronius Smart Meter report grid power from the right registers and with the right sign. Sofar picks the register map that fits the inverter.
- Victron counts solar that is wired in on the grid side or the generator side.
- Solis and Deye give the inverter back when FTW lets go: a forced charge ends, and the owner's own settings return. A single-phase Deye is no longer read, because its registers are different.
- A paused CTEK charger no longer looks as if the car were unplugged. Easee and Ambibox say so when a stop did not reach the charger, and FTW tries again.
- A Ferroamp V2X charger without a car no longer shows one as connected.
- Tibber opens its stream again after 90 seconds without a reading.

FTW starts learning the home's load and solar over once in homes with Growatt, Sofar, Fronius Smart Meter, Victron, Solis, Deye or Tibber.
