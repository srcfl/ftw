---
"ftw": patch
---

Adding a CTEK Chargestorm with the Modbus + MQTT driver in the setup guide now fills both hosts from the one address you give, since the charger runs its own broker. Before, the MQTT host stayed empty and the connection test said "mqtt host: missing host". Settings → Devices now describes the MQTT host as the device itself or the broker it publishes to.
