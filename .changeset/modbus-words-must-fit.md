---
"ftw": patch
---

A Lua driver that passes a Modbus address, count or value that does not fit in 16 bits now gets an error, and nothing goes to the device. Before, FTW wrapped the number, so a driver bug could write to the wrong register, and a list with a gap or a text entry lost that entry and moved the values after it one register down. Negative values from -32768 still go out in two's complement, as before. No bundled driver is affected.
