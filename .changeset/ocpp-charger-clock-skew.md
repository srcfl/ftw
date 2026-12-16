---
"ftw": patch
---

An OCPP charger whose clock runs a few seconds off Core's no longer loses its power readings. Before, a charger stamped even a little ahead, or behind on a new connection, showed 0 W while the car charged. A charger more than 5 s ahead is still not trusted.
