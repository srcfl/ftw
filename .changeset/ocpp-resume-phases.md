---
"ftw": patch
---

An OCPP charger that switches phases resumes on the phases FTW offered. Before, when charging on one phase started again after a pause, FTW named the current but not the phase, so the charger could take it on all three: 11 kW instead of 3.7. FTW saw that a moment later and paused again, so a car charging on little solar could start and stop without getting anywhere.
