---
"ftw": patch
---

A car that Home Assistant or TeslaMate sends over MQTT can now be set up in
the browser. Settings > Devices and the setup guide ask for the VIN, and for
the topic Home Assistant publishes to or the car's number in TeslaMate.
Without a VIN the driver reported nothing. The connection test now waits 40 s
for a car from Home Assistant, whose example automation sends every 30 s.
