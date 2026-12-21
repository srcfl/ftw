---
"ftw": patch
---

A look for devices asks a driver about its own ports only. A driver can now name the TCP ports its device answers on, as `ports = { 502, 6607 },` in its `DRIVER` table; one that names none is asked about the port it is set up with, or 502 for Modbus. Before, every Modbus driver was asked about every open Modbus port. A port that no driver names is still asked of them all. The look knocks on 502, 1502 and 6607 for Modbus, and no longer on 503.
