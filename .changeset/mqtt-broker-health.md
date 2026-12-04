---
"ftw": minor
---

FTW now says when a device's MQTT broker is not connected. After 30 seconds down, the device shows degraded with the reason, for example "MQTT broker 192.168.1.50:1883: not authorised", and the overview names it, even while its other protocol keeps reading (a CTEK charger on Modbus + MQTT). The reasons are "not authorised", "connection refused", "unreachable", "address not found" and "connection lost". It clears when the broker is back. Freshness is unchanged: readings that arrive still count as live. The help report and `/api/health` count it too.
