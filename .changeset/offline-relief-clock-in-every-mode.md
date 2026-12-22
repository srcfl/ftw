---
"ftw": patch
---

When a battery that was easing the main fuse goes offline, Core now stops counting on it after 20 seconds in every mode. In Idle and Charge it kept the old figure for good if the mode changed at the wrong moment, and the car then charged slower than the fuse allowed until Core restarted.
