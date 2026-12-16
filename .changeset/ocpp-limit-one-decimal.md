---
"ftw": patch
---

An OCPP charger now gets its current limit with at most one decimal, rounded down, as OCPP 1.6 asks. Before, a limit could carry many decimals, and a charger that checks this could reject it and keep charging at its own rate.
