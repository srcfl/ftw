---
"ftw": patch
---

A look for devices can ask a driver on more than one Modbus Unit ID. A driver names them as `unit_ids = { 1, 3 },` in its `DRIVER` table; one that names none is asked on the Unit ID it is set up with, as before. The device is offered and set up on the Unit ID it answered on, in the apps and on the box's own page. An SMA that an installer moved from Unit ID 3 to 1 is found once the SMA drivers name both.
