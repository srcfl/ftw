---
"ftw": patch
---

An OCPP charger that cannot switch between one and three phases now always gets orders for the phases it is wired on. A charger limit is set in amps per phase. Only a charger that can switch phases drops to one phase when FTW asks it to, and FTW now reads whether yours can. Before, FTW could ask such a charger for 6 A on one phase. The car then took 6 A on all three phases, 4.1 kW where FTW had counted 1.4 kW against the main fuse. A charger that can switch phases, or one wired on a single phase, works as before. FTW reads the answer when the charger connects, and a charger that gives no answer is taken as one that cannot switch.
