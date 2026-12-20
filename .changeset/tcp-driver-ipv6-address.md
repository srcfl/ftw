---
"ftw": patch
---

A driver that talks raw TCP to a device set up with an IPv6 address, such as `fd00::5`, can now reach it. Before, FTW refused the driver's own device. The install guide now says what FTW supports: IPv4, or IPv4 and IPv6 side by side. A network with only IPv6 is not supported.
