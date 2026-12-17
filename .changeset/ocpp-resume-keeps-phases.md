---
"ftw": patch
---

An OCPP charger that charges a car on one phase now stays on one phase when FTW starts the car again after a pause. Before, the restart asked for the same current without naming the phases, which a charger reads as three phases, until the next order two seconds later: a phase switch and up to 11 kW instead of 3.7 kW at each start.
