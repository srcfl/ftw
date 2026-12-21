---
"ftw": patch
---

Mitsubishi MSZ-LN35 (`mitsubishi_ln35` 0.1.0) now ships with FTW. It reads the air-to-air heat pump through the M5Stack Atom CN105 Modbus TCP bridge: room temperature, operating state, compressor, mode, setpoint, fan and vanes. It only reads; heating and comfort stay with Home Assistant. It reports power only when you set the pump's rated watts.
