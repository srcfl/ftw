---
"ftw": patch
---

When the box looks for devices on your network, it now asks each driver as the box would run it, including a newer version from the driver update channel. Before, it asked the driver that came with the release, so a device a channel update had learned to recognise still showed as "something FTW does not know yet". The look also tries port 6607, where a Huawei inverter's Wi-Fi stick answers.
